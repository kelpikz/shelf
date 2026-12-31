//! Check and upload. The AI app sends the file contents: the MCP can run on a
//! different computer, so a local path has no use.

use std::collections::{BTreeSet, HashSet};
use std::fmt;
use std::fs::{self, File};
use std::io::{ErrorKind, Write};
use std::path::PathBuf;

use anyhow::{Context, Result, anyhow, bail};
use base64::{Engine, prelude::BASE64_STANDARD};
use rmcp::schemars::{self, JsonSchema};
use serde::Deserialize;
use serde_json::{Value, json};
use shelf_core::checks::{self, DEFAULT_LIMITS, Limits, Upload};
use shelf_core::client::{self, SiteChange, SiteKind, Visibility};
use shelf_core::pack::pack;
use tempfile::TempDir;
use tokio::sync::Mutex;

use crate::Shelf;
use crate::tools::check_info;

/// Returned when files were already uploaded, so the caller must not trigger
/// an automatic OAuth retry or hide the partial-success message.
#[derive(Debug)]
pub(super) struct PartialUploadError(pub String);

impl fmt::Display for PartialUploadError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

impl std::error::Error for PartialUploadError {}

/// Checks, uploads and fetches share the memory limit. Two uploads must
/// not both find a new path free.
pub(super) static ONE: Mutex<()> = Mutex::const_new(());

#[derive(Clone, Copy, Deserialize, JsonSchema, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Kind {
    /// One file at /path. Send exactly one file.
    File,
    /// A folder at /path/. It needs an index.html at its top.
    Folder,
}

#[derive(Clone, Copy, Default, Deserialize, JsonSchema)]
#[serde(rename_all = "snake_case")]
pub(super) enum Encoding {
    #[default]
    Text,
    /// For images and other binary files.
    Base64,
}

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
struct FileArg {
    /// The name in the Site, with "/" between folders, for example "css/site.css".
    name: String,
    content: String,
    #[serde(default)]
    encoding: Encoding,
}

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
pub(super) struct CheckArgs {
    kind: Kind,
    /// All the files of the Site.
    files: Vec<FileArg>,
    /// Show found secrets as warnings, not errors. Ask the Owner first.
    #[serde(default)]
    allow_secrets: bool,
}

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
pub(super) struct UploadArgs {
    /// The Site path, for example "notes".
    path: String,
    kind: Kind,
    /// All the files of the Site. An upload replaces the whole Site.
    files: Vec<FileArg>,
    /// Replace the Site that is at this path now. Ask the Owner first.
    #[serde(default)]
    replace: bool,
    /// Upload with the warnings that the checks found.
    #[serde(default)]
    accept_warnings: bool,
    /// Show found secrets as warnings, not errors. Ask the Owner first.
    #[serde(default)]
    allow_secrets: bool,
    /// Set the name of the Site.
    name: Option<String>,
    /// Set the description of the Site.
    description: Option<String>,
}

pub(super) fn check(shelf: &Shelf, token: &str, args: CheckArgs) -> Result<Value> {
    // Use defaults only when the server is unreachable; propagate auth refusals.
    let client = shelf.client()?;
    let (limits, from) = match client.limits(token) {
        Ok(limits) => (limits, "server"),
        Err(e) if client::is_unauthorized(&e) || client::is_insufficient_scope(&e) => {
            return Err(e);
        }
        Err(_) => (DEFAULT_LIMITS, "defaults"),
    };
    let up = run_checks(args.kind, args.files, &limits, args.allow_secrets)?;
    let packed = if up.errors.is_empty() {
        Some(pack(&up, limits.packed)?.len())
    } else {
        None
    };
    Ok(json!({
        "ready": up.errors.is_empty(),
        "limits_from": from,
        "files": up.files,
        "bytes": up.bytes,
        "packed_bytes": packed,
        "not_uploaded": up.skipped,
        "warnings": up.warnings,
        "errors": up.errors,
    }))
}

