use std::fs::{self, File, Metadata};
use std::io::{self, Read};
use std::path::{Path, PathBuf};

use anstream::println;
use anyhow::{Context, Result, bail, ensure};
use shelf_core::checks::{validate_local_name, validate_relative_name};
use shelf_core::client::{ApiError, SiteKind};
use shelf_core::{unpack, util::size};
use tempfile::{NamedTempFile, TempPath};

use crate::{manage::connection, ui};

fn split(target: &str) -> Result<(&str, Option<&str>)> {
    ensure!(
        !target.contains('\\'),
        "Use / between folder names in the Site."
    );
    if let Some((path, name)) = target.split_once('/') {
        validate_relative_name(name)?;
        Ok((path, Some(name)))
    } else {
        Ok((target, None))
    }
}

fn count(n: usize) -> String {
    if n == 1 {
        "1 file".into()
    } else {
        format!("{n} files")
    }
}

pub fn files(server: &str, target: &str) -> Result<()> {
    let (path, folder) = split(target)?;
    let (client, key) = connection(server)?;
    let mut cursor = None;
    let mut first_etag = None;
    let mut n = 0;
    loop {
        let page = client.list_files(&key, path, folder, cursor.as_deref(), Some(1000))?;
        if first_etag.as_ref().is_some_and(|etag| etag != &page.etag) {
            bail!("The Site changed while listing files. Try again.");
        }
        first_etag.get_or_insert(page.etag);
        n += page.files.len();
        for file in page.files {
            println!("{:>12}  {}", size(file.size), file.name);
        }
        cursor = page.next_cursor;
        if cursor.is_none() {
            break;
        }
    }
    println!("{}", count(n));
    Ok(())
}

pub fn run(server: &str, target: &str, dest: Option<&Path>, force: bool) -> Result<()> {
    let (path, name) = split(target)?;
    let (client, key) = connection(server)?;
    let limits = client.limits(&key)?;
    let timeout = limits.download_timeout();
    let basename = name.unwrap_or(path).rsplit('/').next().unwrap();
    if let Some(name) = name {
        match client.fetch_file(&key, path, name, timeout) {
            Ok(mut file) => {
                ensure!(
                    file.size <= limits.bytes,
                    "The file exceeds the Site size limit."
                );
                return StagedFile::read(basename, dest, force, file.size, &mut file.reader)?
                    .publish(force);
            }
            Err(e)
                if e.downcast_ref::<ApiError>()
                    .is_some_and(|e| e.status == 404 && e.code == "is_a_folder") => {}
            Err(e) => return Err(e),
        }
    }
    let archive = client.fetch_archive(&key, path, name, timeout)?;
    if archive.kind == SiteKind::File {
        let mut file = None;
        unpack::visit(
            archive.reader,
            limits,
            archive.kind,
            name,
            unpack::Destination::Disk,
            |entry, body| {
                file = Some(StagedFile::read(entry.name, dest, force, entry.size, body)?);
                Ok(())
            },
        )?;
        return file.context("Expected one file.")?.publish(force);
    }

    let label = match dest {
        Some(path) => path.to_owned(),
        None => {
            validate_local_name(basename)?;
            Path::new(".").join(basename)
        }
    };
    let root = resolve_destination(&label)?;
    let (stage, exists) = stage_folder(&root, force)?;
    // The outer folder stays private. The folder we publish gets normal
    // permissions, with the Owner's umask applied at creation.
    let tree = stage.path().join("files");
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        fs::DirBuilder::new().mode(0o755).create(&tree)?;
    }
    #[cfg(not(unix))]
    fs::create_dir(&tree)?;
    let mut files = Vec::new();
    let mut bytes = 0;
    unpack::visit(
        archive.reader,
        limits,
        archive.kind,
        name,
        unpack::Destination::Disk,
        |entry, body| {
            let path = tree.join(entry.local);
            fs::create_dir_all(parent(&path))?;
            bytes += io::copy(body, &mut File::create_new(&path)?)?;
            files.push(entry.local.to_owned());
            Ok(())
        },
    )?;
    if exists {
        merge(&tree, &root, &files, force)?;
    } else {
        ensure!(
            inspect(&root)?.is_none(),
            "{} already exists.",
            label.display()
        );
        fs::rename(&tree, &root)?;
    }
    ui::ok(format_args!(
        "Fetched {} ({}) to {}",
        count(files.len()),
        if files.is_empty() {
            "0 B".into()
        } else {
            size(bytes)
        },
        label.display()
    ));
    Ok(())
}

fn parent(path: &Path) -> &Path {
    path.parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or(Path::new("."))
}

/// The Owner can use a linked parent. Leave the destination itself unresolved
/// so we can reject links there and along paths supplied by the archive.
fn resolve_destination(path: &Path) -> Result<PathBuf> {
    match path.file_name() {
        Some(name) => Ok(fs::canonicalize(parent(path))
            .with_context(|| format!("Cannot open {}", parent(path).display()))?
            .join(name)),
        None => Ok(fs::canonicalize(path)?), // ".", "..", or a filesystem root
    }
}

fn inspect(path: &Path) -> Result<Option<Metadata>> {
    let meta = match fs::symlink_metadata(path) {
        Ok(meta) => meta,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(e).with_context(|| format!("Cannot check {}", path.display())),
    };
    #[cfg(windows)]
    let link = {
        use std::os::windows::fs::MetadataExt;
        meta.file_attributes() & 0x400 != 0 // FILE_ATTRIBUTE_REPARSE_POINT, including junctions
    };
    #[cfg(not(windows))]
    let link = meta.is_symlink();
    ensure!(
        !link,
        "Cannot save files through a link at {}.",
        path.display()
    );
    Ok(Some(meta))
}

