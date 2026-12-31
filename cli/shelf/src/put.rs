//! Add or replace one file in a folder Site. The other files stay.

use std::fs::{self, File};
use std::io::{self, IsTerminal, Read};
use std::path::Path;

use anyhow::{Context, Result, bail, ensure};
use shelf_core::checks;
use shelf_core::client::{Visibility, is_api_error};

use crate::manage::connection;
use crate::ui;
use crate::upload::confirm;

pub fn run(server: &str, source: &Path, dest: &str, yes: bool, allow_secrets: bool) -> Result<()> {
    let (local_name, file) = open_source(source)?;
    let (site, name) = split_dest(source, local_name, dest)?;
    let (client, key) = connection(server)?;
    let limits = client.limits(&key)?;

    ui::dim("Checking the file...");
    let data = read_limited(file, limits.max_file_bytes())
        .with_context(|| format!("Cannot read {}", source.display()))?;
    let checked = checks::check_site_file(&name, &data, &limits, allow_secrets);
    for w in &checked.warnings {
        ui::warn(w);
    }
    for e in &checked.errors {
        ui::bad(e);
    }
    if !checked.errors.is_empty() {
        bail!("Fix the errors before the upload.");
    }
    if !checked.warnings.is_empty() && !confirm("Continue with these warnings?", yes)? {
        ui::dim("Upload cancelled.");
        return Ok(());
    }

    ui::dim("Sending the file and waiting for the server...");
    let sent = send(
        data,
        yes,
        |data, replace| client.put_file(&key, site, &name, data, limits.timeout_secs, replace),
        || {
            if !io::stdin().is_terminal() {
                bail!("{site}/{name} already exists. Add --yes to replace it.");
            }
            confirm(&format!("Replace {site}/{name}?"), false)
        },
    )?;
    let Some(result) = sent else {
        ui::dim("Upload cancelled. Nothing was uploaded.");
        return Ok(());
    };

    let site = result.site;
    let action = if result.replaced {
        "Replaced"
    } else {
        "Created"
    };
    ui::ok(format_args!("{action} {}", site.file_url(&name)?));
    ui::detail(format_args!(
        "Visibility: {}. Archived: {}.",
        site.visibility.as_str(),
        site.archived
    ));
    if result.replaced && site.visibility != Visibility::Private {
        ui::warn("Browsers may still show the old file from their cache.");
    }
    Ok(())
}

/// Opens the local file and gives its name. A dotfile is refused also with a
/// new name in the Site, or through a link: dotfiles often hold secrets.
/// Returning the open handle keeps the checked file across the server limits
/// request.
fn open_source(source: &Path) -> Result<(&str, File)> {
    // Follows a link: the Owner named this path.
    let target =
        fs::canonicalize(source).with_context(|| format!("Cannot open {}", source.display()))?;
    let meta =
        fs::metadata(&target).with_context(|| format!("Cannot open {}", source.display()))?;
    ensure!(
        !meta.is_dir(),
        "{} is a folder. shelf put sends one file. For a folder, use shelf upload.",
        source.display()
    );
    ensure!(meta.is_file(), "{} is not a file.", source.display());
    let name = check_names(source, &target)?;
    let file = File::open(&target).with_context(|| format!("Cannot open {}", source.display()))?;
    let open_meta = file
        .metadata()
        .with_context(|| format!("Cannot open {}", source.display()))?;
    ensure!(open_meta.is_file(), "{} is not a file.", source.display());
    Ok((name, file))
}

/// target is source with its links resolved: a link to a dotfile is refused
/// too.
fn check_names<'a>(source: &'a Path, target: &Path) -> Result<&'a str> {
    let name = source
        .file_name()
        .and_then(|n| n.to_str())
        .with_context(|| format!("{}: the name is not valid text.", source.display()))?;
    ensure!(
        !name.starts_with('.'),
        "{name} is a dotfile. Dotfiles are not uploaded."
    );
    let target = target.file_name().unwrap_or_default().to_string_lossy();
    ensure!(
        !target.starts_with('.'),
        "{name} is a link to {target}, a dotfile. Dotfiles are not uploaded."
    );
    Ok(name)
}