pub(super) fn upload(shelf: &Shelf, token: &str, args: UploadArgs) -> Result<Value> {
    check_info(args.name.as_deref(), args.description.as_deref())?; // before the upload, not after
    let client = shelf.client()?;
    let limits = client.limits(token)?;
    let mut up = run_checks(args.kind, args.files, &limits, args.allow_secrets)?;
    if !up.errors.is_empty() {
        bail!(
            "Nothing was uploaded. Fix these errors:\n{}",
            up.errors.join("\n")
        );
    }
    if !up.warnings.is_empty() && !args.accept_warnings {
        bail!(
            "Nothing was uploaded. Fix these warnings, or set accept_warnings to true:\n{}",
            up.warnings.join("\n")
        );
    }
    let archive = pack(&up, limits.packed)?;
    up.data = Vec::new(); // free it before the upload
    let old = client.check_path(token, &args.path)?;
    if let Some(site) = old.as_ref().filter(|_| !args.replace) {
        // The server refuses shelf_put_file on a file Site.
        let one_file = match site.kind {
            SiteKind::Folder => {
                " To add or update one file without removing the rest, use shelf_put_file instead."
            }
            SiteKind::File => "",
        };
        bail!(
            "Nothing was uploaded. A Site is at this path: {}.{one_file} To replace all its files, ask the Owner, then set replace to true. It is {}, and the new files will be too. Archived: {}.",
            site.url,
            site.visibility.as_str(),
            site.archived
        );
    }
    let kind = match args.kind {
        Kind::File => SiteKind::File,
        Kind::Folder => SiteKind::Folder,
    };
    let mut site = client.upload(
        token,
        &args.path,
        kind,
        archive,
        limits.timeout_secs,
        args.replace,
    )?;
    if args.name.is_some() || args.description.is_some() {
        let info = SiteChange::info(args.name, args.description);
        site = match client.change_site(token, &args.path, info) {
            Ok(site) => site,
            Err(e) => {
                let detail = if client::is_unauthorized(&e) {
                    "Your Shelf login ended or was cancelled. Check the Site with shelf_info and update the name or description after reconnecting.".to_string()
                } else {
                    e.chain()
                        .map(|c| c.to_string())
                        .collect::<Vec<_>>()
                        .join("\n")
                };
                return Err(PartialUploadError(format!(
                    "The files are uploaded, but the name and the description are not saved.\n{detail}"
                ))
                .into());
            }
        };
    }
    let mut result = json!({
        "site": site,
        "replaced": old.is_some(),
        "files": up.files,
        "not_uploaded": up.skipped,
        "warnings": up.warnings,
    });
    if old.is_some() && site.visibility != Visibility::Private {
        result["note"] = json!("Browsers can show old files from their cache.");
    }
    Ok(result)
}

/// Writes the files to a temp folder, so that the CLI's own checks can run on them.
/// Takes the files, to free their memory after the write.
fn run_checks(
    kind: Kind,
    files: Vec<FileArg>,
    limits: &Limits,
    allow_secrets: bool,
) -> Result<Upload> {
    if kind == Kind::File && (files.len() != 1 || files[0].name.contains('/')) {
        bail!("For kind \"file\", send exactly one file, with no folder in its name.");
    }
    for file in &files {
        match kind {
            Kind::File => checks::validate_relative_name(&file.name),
            Kind::Folder => checks::validate_folder_upload_name(&file.name),
        }
        .with_context(|| format!("{:?} is not a valid file name.", file.name))?;
    }
    // As in the CLI, skipped files do not count. They never reach the disk.
    let mut skipped = BTreeSet::new();
    let files: Vec<FileArg> = files
        .into_iter()
        .filter(|file| match skipped_part(&file.name) {
            Some(part) if kind == Kind::Folder => {
                skipped.insert(part.to_owned());
                false
            }
            _ => true,
        })
        .collect();
    // Before the disk: many small files and folders can fill it.
    let mut folders = HashSet::new();
    for file in &files {
        folders.extend(file.name.match_indices('/').map(|(i, _)| &file.name[..i]));
        if files.len() + folders.len() > limits.entries {
            bail!("More than {} files and folders.", limits.entries);
        }
    }
    let dir = TempDir::new().context("Cannot make a temp folder.")?;
    let source = match kind {
        Kind::File => dir.path().join(&files[0].name),
        Kind::Folder => dir.path().to_path_buf(),
    };
    for file in files {
        write(&dir, &file)?;
    }
    let mut up = checks::check(&source, limits, allow_secrets)?;
    up.skipped.extend(skipped);
    for error in &mut up.errors {
        *error = error.replace("add --allow-secrets", "set allow_secrets to true");
    }
    Ok(up)
}

