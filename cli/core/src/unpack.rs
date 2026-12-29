//! Read a Shelf archive one file at a time. The caller must wait for success
//! before it publishes anything. The gzip checksum comes after the last file.

use std::collections::HashMap;
use std::io::{BufRead, BufReader, Read};

use anyhow::{Context, Result, bail, ensure};
use flate2::bufread::GzDecoder;
use tar::{Archive, EntryType, PaxExtensions};

use crate::checks::{Limits, validate_local_name, validate_relative_name};
use crate::client::SiteKind;

pub struct File<'a> {
    /// The full name inside the Site.
    pub name: &'a str,
    /// The name after removal of the requested folder.
    pub local: &'a str,
    pub size: u64,
}

/// A local copy must also work on Windows and case-insensitive volumes.
/// In memory, preserve the Site's exact names.
#[derive(Clone, Copy)]
pub enum Destination {
    Disk,
    Memory,
}

/// Each file and each distinct parent counts once. Keep the original spelling
/// of folders so "A/x" and "a/y" cannot silently merge on disk.
#[derive(Default)]
struct Names {
    paths: HashMap<String, Option<String>>,
}

impl Names {
    fn add(&mut self, name: &str, limit: usize, destination: Destination) -> Result<()> {
        match destination {
            Destination::Disk => validate_local_name(name)?,
            Destination::Memory => validate_relative_name(name)?,
        }
        let key = |path: &str| match destination {
            Destination::Disk => path.to_lowercase(),
            Destination::Memory => path.to_owned(),
        };
        for (i, _) in name.match_indices('/') {
            let dir = &name[..i];
            let old = self
                .paths
                .entry(key(dir))
                .or_insert_with(|| Some(dir.into()));
            ensure!(
                old.as_deref() == Some(dir),
                "Conflicting folder name {dir:?}."
            );
        }
        ensure!(
            self.paths.insert(key(name), None).is_none(),
            "Conflicting file name {name:?}."
        );
        ensure!(
            self.paths.len() <= limit,
            "More than {limit} files and folders."
        );
        Ok(())
    }
}

pub fn visit(
    reader: impl Read,
    limits: Limits,
    kind: SiteKind,
    folder: Option<&str>,
    destination: Destination,
    mut visit_file: impl FnMut(File<'_>, &mut dyn Read) -> Result<()>,
) -> Result<()> {
    if let Some(folder) = folder {
        validate_relative_name(folder)?;
        ensure!(kind == SiteKind::Folder, "Expected a folder Site.");
    }
    let prefix = folder.map(|f| format!("{f}/")).unwrap_or_default();
    // Allow for tar headers, extended names and padding, even for tiny files.
    let max = limits.bytes.saturating_add(limits.bytes.max(64 << 20));
    let compressed = BufReader::new(reader.take(max.saturating_add(1)));
    let mut tar = Archive::new(GzDecoder::new(compressed).take(max.saturating_add(1)));
    let mut names = Names::default();
    let mut left = limits.bytes;
    let mut count = 0;
    let mut extended = None;
    // Raw mode lets us limit metadata before tar allocates a long name.
    for item in tar.entries()?.raw(true) {
        let mut entry = item?;
        let size = entry.size();
        match entry.header().entry_type() {
            EntryType::Regular => {}
            t @ (EntryType::XHeader | EntryType::GNULongName) => {
                ensure!(
                    extended.is_none() && size <= 4096,
                    "Invalid archive name header."
                );
                let mut data = vec![0; size as usize];
                entry.read_exact(&mut data)?;
                extended = Some(extended_name(t, &data)?);
                continue;
            }
            _ => bail!("The archive must contain only regular files."),
        }
        let name = match extended.take().flatten() {
            Some(name) => name,
            None => {
                String::from_utf8(entry.path_bytes().into_owned()).context("Invalid file name.")?
            }
        };
        names.add(&name, limits.entries, destination)?;
        count += 1;
        ensure!(
            kind != SiteKind::File || (count == 1 && !name.contains('/')),
            "Expected one file at the top of the Site."
        );
        let local = name
            .strip_prefix(&prefix)
            .context("A file is outside the requested folder.")?;
        left = left
            .checked_sub(size)
            .context("The files exceed the Site size limit.")?;
        let mut body = entry.take(size);
        visit_file(
            File {
                name: &name,
                local,
                size,
            },
            &mut body,
        )?;
        ensure!(body.limit() == 0, "The file {name:?} is incomplete.");
    }
    ensure!(
        (count > 0 || folder.is_some()) && extended.is_none(),
        "The archive has no files or is incomplete."
    );

    // tar stops after the first zero block. Check the second block, then
    // read to gzip EOF to verify the CRC and length, even for a short response.
    let mut stream = tar.into_inner();
    let mut buf = [0; 8192];
    let mut padding = 0;
    loop {
        let n = stream.read(&mut buf)?;
        if n == 0 {
            break;
        }
        ensure!(
            buf[..n].iter().all(|&b| b == 0),
            "Unexpected data after the files."
        );
        padding += n;
    }
    ensure!(
        stream.limit() != 0 && padding >= 512 && padding % 512 == 0,
        "Invalid archive length."
    );
    let mut input = stream.into_inner().into_inner();
    ensure!(
        input.fill_buf()?.is_empty() && input.get_ref().limit() != 0,
        "Invalid compressed archive length."
    );
    Ok(())
}

/// Go uses a PAX path for long and non-ASCII names. Do not let an extension
/// redefine the size or turn a regular file into a sparse file.
fn extended_name(kind: EntryType, data: &[u8]) -> Result<Option<String>> {
    if kind == EntryType::GNULongName {
        return Ok(Some(
            std::str::from_utf8(data.strip_suffix(&[0]).unwrap_or(data))?.into(),
        ));
    }
    let mut path = None;
    for record in PaxExtensions::new(data) {
        let record = record?;
        match record.key()? {
            "path" if path.is_none() => path = Some(record.value()?.to_owned()),
            "mtime" | "atime" | "ctime" | "uid" | "gid" | "uname" | "gname" => {}
            _ => bail!("Unexpected archive metadata."),
        }
    }
    Ok(path)
}