/// "<site>/<file-path>" to the Site path and the name in the Site. A dest
/// that ends in "/" is a folder, and the file keeps its local name.
fn split_dest<'a>(source: &Path, local_name: &str, dest: &'a str) -> Result<(&'a str, String)> {
    ensure!(
        !dest.contains('\\'),
        "Use / between folder names in the Site."
    );
    let Some((site, name)) = dest.split_once('/') else {
        bail!(
            "Use <site>/<file-path>, for example: shelf put {} {dest}/{local_name}",
            source.display()
        );
    };
    let mut name = name.to_owned();
    if name.is_empty() || name.ends_with('/') {
        name.push_str(local_name);
    }
    Ok((site, name))
}

/// Stops after max + 1 bytes. The extra byte makes the size check fail.
fn read_limited(reader: impl Read, max: u64) -> io::Result<Vec<u8>> {
    let mut data = Vec::new();
    reader.take(max.saturating_add(1)).read_to_end(&mut data)?;
    Ok(data)
}

/// Sends the file. If it exists, asks, then sends it again to replace the
/// old one. None means that the Owner said no.
fn send<T>(
    data: Vec<u8>,
    yes: bool,
    put: impl Fn(Vec<u8>, bool) -> Result<T>,
    ask: impl FnOnce() -> Result<bool>,
) -> Result<Option<T>> {
    if yes {
        return put(data, true).map(Some);
    }
    match put(data.clone(), false) {
        Err(e) if is_api_error(&e, 412, "file_exists") => {
            if ask()? {
                put(data, true).map(Some)
            } else {
                Ok(None)
            }
        }
        result => result.map(Some),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use shelf_core::client::ApiError;
    use std::cell::RefCell;

    #[test]
    fn destination_gives_the_site_and_the_name() {
        let split = |dest| split_dest(Path::new("in/today.json"), "today.json", dest);
        for (dest, name) in [
            ("news/x.json", "x.json"),
            ("news/data/x.json", "data/x.json"),
            ("news/", "today.json"),
            ("news/data/", "data/today.json"),
        ] {
            assert_eq!(split(dest).unwrap(), ("news", name.to_owned()));
        }
        assert!(split("news\\x.json").is_err());
        assert_eq!(
            split("news").unwrap_err().to_string(),
            "Use <site>/<file-path>, for example: shelf put in/today.json news/today.json"
        );
    }

    #[test]
    fn a_dotfile_is_refused_also_through_a_link() {
        let check = |source, target| check_names(Path::new(source), Path::new(target));
        assert_eq!(check("in/a.txt", "/x/.git/a.txt").unwrap(), "a.txt");
        for (source, target) in [
            ("in/.env", "/x/.env"),
            ("config.txt", "/x/.env"),
            (".env", "/x/config.txt"),
        ] {
            let err = check(source, target).unwrap_err().to_string();
            assert!(err.contains("dotfile"), "{err}");
        }
    }

    #[test]
    fn the_read_stops_after_the_limit() {
        assert_eq!(read_limited(io::repeat(1), 3).unwrap().len(), 4);
        assert_eq!(read_limited(&b"ab"[..], 3).unwrap(), b"ab");
    }

    #[test]
    fn an_existing_file_is_replaced_only_after_a_yes() {
        let api_error = |status, code: &str| ApiError {
            status,
            code: code.into(),
            message: "refused".into(),
        };
        for (status, code, answer, expected, sent) in [
            (412, "file_exists", true, Some(Some(())), &[false, true][..]),
            (412, "file_exists", false, Some(None), &[false]),
            (409, "not_a_folder", true, None, &[false]),
            (500, "file_exists", true, None, &[false]),
            (408, "file_exists", true, None, &[false]),
        ] {
            let calls = RefCell::new(vec![]);
            let put = |data: Vec<u8>, replace| {
                assert_eq!(data, b"x");
                calls.borrow_mut().push(replace);
                if replace {
                    Ok(())
                } else {
                    Err(api_error(status, code).into())
                }
            };
            let got = send(b"x".to_vec(), false, put, || Ok(answer)).ok();
            assert_eq!(got, expected);
            assert_eq!(*calls.borrow(), sent);
        }
    }
}
