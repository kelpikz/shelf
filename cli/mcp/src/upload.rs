//! Check and upload. The AI app sends the file contents: the MCP can run on a
//! different computer, so a local path has no use.

use std::fs::{self, File};
use std::io::Write;
use std::path::PathBuf;

use anyhow::{Context, Result, bail};
use base64::{Engine, prelude::BASE64_STANDARD};
use rmcp::schemars::{self, JsonSchema};
use serde::Deserialize;
use serde_json::{Value, json};
use shelf_core::checks::{self, DEFAULT_LIMITS, Limits, Upload};
use shelf_core::client::{SiteChange, SiteKind, Visibility};
use shelf_core::pack::pack;
use tempfile::TempDir;

use crate::key::Shelf;
use crate::tools::check_name;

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
enum Encoding {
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

pub(super) fn check(shelf: &Shelf, args: &CheckArgs) -> Result<Value> {
    // The same as `shelf check`: the defaults when there is no key or no answer.
    let (limits, from) = match shelf
        .connect()
        .and_then(|(client, key)| client.limits(&key))
    {
        Ok(limits) => (limits, "server"),
        Err(_) => (DEFAULT_LIMITS, "defaults"),
    };
    let up = run_checks(args.kind, &args.files, &limits, args.allow_secrets)?;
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

pub(super) fn upload(shelf: &Shelf, args: UploadArgs) -> Result<Value> {
    check_name(args.name.as_deref())?; // before the upload, not after
    let (client, key) = shelf.connect()?;
    let limits = client.limits(&key)?;
    let up = run_checks(args.kind, &args.files, &limits, args.allow_secrets)?;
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
    let old = client.check_path(&key, &args.path)?;
    if let Some(site) = old.as_ref().filter(|_| !args.replace) {
        bail!(
            "Nothing was uploaded. A Site is at this path: {}. To replace all its files, ask the Owner, then set replace to true. It is {}, and the new files will be too. Archived: {}.",
            site.url,
            site.visibility.as_str(),
            site.archived
        );
    }
    let kind = match args.kind {
        Kind::File => SiteKind::File,
        Kind::Folder => SiteKind::Folder,
    };
    let mut site = client.upload(&key, &args.path, kind, archive, limits.timeout_secs)?;
    if args.name.is_some() || args.description.is_some() {
        let info = SiteChange::info(args.name, args.description);
        site = client
            .change_site(&key, &args.path, info)
            .context("The files are uploaded, but the name and the description are not saved.")?;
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
fn run_checks(
    kind: Kind,
    files: &[FileArg],
    limits: &Limits,
    allow_secrets: bool,
) -> Result<Upload> {
    if kind == Kind::File && (files.len() != 1 || files[0].name.contains('/')) {
        bail!("For kind \"file\", send exactly one file, with no folder in its name.");
    }
    if files.len() > limits.entries {
        bail!("More than {} files and folders.", limits.entries);
    }
    let dir = TempDir::new().context("Cannot make a temp folder.")?;
    for file in files {
        write(&dir, file)?;
    }
    let source = match kind {
        Kind::File => dir.path().join(&files[0].name),
        Kind::Folder => dir.path().to_path_buf(),
    };
    let mut up = checks::check(&source, limits, allow_secrets)?;
    for error in &mut up.errors {
        *error = error.replace("add --allow-secrets", "set allow_secrets to true");
    }
    Ok(up)
}

fn write(dir: &TempDir, file: &FileArg) -> Result<()> {
    let name = &file.name;
    // The name comes from outside. It must stay in the temp folder on all systems.
    let safe = name
        .split('/')
        .all(|part| !matches!(part, "" | "." | "..") && !part.contains(['\\', ':', '\0']));
    if !safe {
        bail!("{name:?} is not a valid file name. Use a name like \"css/site.css\".");
    }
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
        .with_context(|| format!("Cannot use the file {name}. Is the name in the list two times?"))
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
        ] {
            let got = run_checks(Kind::Folder, &files(&[name]), &DEFAULT_LIMITS, false);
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
        let run = |kind, names: &[&str]| run_checks(kind, &files(names), &DEFAULT_LIMITS, false);
        let up = run(Kind::Folder, &["index.html", "css/a.css", ".env"]).unwrap();
        assert_eq!(up.files, ["css/a.css", "index.html"]);
        assert_eq!(up.data, [b"x", b"x"]);
        assert_eq!(up.skipped, [".env"]);
        assert_eq!(run(Kind::Folder, &["a.html"]).unwrap().errors.len(), 1);
        assert_eq!(
            run(Kind::File, &["index.html"]).unwrap().kind,
            checks::Kind::File
        );
        assert!(run(Kind::File, &["a", "b"]).is_err());
        assert!(run(Kind::File, &[]).is_err());
        assert!(run(Kind::Folder, &["index.html", "index.html"]).is_err());
    }
}
