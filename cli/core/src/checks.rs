//! Upload checks: which local files an upload sends, and what to fix first.
//! The server checks the same limits; the CLI finds them before a long upload.

use std::collections::HashSet;
use std::fs;
use std::path::{Path, PathBuf};

use anyhow::{Context, Result, bail};
use serde::Deserialize;

use crate::util::size;
use crate::{links, secrets};

pub const MAX_NAME: usize = 1024;
pub const MAX_SEGMENT: usize = 255;
pub const MAX_SLASHES: usize = 15;

/// A name inside a Site uses "/" on every system.
pub fn validate_relative_name(name: &str) -> Result<()> {
    validate_name(name, false)
}

/// A folder upload can contain dotfiles and node_modules. The caller skips
/// them before writing any files. Their depth does not count, but traversal
/// is invalid even in skipped names.
pub fn validate_folder_upload_name(name: &str) -> Result<()> {
    validate_name(name, name.split('/').any(is_skipped))
}

fn validate_name(name: &str, skipped: bool) -> Result<()> {
    if name.len() > MAX_NAME
        || (!skipped && name.matches('/').count() > MAX_SLASHES)
        || name.contains(['\\', ':'])
        || name.contains(char::is_control)
        || name.split('/').any(|p| {
            matches!(p, "" | "." | "..")
                || p.len() > MAX_SEGMENT
                || (!skipped && (p.starts_with('.') || p == "node_modules"))
        })
    {
        bail!("Use a file or folder name like data/notes.txt inside the Site.");
    }
    Ok(())
}

/// Windows does not allow these characters in a file name.
const WINDOWS_INVALID: [char; 6] = ['?', '*', '"', '<', '>', '|'];

/// Windows also interprets some names as devices, and removes "." and " " at
/// the end.
pub fn validate_local_name(name: &str) -> Result<()> {
    validate_relative_name(name)?;
    for part in name.split('/') {
        let stem = part
            .split('.')
            .next()
            .unwrap()
            .trim_end_matches(' ')
            .to_ascii_uppercase();
        let device = matches!(
            stem.as_str(),
            "CON" | "NUL" | "PRN" | "AUX" | "CONIN$" | "CONOUT$"
        ) || stem
            .strip_prefix("COM")
            .or_else(|| stem.strip_prefix("LPT"))
            .is_some_and(|n| n.chars().count() == 1 && "0123456789¹²³".contains(n));
        if device || part.ends_with(['.', ' ']) {
            bail!("Cannot save {part:?} as a local file or folder.");
        }
    }
    Ok(())
}

impl Limits {
    pub fn download_timeout(self) -> std::time::Duration {
        std::time::Duration::from_secs(self.timeout_secs.saturating_add(60))
    }

