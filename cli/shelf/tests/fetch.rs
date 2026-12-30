#[path = "../../tests/support.rs"]
mod support;

use std::fs;
use std::process::Command;
use support::*;
use tempfile::TempDir;

fn run(
    dir: &TempDir,
    args: &[&str],
    mut requests: Vec<(&'static str, Vec<u8>)>,
    ok: bool,
) -> String {
    if args[0] == "fetch" {
        requests.insert(0, ("limits", limits()));
    }
    let server = server(requests);
    let out = Command::new(env!("CARGO_BIN_EXE_shelf"))
        .args(args)
        .current_dir(dir)
        .env("SHELF_URL", &server.url)
        .env("SHELF_KEY", "test")
        .env("NO_PROXY", "*")
        .env("NO_COLOR", "1")
        .output()
        .unwrap();
    drop(server); // Join the worker and check the exact request sequence.
    let text = format!(
        "{}{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    assert_eq!(out.status.success(), ok, "{text}");
    text
}

#[test]
fn files_follows_each_cursor() {
    let dir = TempDir::new().unwrap();
    let text = run(
        &dir,
        &["files", "news/data"],
        vec![
            (
                "sites/news/files?folder=data&limit=1000",
                page("data/a", "data/a"),
            ),
            (
                "sites/news/files?folder=data&cursor=data%2Fa&limit=1000",
                page("data/b", ""),
            ),
        ],
        true,
    );
    assert!(
        text.contains("2 files")
            && text.contains("3 bytes")
            && text.find("data/a").unwrap() < text.find("data/b").unwrap()
    );
}

#[test]
fn files_stops_before_printing_a_page_from_a_new_version() {
    let dir = TempDir::new().unwrap();
    let out = run(
        &dir,
        &["files", "news"],
        vec![
            ("sites/news/files?limit=1000", page("first", "first")),
            (
                "sites/news/files?cursor=first&limit=1000",
                page_with_etag("second", "", "\"v2\""),
            ),
        ],
        false,
    );
    assert!(
        out.contains("The Site changed while listing files. Try again."),
        "{out}"
    );
    assert!(!out.contains("second"));
}

#[test]
fn single_files_use_the_basename_or_the_given_path() {
    let dir = TempDir::new().unwrap();
    let read = || vec![("sites/news/files/a/b.txt", file(b"new"))];
    run(&dir, &["fetch", "news/a/b.txt"], read(), true);
    assert_eq!(fs::read(dir.path().join("b.txt")).unwrap(), b"new");
    run(&dir, &["fetch", "news/a/b.txt"], read(), false);
    run(&dir, &["fetch", "news/a/b.txt", "copy"], read(), true);
    assert_eq!(fs::read(dir.path().join("copy")).unwrap(), b"new");
    fs::create_dir(dir.path().join("out")).unwrap();
    let site = || {
        vec![(
            "sites/news/archive",
            archive("file", &gzip(&[("notes.pdf", b"pdf")])),
        )]
    };
    for dest in ["out", "."] {
        run(&dir, &["fetch", "news", dest], site(), true);
        assert_eq!(
            fs::read(dir.path().join(dest).join("notes.pdf")).unwrap(),
            b"pdf"
        );
    }
    run(&dir, &["fetch", "news"], site(), false);
    run(&dir, &["fetch", "news", "--force"], site(), true);
    run(
        &dir,
        &["fetch", "news", "bad"],
        vec![(
            "sites/news/archive",
            archive("file", &gzip(&[("a", b""), ("b", b"")])),
        )],
        false,
    );
    assert!(!dir.path().join("bad").exists());
}

#[test]
fn a_truncated_file_does_not_replace_an_absolute_destination() {
    let dir = TempDir::new().unwrap();
    let to = dir.path().join("copy");
    fs::write(&to, b"old").unwrap();
    let mut body = file(b"new");
    body.pop();
    let args = ["fetch", "news/data/a", to.to_str().unwrap(), "--force"];
    run(&dir, &args, vec![("sites/news/files/data/a", body)], false);
    assert_eq!(fs::read(&to).unwrap(), b"old");
    run(
        &dir,
        &args,
        vec![("sites/news/files/data/a", file(b"new"))],
        true,
    );
    assert_eq!(fs::read(to).unwrap(), b"new");
}

#[test]
fn only_folder_errors_trigger_a_second_download() {
    let dir = TempDir::new().unwrap();
    let missing = |code| {
        reply(
            404,
            "application/json",
            format!(r#"{{"error":{{"code":"{code}","message":"missing"}}}}"#).as_bytes(),
            "",
        )
    };
    let path = "sites/news/files/sub/data";
    // Only the limits and file requests are expected. No archive fallback.
    let out = run(
        &dir,
        &["fetch", "news/sub/data"],
        vec![(path, missing("not_found"))],
        false,
    );
    assert!(out.contains("missing"), "{out}");
    run(
        &dir,
        &["fetch", "news/sub/data"],
        vec![
            (path, missing("is_a_folder")),
            (
                "sites/news/archive?folder=sub%2Fdata",
                archive("folder", &gzip(&[("sub/data/a.txt", b"ok")])),
            ),
        ],
        true,
    );
    assert_eq!(fs::read(dir.path().join("data/a.txt")).unwrap(), b"ok");
}

#[test]
fn fetch_creates_an_empty_subfolder() {
    let dir = TempDir::new().unwrap();
    let result = run(
        &dir,
        &["fetch", "news/empty"],
        vec![
            (
                "sites/news/files/empty",
                reply(
                    404,
                    "application/json",
                    br#"{"error":{"code":"is_a_folder","message":"folder"}}"#,
                    "",
                ),
            ),
            (
                "sites/news/archive?folder=empty",
                archive("folder", &gzip(&[])),
            ),
        ],
        true,
    );
    assert!(result.contains("Fetched 0 files (0 B) to "), "{result}");
    assert!(
        fs::read_dir(dir.path().join("empty"))
            .unwrap()
            .next()
            .is_none()
    );
}

#[test]
fn fetch_rejects_windows_device_names_before_publishing() {
    let dir = TempDir::new().unwrap();
    let data = gzip(&[("aux.html", b"hi")]);
    let error = run(
        &dir,
        &["fetch", "news"],
        vec![("sites/news/archive", archive("folder", &data))],
        false,
    );
    assert!(error.contains("Cannot save"), "{error}");
    assert!(!dir.path().join("news").exists());
}

#[test]
fn merge_checks_all_paths_and_the_trailer_before_replacing_files() {
    let dir = TempDir::new().unwrap();
    let root = dir.path().join("news");
    let get = |data: &[u8]| vec![("sites/news/archive", archive("folder", data))];
    let old = gzip(&[("a", b"old"), ("keep", b"keep")]);
    run(&dir, &["fetch", "news"], get(&old), true);
    let new = gzip(&[("a", b"new"), ("data/x", b"x")]);
    run(&dir, &["fetch", "news"], get(&new), false);
    let args = ["fetch", "news", "--force"];
    run(&dir, &args, get(&new[..new.len() - 8]), false);
    assert_eq!(fs::read_dir(&root).unwrap().count(), 2);
    assert_eq!(fs::read(root.join("a")).unwrap(), b"old");
    assert!(!root.join("data").exists());
    fs::write(root.join("data"), b"block").unwrap();
    run(&dir, &args, get(&new), false);
    assert_eq!(fs::read(root.join("a")).unwrap(), b"old");
    fs::remove_file(root.join("data")).unwrap();
    run(&dir, &args, get(&new), true);
    assert_eq!(fs::read_dir(&root).unwrap().count(), 3);
    assert_eq!(fs::read(root.join("a")).unwrap(), b"new");
    assert_eq!(fs::read(root.join("keep")).unwrap(), b"keep");
    assert_eq!(fs::read(root.join("data/x")).unwrap(), b"x");
}

#[test]
fn merge_into_an_empty_folder_without_force() {
    let dir = TempDir::new().unwrap();
    fs::create_dir(dir.path().join("out")).unwrap();
    run(
        &dir,
        &["fetch", "news", "out"],
        vec![(
            "sites/news/archive",
            archive("folder", &gzip(&[("sub/x", b"ok")])),
        )],
        true,
    );
    assert_eq!(fs::read(dir.path().join("out/sub/x")).unwrap(), b"ok");
}

#[cfg(unix)]
#[test]
fn force_preserves_file_modes_and_merges_without_a_writable_parent() {
    use std::os::unix::fs::PermissionsExt;
    let dir = TempDir::new().unwrap();
    let root = dir.path().join("out");
    fs::create_dir(&root).unwrap();
    let path = root.join("secret");
    fs::write(&path, "old").unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o600)).unwrap();
    fs::set_permissions(dir.path(), fs::Permissions::from_mode(0o555)).unwrap();
    let mode = || fs::metadata(&path).unwrap().permissions().mode() & 0o777;
    run(
        &dir,
        &["fetch", "news", "out", "--force"],
        vec![(
            "sites/news/archive",
            archive("folder", &gzip(&[("secret", b"one")])),
        )],
        true,
    );
    assert_eq!(mode(), 0o600);
    fs::set_permissions(&path, fs::Permissions::from_mode(0o640)).unwrap();
    run(
        &dir,
        &["fetch", "news/secret", "out", "--force"],
        vec![("sites/news/files/secret", file(b"two"))],
        true,
    );
    assert_eq!(mode(), 0o640);
    assert_eq!(fs::read(&path).unwrap(), b"two");
    fs::set_permissions(dir.path(), fs::Permissions::from_mode(0o700)).unwrap();
}

#[cfg(unix)]
#[test]
fn a_new_folder_uses_normal_permissions_under_the_current_umask() {
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
    let dir = TempDir::new().unwrap();
    fs::DirBuilder::new()
        .mode(0o755)
        .create(dir.path().join("reference"))
        .unwrap();
    run(
        &dir,
        &["fetch", "news"],
        vec![(
            "sites/news/archive",
            archive("folder", &gzip(&[("x", b"ok")])),
        )],
        true,
    );
    let mode = |name: &str| {
        fs::metadata(dir.path().join(name))
            .unwrap()
            .permissions()
            .mode()
            & 0o777
    };
    assert_eq!(mode("news"), mode("reference"));
}

#[cfg(any(unix, windows))]
#[test]
fn links_are_allowed_above_the_destination_only() {
    #[cfg(unix)]
    use std::os::unix::fs::symlink as link;
    #[cfg(windows)]
    fn link(target: &std::path::Path, path: std::path::PathBuf) -> std::io::Result<()> {
        let result = std::os::windows::fs::symlink_dir(target, &path);
        if result
            .as_ref()
            .is_err_and(|e| e.raw_os_error() == Some(1314))
        {
            // Junctions do not require the privilege to create symlinks.
            let out=Command::new("powershell.exe")
                .args(["-NoProfile","-NonInteractive","-Command",
                    "New-Item -ItemType Junction -Path $env:LINK_PATH -Target $env:LINK_TARGET -ErrorAction Stop"])
                .env("LINK_PATH",path).env("LINK_TARGET",target).output()?;
            assert!(
                out.status.success(),
                "{}",
                String::from_utf8_lossy(&out.stderr)
            );
            return Ok(());
        }
        result
    }
    let dir = TempDir::new().unwrap();
    let real = dir.path().join("real");
    fs::create_dir(&real).unwrap();
    link(&real, dir.path().join("alias")).unwrap();
    let get = || {
        vec![(
            "sites/news/archive",
            archive("folder", &gzip(&[("sub/x", b"ok")])),
        )]
    };
    run(&dir, &["fetch", "news", "alias/out"], get(), true);
    assert_eq!(fs::read(real.join("out/sub/x")).unwrap(), b"ok");
    run(
        &dir,
        &["fetch", "news/data/a", "alias/file"],
        vec![("sites/news/files/data/a", file(b"data"))],
        true,
    );
    assert_eq!(fs::read(real.join("file")).unwrap(), b"data");
    run(&dir, &["fetch", "news", "alias", "--force"], get(), false);
    assert!(!real.join("sub").exists());
    fs::create_dir(real.join("other")).unwrap();
    link(&real, real.join("other/sub")).unwrap();
    run(
        &dir,
        &["fetch", "news", "alias/other", "--force"],
        get(),
        false,
    );
    assert!(!real.join("x").exists());
}