/// The first part of the name that an upload leaves out, as the CLI shows it:
/// ".env", or "a/node_modules/" for a folder.
fn skipped_part(name: &str) -> Option<&str> {
    let mut start = 0;
    for part in name.split_inclusive('/') {
        let end = start + part.len();
        if checks::is_skipped(part.trim_end_matches('/')) {
            return Some(&name[..end]);
        }
        start = end;
    }
    None
}

fn write(dir: &TempDir, file: &FileArg) -> Result<()> {
    let name = &file.name;
    let decoded;
    let bytes = match file.encoding {
        Encoding::Text => file.content.as_bytes(),
        Encoding::Base64 => {
            decoded = BASE64_STANDARD
                .decode(&file.content)
                .with_context(|| format!("{name}: the content is not valid base64."))?;
            &decoded
        }
    };
    let path: PathBuf = dir.path().join(name);
    fs::create_dir_all(path.parent().expect("a file in the temp folder"))
        .and_then(|()| File::create_new(&path)?.write_all(bytes))
        .map_err(|e| match e.kind() {
            ErrorKind::AlreadyExists => anyhow!("The file {name} is in the list two times."),
            _ => anyhow!("Cannot write the file {name} on the MCP server: {e}"),
        })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn files(names: &[&str]) -> Vec<FileArg> {
        names
            .iter()
            .map(|name| FileArg {
                name: (*name).into(),
                content: "eA==".into(),
                encoding: Encoding::Base64,
            })
            .collect()
    }

    #[test]
    fn unsafe_names_never_reach_the_disk() {
        for name in [
            "../x",
            "a/../../x",
            "/etc/x",
            "C:/x",
            "C:x",
            "a\\..\\x",
            "a//x",
            "a/",
            "",
            ".",
            "x\0",
            "x\u{0085}",
        ] {
            let got = run_checks(Kind::Folder, files(&[name]), &DEFAULT_LIMITS, false);
            assert!(
                got.unwrap_err()
                    .to_string()
                    .contains("not a valid file name"),
                "{name}"
            );
        }
    }

    #[test]
    fn files_go_through_the_cli_checks() {
        let run = |kind, names: &[&str]| run_checks(kind, files(names), &DEFAULT_LIMITS, false);
        let up = run(Kind::Folder, &["index.html", "css/a.css", ".env"]).unwrap();
        assert_eq!(up.files, ["css/a.css", "index.html"]);
        assert_eq!(up.data, [b"x", b"x"]);
        assert_eq!(up.skipped, [".env"]);
        let up = run(
            Kind::Folder,
            &[
                "index.html",
                "a/node_modules/x/y.js",
                "a/node_modules/z",
                ".git/a",
            ],
        )
        .unwrap();
        assert_eq!(up.files, ["index.html"]);
        assert_eq!(up.skipped, [".git/", "a/node_modules/"]);
        assert_eq!(run(Kind::Folder, &["a.html"]).unwrap().errors.len(), 1);
        assert_eq!(
            run(Kind::File, &["index.html"]).unwrap().kind,
            checks::Kind::File
        );
        assert!(run(Kind::File, &["a", "b"]).is_err());
        assert!(run(Kind::File, &[]).is_err());
        assert!(run(Kind::Folder, &["index.html", "index.html"]).is_err());
    }

    #[test]
    fn limits_stop_the_files_before_the_disk() {
        let few = Limits {
            entries: 3,
            ..DEFAULT_LIMITS
        };
        // index.html, a/, a/b/, a/b/c: 4 entries.
        let got = run_checks(Kind::Folder, files(&["index.html", "a/b/c"]), &few, false);
        assert!(got.unwrap_err().to_string().contains("More than 3"));
        let deep = format!("node_modules/{}x", "a/".repeat(checks::MAX_SLASHES));
        let skipped = [
            "index.html",
            "node_modules/a",
            "node_modules/b/c",
            &deep,
            ".x",
            ".y",
        ];
        assert!(run_checks(Kind::Folder, files(&skipped), &few, false).is_ok());
        for name in [
            "a".repeat(checks::MAX_NAME + 1),
            "a".repeat(checks::MAX_SEGMENT + 1),
            "a/".repeat(checks::MAX_SLASHES + 1) + "a",
        ] {
            assert!(run_checks(Kind::Folder, files(&[&name]), &DEFAULT_LIMITS, false).is_err());
        }
    }
}