/// Check for an empty folder before creating the private staging folder.
/// Stage on the destination volume, even when root is a mount point.
fn stage_folder(root: &Path, force: bool) -> Result<(tempfile::TempDir, bool)> {
    let exists = if let Some(meta) = inspect(root)? {
        ensure!(meta.is_dir(), "{} is not a folder.", root.display());
        if !force && fs::read_dir(root)?.next().transpose()?.is_some() {
            bail!(
                "{} is not empty. Use --force to replace matching files.",
                root.display()
            );
        }
        true
    } else {
        false
    };
    let mut builder = tempfile::Builder::new();
    builder.prefix(".shelf-fetch-"); // Site names cannot start with a dot.
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        builder.permissions(fs::Permissions::from_mode(0o700));
    }
    Ok((
        builder.tempdir_in(if exists { root } else { parent(root) })?,
        exists,
    ))
}

fn check_file(root: &Path, path: &Path, force: bool) -> Result<()> {
    let mut current = root.to_path_buf();
    for part in path.strip_prefix(root)?.components() {
        let Some(meta) = inspect(&current)? else {
            return Ok(());
        };
        ensure!(meta.is_dir(), "{} is not a folder.", current.display());
        current.push(part);
    }
    if let Some(meta) = inspect(path)? {
        ensure!(meta.is_file(), "{} is not a regular file.", path.display());
        ensure!(
            force,
            "{} already exists. Use --force to replace it.",
            path.display()
        );
    }
    Ok(())
}

#[cfg(unix)]
fn preserve_mode(staged: &Path, target: &Path) -> Result<()> {
    if let Some(meta) = inspect(target)? {
        fs::set_permissions(staged, meta.permissions())?;
    }
    Ok(())
}

fn merge(stage: &Path, root: &Path, files: &[String], force: bool) -> Result<()> {
    // Find conflicts before changing any file. A merge cannot be atomic.
    for name in files {
        check_file(root, &root.join(name), force)?;
    }
    for (i, name) in files.iter().enumerate() {
        let to = root.join(name);
        let publish = || -> Result<()> {
            check_file(root, &to, force)?;
            fs::create_dir_all(parent(&to))?;
            let from = stage.join(name);
            if force {
                #[cfg(unix)]
                preserve_mode(&from, &to)?;
                fs::rename(from, &to)?;
            } else {
                TempPath::try_from_path(from)?.persist_noclobber(&to)?;
            }
            Ok(())
        };
        publish().with_context(|| {
            format!(
                "The merge stopped at {}. Saved {} of {} files.",
                to.display(),
                i,
                files.len()
            )
        })?;
    }
    Ok(())
}

struct StagedFile {
    file: NamedTempFile,
    root: PathBuf,
    dest: PathBuf,
    label: PathBuf,
    name: String,
    bytes: u64,
}

impl StagedFile {
    fn read(
        name: &str,
        dest: Option<&Path>,
        force: bool,
        bytes: u64,
        body: &mut dyn Read,
    ) -> Result<Self> {
        validate_local_name(name)?;
        let mut label = dest.map_or_else(|| Path::new(".").join(name), Path::to_owned);
        let root = resolve_destination(&label)?;
        let dest = if dest.is_some() && inspect(&root)?.is_some_and(|m| m.is_dir()) {
            label.push(name);
            root.join(name)
        } else {
            root.clone()
        };
        check_file(&root, &dest, force)?;
        let mut file = NamedTempFile::new_in(parent(&dest))?;
        ensure!(
            io::copy(&mut body.take(bytes), &mut file)? == bytes,
            "The file is incomplete."
        );
        Ok(Self {
            file,
            root,
            dest,
            label,
            name: name.to_owned(),
            bytes,
        })
    }

    fn publish(self, force: bool) -> Result<()> {
        check_file(&self.root, &self.dest, force)?;
        if force {
            #[cfg(unix)]
            preserve_mode(self.file.path(), &self.dest)?;
            self.file.persist(&self.dest)?;
        } else {
            self.file.persist_noclobber(&self.dest)?;
        }
        ui::ok(format_args!(
            "Fetched {} ({}) to {}",
            self.name,
            size(self.bytes),
            self.label.display()
        ));
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn staging_is_inside_existing_destinations_and_beside_new_ones() {
        let parent = tempfile::tempdir().unwrap();
        let dest = parent.path().join("out");
        let (stage, exists) = stage_folder(&dest, false).unwrap();
        assert!(!exists);
        assert_eq!(stage.path().parent(), Some(parent.path()));
        drop(stage);
        fs::create_dir(&dest).unwrap();
        for force in [false, true] {
            if force {
                fs::write(dest.join("keep"), "data").unwrap();
            }
            let (stage, exists) = stage_folder(&dest, force).unwrap();
            assert!(exists);
            assert_eq!(stage.path().parent(), Some(dest.as_path()));
            assert!(
                stage
                    .path()
                    .file_name()
                    .unwrap()
                    .to_str()
                    .unwrap()
                    .starts_with('.')
            );
            let path = stage.path().to_owned();
            drop(stage);
            assert!(!path.exists());
        }
    }
}