    /// One file is sent unpacked, so both byte limits apply to it.
    pub fn max_file_bytes(self) -> u64 {
        self.packed.min(self.bytes)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    File,
    Folder,
}

/// The upload limits, from GET /api/v1/limits.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Deserialize)]
pub struct Limits {
    #[serde(rename = "max_unpacked_bytes")]
    pub bytes: u64, // all files, unpacked
    #[serde(rename = "max_files")]
    pub entries: usize, // files and folders
    #[serde(rename = "max_upload_bytes")]
    pub packed: u64, // the .tar.gz
    #[serde(rename = "upload_timeout_seconds")]
    pub timeout_secs: u64, // the server's upload timeout
}

/// The server's defaults, for `shelf check` without a server.
pub const DEFAULT_LIMITS: Limits = Limits {
    bytes: 50 << 20,
    entries: 10_000,
    packed: 10 << 20,
    timeout_secs: 120,
};

/// Skipped at any depth, as are names that start with ".". __MACOSX comes
/// from zip files made on macOS.
const SKIP: [&str; 2] = ["node_modules", "__MACOSX"];

/// If an upload leaves out a file or folder with this name (one part, no "/").
pub fn is_skipped(name: &str) -> bool {
    name.starts_with('.') || SKIP.contains(&name)
}

#[derive(Debug)]
pub struct Upload {
    pub kind: Kind,
    pub root: PathBuf,        // the folder; for one file, its parent
    pub files: Vec<String>,   // relative to root, "/"-separated, sorted
    pub data: Vec<Vec<u8>>,   // the content of each file; empty if a limit fails
    pub bytes: u64,           // all files
    pub skipped: Vec<String>, // sorted; folders end in "/"
    pub warnings: Vec<String>,
    pub errors: Vec<String>, // an error stops the upload
}

/// allow_secrets makes a secret a warning, not an error.
pub fn check(path: &Path, limits: &Limits, allow_secrets: bool) -> Result<Upload> {
    // Follows a link: the Owner named this path.
    let meta = fs::metadata(path).with_context(|| format!("Cannot open {}", path.display()))?;
    let mut up = Upload {
        kind: Kind::Folder,
        root: path.to_path_buf(),
        files: Vec::new(),
        data: Vec::new(),
        bytes: 0,
        skipped: Vec::new(),
        warnings: Vec::new(),
        errors: Vec::new(),
    };

    if meta.is_dir() {
        walk(path, "", limits, &mut up)?;
        up.files.sort();
        up.skipped.sort();
        // Exact case: the server does not find Index.html for /path/.
        if !up.files.iter().any(|f| f == "index.html") {
            up.errors
                .push("The folder has no index.html at its top.".into());
        }
        for f in &up.files {
            // A browser reads "#" as a fragment and "?" as a query, not as part of the name.
            if f.contains(['#', '?']) {
                up.warnings.push(format!(
                    "{f} has \"#\" or \"?\" in its name. A plain link to it breaks."
                ));
            }
        }
    } else if meta.is_file() {
        let name = path
            .file_name()
            .and_then(|n| n.to_str())
            .with_context(|| format!("{}: the name is not valid text.", path.display()))?;
        up.kind = Kind::File;
        up.root = path.parent().unwrap_or(Path::new("")).to_path_buf();
        up.bytes = meta.len();
        if name.starts_with('.') {
            up.errors
                .push(format!("{name} is a dotfile. Dotfiles are not uploaded."));
        }
        up.files.push(name.into());
    } else {
        bail!("{} is not a file or a folder.", path.display());
    }

    if up.files.len() + folders(&up.files) > limits.entries {
        up.errors
            .push(format!("More than {} files and folders.", limits.entries));
    }
    if up.bytes > limits.bytes {
        up.errors
            .push(format!("More than {} of files.", size(limits.bytes)));
    }
    // Only within the limits. Each file is read once: the checks and the pack
    // use the same bytes, so a later change on the disk is not sent unchecked.
    if up.errors.is_empty() {
        up.data = up
            .files
            .iter()
            .map(|f| fs::read(up.root.join(f)).with_context(|| format!("Cannot read {f}")))
            .collect::<Result<_>>()?;
        up.warnings
            .extend(links::check(&up.files, &up.data, up.kind == Kind::File));
        for s in secrets::check(&up.files, &up.data) {
            if allow_secrets {
                up.warnings.push(s);
            } else {
                up.errors
                    .push(format!("{s} If it is not a secret, add --allow-secrets."));
            }
        }
    }
    Ok(up)
}

/// The result of check_site_file.
#[derive(Debug, Default)]
pub struct SingleFileCheck {
    pub warnings: Vec<String>,
    pub errors: Vec<String>, // an error stops the upload
}

/// Checks one file for an existing folder Site. name is the name in the Site.
/// No link check: the other files of the Site are not here.
pub fn check_site_file(
    name: &str,
    data: &[u8],
    limits: &Limits,
    allow_secrets: bool,
) -> SingleFileCheck {
    let mut result = SingleFileCheck::default();
    // The local rules too: shelf fetch must be able to save the file on Windows.
    if let Err(e) = validate_local_name(name) {
        result
            .errors
            .push(format!("{name:?} is not a valid file name. {e}"));
    } else if name.contains(WINDOWS_INVALID) {
        result.errors.push(format!(
            "{name:?} is not a valid file name. Cannot save names with ? * \" < > | on Windows."
        ));
    } else if let Some(part) = name.split('/').find(|p| is_skipped(p)) {
        // A later shelf upload of the whole folder would leave the file out.
        result.errors.push(format!(
            "{name:?} is not a valid file name. An upload skips {part:?}."
        ));
    }
    let max = limits.max_file_bytes();
    if data.len() as u64 > max {
        result
            .errors
            .push(format!("The file is larger than {}.", size(max)));
    }
    if !result.errors.is_empty() {
        return result;
    }
    // "?" is an error above.
    if name.contains('#') {
        result.warnings.push(format!(
            "{name} has \"#\" in its name. A plain link to it breaks."
        ));
    }
    for s in secrets::check(&[name.to_string()], &[data]) {
        if allow_secrets {
            result.warnings.push(s);
        } else {
            result
                .errors
                .push(format!("{s} If it is not a secret, add --allow-secrets."));
        }
    }
    result
}

/// Adds the files under dir to up. prefix is dir relative to the root: "" or
/// "a/b/".
fn walk(dir: &Path, prefix: &str, limits: &Limits, up: &mut Upload) -> Result<()> {
    let entries = fs::read_dir(dir).with_context(|| format!("Cannot read {}", dir.display()))?;
    for entry in entries {
        // Over the limit on files alone: check reports it, so stop here
        // and do not walk a very large tree.
        if up.files.len() > limits.entries {
            return Ok(());
        }
        let entry = entry.with_context(|| format!("Cannot read {}", dir.display()))?;
        let raw = entry.file_name();
        let Some(name) = raw.to_str() else {
            up.errors.push(format!(
                "{prefix}{}: the name is not valid text.",
                raw.to_string_lossy()
            ));
            continue;
        };
        let rel = format!("{prefix}{name}");
        // DirEntry::file_type does not follow links (lstat, not stat), so a
        // link is neither a file nor a folder. On Windows, junctions too.
        let ft = entry
            .file_type()
            .with_context(|| format!("Cannot read {}", entry.path().display()))?;

        if is_skipped(name) || !(ft.is_file() || ft.is_dir()) {
            up.skipped.push(if ft.is_dir() { rel + "/" } else { rel });
        } else if ft.is_dir() {
            walk(&entry.path(), &format!("{rel}/"), limits, up)?;
        } else {
            let meta = entry
                .metadata()
                .with_context(|| format!("Cannot read {}", entry.path().display()))?;
            up.bytes += meta.len();
            up.files.push(rel);
        }
    }
    Ok(())
}

/// The folders that the file names make: "a/b/c.txt" makes "a" and "a/b".
/// The server counts them toward the limit; empty folders are not sent.
fn folders(files: &[String]) -> usize {
    files
        .iter()
        .flat_map(|f| f.match_indices('/').map(|(i, _)| &f[..i]))
        .collect::<HashSet<_>>()
        .len()
}

#[cfg(test)]
mod tests {
    use std::fs;

    use tempfile::TempDir;

    use super::*;

    /// A temp folder with each file (content "x") and its parent folders.
    fn tree(files: &[&str]) -> TempDir {
        let dir = TempDir::new().unwrap();
        for f in files {
            let p = dir.path().join(f);
            fs::create_dir_all(p.parent().unwrap()).unwrap();
            fs::write(p, "x").unwrap();
        }
        dir
    }

    #[test]
    fn folder_skips_dotfiles_and_build_folders() {
        let dir = tree(&[
            "index.html",
            "css/site.css",
            "img/a.png",
            "img/.DS_Store",
            ".env",
            ".git/config",
            "node_modules/x/index.js",
            "__MACOSX/._a.png",
        ]);
        let up = check(dir.path(), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(up.kind, Kind::Folder);
        assert_eq!(up.root, dir.path());
        assert_eq!(up.files, ["css/site.css", "img/a.png", "index.html"]);
        assert_eq!(up.bytes, 3);
        assert_eq!(
            up.skipped,
            [
                ".env",
                ".git/",
                "__MACOSX/",
                "img/.DS_Store",
                "node_modules/"
            ]
        );
        assert!(up.warnings.is_empty());
        assert!(up.errors.is_empty());
    }

    #[test]
    fn folder_needs_index_html_at_its_top_with_the_exact_case() {
        let nested = tree(&["about/index.html"]);
        assert_eq!(
            check(nested.path(), &DEFAULT_LIMITS, false)
                .unwrap()
                .errors
                .len(),
            1
        );
        let upper = tree(&["Index.html"]);
        assert_eq!(
            check(upper.path(), &DEFAULT_LIMITS, false)
                .unwrap()
                .errors
                .len(),
            1
        );
    }

    #[test]
    fn one_file() {
        let dir = tree(&["notes.pdf", ".env"]);
        let up = check(&dir.path().join("notes.pdf"), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(up.kind, Kind::File);
        assert_eq!(up.root, dir.path());
        assert_eq!(up.files, ["notes.pdf"]);
        assert_eq!(up.bytes, 1);
        assert!(up.errors.is_empty());

        let dotfile = check(&dir.path().join(".env"), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(dotfile.errors.len(), 1);
    }

    #[test]
    fn limits_count_files_and_folders() {
        // index.html, a/, a/b/, a/b/c.txt: 4 entries, 2 bytes.
        let dir = tree(&["index.html", "a/b/c.txt"]);
        let at_limit = Limits {
            bytes: 2,
            entries: 4,
            ..DEFAULT_LIMITS
        };
        assert!(
            check(dir.path(), &at_limit, false)
                .unwrap()
                .errors
                .is_empty()
        );
        let few = Limits {
            bytes: 2,
            entries: 3,
            ..DEFAULT_LIMITS
        };
        assert_eq!(check(dir.path(), &few, false).unwrap().errors.len(), 1);
        let small = Limits {
            bytes: 1,
            entries: 4,
            ..DEFAULT_LIMITS
        };
        assert_eq!(check(dir.path(), &small, false).unwrap().errors.len(), 1);
    }

    #[test]
    fn warns_about_hash_in_a_name() {
        // Windows does not allow "?" in a file name, so only "#" is tested.
        let dir = tree(&["index.html", "photo#1.png"]);
        let up = check(dir.path(), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(up.warnings.len(), 1);
        assert!(up.errors.is_empty());
    }

    #[test]
    fn folder_runs_the_link_checks() {
        let dir = tree(&["index.html"]);
        fs::write(dir.path().join("index.html"), "<img src=\"/a.png\">").unwrap();
        let up = check(dir.path(), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(up.warnings.len(), 1);
        assert!(up.warnings[0].starts_with("index.html:1: /a.png"));
    }

    #[test]
    fn a_secret_stops_the_upload_unless_allowed() {
        let dir = tree(&["index.html", "app.js"]);
        // Built at run time, so that no scanner finds a token in this file.
        let token = format!("ghp_{}", "a".repeat(36));
        fs::write(
            dir.path().join("app.js"),
            format!("\n\nlet t = \"{token}\";"),
        )
        .unwrap();

        let up = check(dir.path(), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(up.errors.len(), 1);
        assert!(up.errors[0].starts_with("app.js:3: "));
        assert!(!up.errors[0].contains(&token));

        let allowed = check(dir.path(), &DEFAULT_LIMITS, true).unwrap();
        assert!(allowed.errors.is_empty());
        assert_eq!(allowed.warnings.len(), 1);
    }

    #[test]
    fn site_file_name_must_be_safe_on_every_system() {
        let errors = |name: &str| check_site_file(name, b"x", &DEFAULT_LIMITS, false).errors;
        let deepest = "a/".repeat(MAX_SLASHES) + "a";
        for name in ["x.json", "data/2026/x.json", &deepest] {
            assert!(errors(name).is_empty(), "{name}");
        }
        for name in [
            "",
            "aux.json",
            "data/a.",
            ".env",
            "data/.git/x",
            "node_modules/x",
            "__MACOSX/data.json",
            "a/__MACOSX/b.json",
            "../x",
            "a//x",
            "a\\x",
            "C:x",
            "a\nb",
            &"a".repeat(MAX_SEGMENT + 1),
            &("a/".repeat(MAX_SLASHES + 1) + "a"),
            &format!("{0}/{0}/{0}/{0}/{0}", "a".repeat(MAX_SEGMENT)),
        ] {
            assert_eq!(errors(name).len(), 1, "{name}");
        }
    }

    #[test]
    fn site_file_refuses_characters_that_windows_does_not_allow_without_breaking_unix_fetch() {
        assert!(validate_local_name("a/b #1%.json").is_ok());
        for c in ['?', '*', '"', '<', '>', '|'] {
            for name in [format!("a{c}.json"), format!("a{c}b/x.json")] {
                let errors = check_site_file(&name, b"x", &DEFAULT_LIMITS, false).errors;
                assert_eq!(errors.len(), 1, "{name}");
                // Existing Sites on Unix can still be fetched.
                assert!(validate_local_name(&name).is_ok(), "{name}");
                assert!(validate_relative_name(&name).is_ok(), "{name}");
            }
        }
    }

    #[test]
    fn site_file_size_uses_the_smaller_byte_limit() {
        for (packed, bytes) in [(3, 50), (50, 3)] {
            let limits = Limits {
                packed,
                bytes,
                ..DEFAULT_LIMITS
            };
            let errors = |data: &[u8]| check_site_file("x", data, &limits, false).errors;
            assert!(errors(b"123").is_empty());
            assert_eq!(errors(b"1234"), ["The file is larger than 3 bytes."]);
        }
    }

    #[test]
    fn site_file_warns_about_its_name_but_not_about_links() {
        let html = b"<img src=\"/a.png\"><a href=\"missing.html\">x</a>";
        for (name, warnings) in [("a/page.html", 0), ("a#1.html", 1)] {
            let got = check_site_file(name, html, &DEFAULT_LIMITS, false);
            assert_eq!(got.warnings.len(), warnings, "{name}");
            assert!(got.errors.is_empty(), "{name}");
        }
    }

    #[test]
    fn a_secret_stops_a_site_file_unless_allowed() {
        let token = format!("ghp_{}", "a".repeat(36));
        let data = format!("\n{token}");
        let got = check_site_file("data/x.txt", data.as_bytes(), &DEFAULT_LIMITS, false);
        assert_eq!(got.errors.len(), 1);
        assert!(got.errors[0].starts_with("data/x.txt:2: "));
        assert!(got.errors[0].contains("--allow-secrets"));
        assert!(!got.errors[0].contains(&token));

        let got = check_site_file("data/x.txt", data.as_bytes(), &DEFAULT_LIMITS, true);
        assert!(got.errors.is_empty());
        assert_eq!(got.warnings.len(), 1);
    }

    #[test]
    fn skips_symlinks() {
        let dir = tree(&["index.html", "data/a.txt"]);
        let link = dir.path().join("link");
        #[cfg(unix)]
        let made = std::os::unix::fs::symlink(dir.path().join("data"), &link);
        #[cfg(windows)]
        let made = std::os::windows::fs::symlink_dir(dir.path().join("data"), &link);
        if made.is_err() {
            // Windows needs Developer Mode or admin rights for a symlink.
            eprintln!("skipped: cannot make a symlink on this computer");
            return;
        }
        let up = check(dir.path(), &DEFAULT_LIMITS, false).unwrap();
        assert_eq!(up.files, ["data/a.txt", "index.html"]);
        assert_eq!(up.skipped, ["link"]);
    }
}
