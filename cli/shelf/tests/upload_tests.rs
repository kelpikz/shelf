use std::collections::VecDeque;
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::process::{Command, Output, Stdio};
use std::sync::{
    Arc, Mutex,
    atomic::{AtomicBool, Ordering},
};
use std::thread::{self, JoinHandle};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::json;
use tempfile::TempDir;

#[derive(Debug)]
struct Request {
    line: String,
    headers: String,
    body: Vec<u8>,
}

// A local HTTP fixture for CLI tests. Each connection gets one reply and closes.
struct Server {
    url: String,
    requests: Arc<Mutex<Vec<Request>>>,
    stopped: Arc<AtomicBool>,
    worker: Option<JoinHandle<()>>,
}

impl Server {
    fn command(&self) -> Command {
        let mut command = Command::new(env!("CARGO_BIN_EXE_shelf"));
        command
            .env("SHELF_URL", &self.url)
            .env("SHELF_KEY", "shelf_test_key")
            .env("NO_COLOR", "1")
            .env("NO_PROXY", "*")
            .env("no_proxy", "*")
            .env_remove("HTTP_PROXY")
            .env_remove("HTTPS_PROXY")
            .env_remove("ALL_PROXY")
            .env_remove("http_proxy")
            .env_remove("https_proxy")
            .env_remove("all_proxy")
            .stdin(Stdio::null());
        command
    }
    fn new(replies: Vec<Option<String>>) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        listener.set_nonblocking(true).unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        let requests = Arc::new(Mutex::new(Vec::new()));
        let stopped = Arc::new(AtomicBool::new(false));
        let captured = requests.clone();
        let stop = stopped.clone();
        let worker = thread::spawn(move || {
            let mut replies = VecDeque::from(replies);
            while !stop.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((mut stream, _)) => {
                        // Windows can inherit the listener's nonblocking mode.
                        stream.set_nonblocking(false).unwrap();
                        captured.lock().unwrap().push(read_request(&mut stream));
                        if let Some(reply) = replies.pop_front().expect("unexpected extra request")
                        {
                            stream.write_all(reply.as_bytes()).unwrap();
                        }
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        thread::sleep(Duration::from_millis(5))
                    }
                    Err(e) => panic!("accept: {e}"),
                }
            }
        });
        Self {
            url,
            requests,
            stopped,
            worker: Some(worker),
        }
    }

    fn run(&self, source: &std::path::Path, args: &[&str]) -> Output {
        self.command()
            .arg("upload")
            .arg(source)
            .arg("demo")
            .args(args)
            .output()
            .unwrap()
    }
}

#[test]
fn list_aligns_columns_and_keeps_piped_output_plain() {
    let mut longer = site("public", false);
    longer["path"] = json!("longer");
    longer["url"] = json!("https://files.example.com/longer");
    let server = Server::new(vec![reply(
        200,
        &json!([site("private", false), longer]).to_string(),
    )]);
    let result = server
        .command()
        .arg("list")
        .env_remove("NO_COLOR")
        .env_remove("CLICOLOR_FORCE")
        .env_remove("FORCE_COLOR")
        .output()
        .unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(
        String::from_utf8_lossy(&result.stdout).replace("\r\n", "\n"),
        concat!(
            "SITE    VISIBILITY  URL\n",
            "demo    private     https://files.example.com/demo\n",
            "longer  public      https://files.example.com/longer\n",
        )
    );
}

#[test]
fn list_all_keeps_archived_labels_and_url_alignment() {
    let server = Server::new(vec![reply(
        200,
        &json!([site("private", true), site("public", false)]).to_string(),
    )]);
    let result = server.command().args(["list", "--all"]).output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(
        String::from_utf8_lossy(&result.stdout).replace("\r\n", "\n"),
        concat!(
            "SITE  VISIBILITY          URL\n",
            "demo  private / archived  https://files.example.com/demo\n",
            "demo  public              https://files.example.com/demo\n",
        )
    );
    assert!(
        server.requests.lock().unwrap()[0]
            .line
            .contains("/sites?all=true")
    );
}

#[test]
fn unlisted_command_sends_the_visibility() {
    let server = Server::new(vec![reply(200, &site("unlisted", false).to_string())]);
    let result = server
        .command()
        .args(["unlisted", "demo"])
        .output()
        .unwrap();
    assert!(result.status.success(), "{}", output(&result));
    let requests = server.requests.lock().unwrap();
    assert_eq!(requests[0].line, "PATCH /api/v1/sites/demo HTTP/1.1\r\n");
    assert_eq!(requests[0].body, br#"{"visibility":"unlisted"}"#);
    assert!(output(&result).contains("unlisted"));
}

#[test]
fn info_command_sends_name_and_description() {
    let mut named = site("private", false);
    named["name"] = json!("My notes");
    named["description"] = json!("");
    let server = Server::new(vec![reply(200, &named.to_string())]);
    let result = server
        .command()
        .args(["info", "demo", "--name", " My notes ", "--description", ""])
        .output()
        .unwrap();
    assert!(result.status.success(), "{}", output(&result));
    let requests = server.requests.lock().unwrap();
    assert_eq!(requests[0].line, "PATCH /api/v1/sites/demo HTTP/1.1\r\n");
    assert_eq!(requests[0].body, br#"{"name":"My notes","description":""}"#);
    assert!(output(&result).contains("My notes"));
}

#[test]
fn info_command_refuses_an_empty_name_without_a_request() {
    let server = Server::new(vec![]);
    let result = server
        .command()
        .args(["info", "demo", "--name", "  "])
        .output()
        .unwrap();
    assert!(!result.status.success());
    assert!(output(&result).contains("needs a name"));
    assert!(server.requests.lock().unwrap().is_empty());
}

#[test]
fn list_shows_names_only_when_a_site_has_one() {
    let mut named = site("public", false);
    named["name"] = json!("My notes");
    let server = Server::new(vec![reply(200, &json!([named]).to_string())]);
    let result = server.command().arg("list").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(
        String::from_utf8_lossy(&result.stdout).replace("\r\n", "\n"),
        concat!(
            "SITE  NAME      VISIBILITY  URL\n",
            "demo  My notes  public      https://files.example.com/demo\n",
        )
    );
}

#[test]
fn list_empty_has_no_table_header() {
    let server = Server::new(vec![reply(200, "[]")]);
    let result = server.command().arg("list").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(String::from_utf8_lossy(&result.stdout).trim(), "No Sites.");
}

#[test]
fn management_writes_report_unknown_results_without_replay() {
    for response in [
        reply(
            500,
            r#"{"error":{"code":"server_error","message":"Something went wrong."}}"#,
        ),
        reply(502, "proxy error"),
        reply(408, "timeout"),
        reply(200, "invalid JSON"),
        reply(200, &site("private", false).to_string()),
    ] {
        let server = Server::new(vec![response]);
        let result = server.command().args(["public", "demo"]).output().unwrap();
        assert!(!result.status.success());
        assert!(
            output(&result).contains("may already have changed"),
            "{}",
            output(&result)
        );
        assert_eq!(server.requests.lock().unwrap().len(), 1);
    }
    let server = Server::new(vec![
        reply(
            200,
            r#"{"taken":true,"site":{"path":"demo","kind":"file","file":"note.txt","visibility":"private","archived":false,"updated_at":1,"url":"https://files.example.com/demo"}}"#,
        ),
        reply(502, "proxy error"),
    ]);
    let mut child = server
        .command()
        .args(["delete", "demo"])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    child.stdin.take().unwrap().write_all(b"demo\n").unwrap();
    let result = child.wait_with_output().unwrap();
    assert!(!result.status.success());
    assert!(
        output(&result).contains("may already have changed"),
        "{}",
        output(&result)
    );
    assert_eq!(server.requests.lock().unwrap().len(), 2);
}

#[test]
fn management_refusals_keep_the_server_message() {
    let server = Server::new(vec![reply(
        401,
        r#"{"error":{"code":"unauthorized","message":"Log in with: shelf login"}}"#,
    )]);
    let result = server.command().args(["archive", "demo"]).output().unwrap();
    assert!(!result.status.success());
    assert!(output(&result).contains("shelf login"));
    assert!(!output(&result).contains("may already have changed"));
}

impl Drop for Server {
    fn drop(&mut self) {
        self.stopped.store(true, Ordering::Relaxed);
        if let Some(worker) = self.worker.take() {
            let result = worker.join();
            if !thread::panicking() {
                result.unwrap();
            }
        }
    }
}

fn read_request(stream: &mut TcpStream) -> Request {
    stream
        .set_read_timeout(Some(Duration::from_secs(5)))
        .unwrap();
    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    reader.read_line(&mut line).unwrap();
    let mut headers = String::new();
    let mut size = 0;
    loop {
        let mut header = String::new();
        assert!(
            reader.read_line(&mut header).unwrap() > 0,
            "request ended inside headers"
        );
        if header == "\r\n" {
            break;
        }
        if let Some(n) = header.to_ascii_lowercase().strip_prefix("content-length:") {
            size = n.trim().parse().unwrap();
        }
        headers.push_str(&header.to_ascii_lowercase());
    }
    let mut body = vec![0; size];
    reader.read_exact(&mut body).unwrap();
    Request {
        line,
        headers,
        body,
    }
}

fn reply(status: u16, body: &str) -> Option<String> {
    Some(format!(
        "HTTP/1.1 {status} Test\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    ))
}

fn site(visibility: &str, archived: bool) -> serde_json::Value {
    json!({"path":"demo", "kind":"file", "file":"notes.txt", "visibility":visibility,
        "archived":archived, "updated_at":1800000000, "url":"https://files.example.com/demo"})
}

/// The reply to GET /api/v1/limits, the first request of each upload.
fn limits_with(unpacked: u64) -> Option<String> {
    reply(
        200,
        &json!({"max_upload_bytes": 10 << 20, "max_unpacked_bytes": unpacked,
            "max_files": 10_000, "upload_timeout_seconds": 120})
        .to_string(),
    )
}

fn limits() -> Option<String> {
    limits_with(50 << 20)
}

fn file(contents: &str) -> (TempDir, std::path::PathBuf) {
    let dir = TempDir::new().unwrap();
    let source = dir.path().join("notes.txt");
    std::fs::write(&source, contents).unwrap();
    (dir, source)
}

fn output(result: &Output) -> String {
    format!(
        "{}{}",
        String::from_utf8_lossy(&result.stdout),
        String::from_utf8_lossy(&result.stderr)
    )
}

#[test]
fn creates_a_site_with_the_checked_archive() {
    let server = Server::new(vec![
        limits(),
        reply(200, r#"{"taken":false,"site":null}"#),
        reply(200, &site("private", false).to_string()),
    ]);
    let (_dir, source) = file("hello");
    let result = server.run(&source, &[]);
    assert!(result.status.success(), "{}", output(&result));
    let mut requests = server.requests.lock().unwrap();
    assert_eq!(requests.len(), 3);
    assert_eq!(requests[0].line, "GET /api/v1/limits HTTP/1.1\r\n");
    requests.remove(0);
    assert_eq!(requests[0].line, "GET /api/v1/sites/demo HTTP/1.1\r\n");
    assert_eq!(
        requests[1].line,
        "PUT /api/v1/sites/demo?kind=file HTTP/1.1\r\n"
    );
    assert!(
        requests[1]
            .headers
            .contains("authorization: bearer shelf_test_key\r\n")
    );
    assert!(
        requests[1]
            .headers
            .contains("content-type: application/gzip\r\n")
    );
    // The server must refuse this upload if a Site appeared after the check.
    assert!(requests[1].headers.contains("if-none-match: *\r\n"));
    assert!(
        requests[1]
            .headers
            .contains(&format!("content-length: {}\r\n", requests[1].body.len()))
    );
    let mut archive = tar::Archive::new(flate2::read::GzDecoder::new(&requests[1].body[..]));
    let mut entries = archive.entries().unwrap();
    let mut entry = entries.next().unwrap().unwrap();
    assert_eq!(entry.path().unwrap().to_str(), Some("notes.txt"));
    let mut data = String::new();
    entry.read_to_string(&mut data).unwrap();
    assert_eq!(data, "hello");
    assert!(entries.next().is_none());
    assert!(output(&result).contains("https://files.example.com/demo"));
    assert!(output(&result).contains("private"));
}

#[test]
fn replacement_needs_confirmation_and_yes_preserves_the_displayed_state() {
    let existing = json!({"taken":true,"site":site("public",true)}).to_string();
    let (_dir, source) = file("hello");
    let server = Server::new(vec![limits(), reply(200, &existing)]);
    let result = server.run(&source, &[]);
    assert!(!result.status.success());
    assert!(output(&result).contains("--yes"), "{}", output(&result));
    assert!(output(&result).contains("public"));
    assert!(output(&result).contains("Archived"));
    assert_eq!(server.requests.lock().unwrap().len(), 2);
    let server = Server::new(vec![
        limits(),
        reply(200, &existing),
        reply(200, &site("public", true).to_string()),
    ]);
    let result = server.run(&source, &["--yes"]);
    assert!(result.status.success(), "{}", output(&result));
    assert!(output(&result).contains("Archived"));
    assert!(output(&result).contains("cache"));
}

#[test]
fn warnings_and_hard_errors_stop_before_the_path_check() {
    let server = Server::new(vec![limits(), limits()]);
    let dir = TempDir::new().unwrap();
    let source = dir.path().join("page.html");
    std::fs::write(&source, "<a href='/other'>other</a>").unwrap();
    let result = server.run(&source, &[]);
    assert!(!result.status.success());
    assert!(output(&result).contains("--yes"), "{}", output(&result));
    std::fs::write(
        &source,
        "shelf_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    )
    .unwrap();
    let result = server.run(&source, &["--yes"]);
    assert!(!result.status.success());
    assert!(
        output(&result).contains("--allow-secrets"),
        "{}",
        output(&result)
    );
    let requests = server.requests.lock().unwrap();
    assert!(
        requests
            .iter()
            .all(|r| r.line.starts_with("GET /api/v1/limits "))
    );
}

#[test]
fn lost_or_invalid_success_reply_has_an_unknown_result_without_replay() {
    let (_dir, source) = file("hello");
    for last in [
        None,
        reply(200, "{}"),
        reply(
            200,
            &site("private", false).to_string().replace("demo", "other"),
        ),
    ] {
        let server = Server::new(vec![
            limits(),
            reply(200, r#"{"taken":false,"site":null}"#),
            last,
        ]);
        let result = server.run(&source, &["--yes"]);
        assert!(!result.status.success());
        assert!(
            output(&result).contains("may already have changed"),
            "{}",
            output(&result)
        );
        assert!(!output(&result).contains("Uploaded"));
        assert_eq!(server.requests.lock().unwrap().len(), 3);
    }
}

#[test]
fn server_refusal_is_reported_without_success_or_replay() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![
        limits(),
        reply(200, r#"{"taken":false,"site":null}"#),
        reply(
            503,
            r#"{"error":{"code":"upload_busy","message":"Another upload is in progress."}}"#,
        ),
    ]);
    let result = server.run(&source, &["--yes"]);
    assert!(!result.status.success());
    assert!(output(&result).contains("Another upload"));
    assert!(!output(&result).contains("Uploaded"));
    assert_eq!(server.requests.lock().unwrap().len(), 3);
}

#[test]
fn upload_redirect_is_not_followed() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![limits(), reply(200, r#"{"taken":false,"site":null}"#), Some("HTTP/1.1 307 Temporary Redirect\r\nLocation: /redirected\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".into())]);
    let result = server.run(&source, &["--yes"]);
    assert!(!result.status.success());
    assert_eq!(server.requests.lock().unwrap().len(), 3);
}

#[test]
fn yes_and_allow_secrets_upload_a_folder_with_warnings() {
    let dir = TempDir::new().unwrap();
    std::fs::write(dir.path().join("index.html"), "<a href='/other'>other</a>").unwrap();
    std::fs::write(
        dir.path().join("app.js"),
        "shelf_kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk",
    )
    .unwrap();
    let mut folder = site("private", false);
    folder["kind"] = json!("folder");
    folder["file"] = json!("");
    folder["url"] = json!("https://files.example.com/demo/");
    let server = Server::new(vec![
        limits(),
        reply(200, r#"{"taken":false,"site":null}"#),
        reply(200, &folder.to_string()),
    ]);
    let result = server.run(dir.path(), &["--yes", "--allow-secrets"]);
    assert!(result.status.success(), "{}", output(&result));
    let requests = server.requests.lock().unwrap();
    assert_eq!(
        requests[2].line,
        "PUT /api/v1/sites/demo?kind=folder HTTP/1.1\r\n"
    );
    assert!(!requests[2].headers.contains("if-none-match")); // --yes accepts a replacement
}

#[test]
fn invalid_path_check_or_unauthorized_key_never_uploads() {
    let (_dir, source) = file("hello");
    for response in [
        reply(
            401,
            r#"{"error":{"code":"unauthorized","message":"Log in with: shelf login"}}"#,
        ),
        reply(200, r#"{"taken":true,"site":null}"#),
        reply(200, "<html>proxy error</html>"),
    ] {
        let server = Server::new(vec![limits(), response]);
        let result = server.run(&source, &["--yes"]);
        assert!(!result.status.success());
        assert!(!output(&result).contains("Uploaded"));
        assert_eq!(server.requests.lock().unwrap().len(), 2);
    }
}

#[test]
fn proxy_error_and_server_failure_after_sending_are_unknown() {
    let (_dir, source) = file("hello");
    for response in [
        reply(502, "<html>Bad gateway</html>"),
        reply(
            500,
            r#"{"error":{"code":"server_error","message":"Something went wrong."}}"#,
        ),
    ] {
        let server = Server::new(vec![
            limits(),
            reply(200, r#"{"taken":false,"site":null}"#),
            response,
        ]);
        let result = server.run(&source, &["--yes"]);
        assert!(!result.status.success());
        assert!(
            output(&result).contains("may already have changed"),
            "{}",
            output(&result)
        );
        assert_eq!(server.requests.lock().unwrap().len(), 3);
    }
}

#[test]
fn server_limits_stop_an_upload_before_the_path_check() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![limits_with(3)]);
    let result = server.run(&source, &["--yes"]);
    assert!(!result.status.success());
    assert!(
        output(&result).contains("More than 3 bytes"),
        "{}",
        output(&result)
    );
    assert_eq!(server.requests.lock().unwrap().len(), 1);
}

#[test]
fn check_uses_the_server_limits_or_the_defaults() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![limits_with(3)]);
    let result = server.command().arg("check").arg(&source).output().unwrap();
    assert!(!result.status.success());
    assert!(
        output(&result).contains("More than 3 bytes"),
        "{}",
        output(&result)
    );
    let server = Server::new(vec![reply(500, "down")]);
    let result = server.command().arg("check").arg(&source).output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert!(
        output(&result).contains("default limits"),
        "{}",
        output(&result)
    );
}

fn put(server: &Server, source: &std::path::Path, args: &[&str]) -> Output {
    server
        .command()
        .arg("put")
        .arg(source)
        .args(args)
        .output()
        .unwrap()
}

fn put_reply(visibility: &str, replaced: bool) -> Option<String> {
    let site = json!({"path":"news", "kind":"folder", "file":"", "visibility":visibility,
        "archived":false, "updated_at":1800000000, "url":"https://files.example.com/news/"});
    reply(200, &json!({"site":site, "replaced":replaced}).to_string())
}

#[test]
fn put_adds_a_file_and_a_folder_destination_keeps_the_local_name() {
    let (_dir, source) = file("hello");
    for (dest, name) in [
        ("news/data/x.txt", "data/x.txt"),
        ("news/data/", "data/notes.txt"),
        ("news/", "notes.txt"),
    ] {
        let server = Server::new(vec![limits(), put_reply("public", false)]);
        let result = put(&server, &source, &[dest]);
        assert!(result.status.success(), "{}", output(&result));
        let text = output(&result);
        assert!(
            text.contains(&format!("Created https://files.example.com/news/{name}\n")),
            "{text}"
        );
        assert!(text.contains("Visibility: public"), "{text}");
        assert!(!text.contains("cache"), "{text}");
        let requests = server.requests.lock().unwrap();
        assert_eq!(requests.len(), 2);
        assert_eq!(
            requests[1].line,
            format!("PUT /api/v1/sites/news/files/{name} HTTP/1.1\r\n")
        );
        assert!(requests[1].headers.contains("if-none-match: *\r\n"));
        assert_eq!(requests[1].body, b"hello");
    }
}

#[test]
fn put_refuses_bad_arguments_without_a_request() {
    let (dir, source) = file("hello");
    let dotfile = dir.path().join(".env");
    std::fs::write(&dotfile, "x").unwrap();
    let server = Server::new(vec![]);
    for (source, dest, message) in [
        (source.as_path(), "news", "news/notes.txt"),
        (&source, "news\\x.txt", "Use / between"),
        (&dotfile, "news/data/x.txt", "dotfile"),
        (dir.path(), "news/data/", "shelf upload"),
        (&dir.path().join("missing"), "news/x", "Cannot open"),
    ] {
        let result = put(&server, source, &[dest, "--yes"]);
        assert!(!result.status.success());
        assert!(output(&result).contains(message), "{}", output(&result));
    }
    assert!(server.requests.lock().unwrap().is_empty());
}

#[test]
fn put_replaces_a_file_only_with_yes() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![
        limits(),
        reply(
            412,
            r#"{"error":{"code":"file_exists","message":"The file exists."}}"#,
        ),
    ]);
    let result = put(&server, &source, &["news/x.txt"]);
    assert!(!result.status.success());
    let text = output(&result);
    assert!(
        text.contains("news/x.txt already exists. Add --yes to replace it."),
        "{text}"
    );
    assert_eq!(server.requests.lock().unwrap().len(), 2);

    for (visibility, cache_note) in [("unlisted", true), ("private", false)] {
        let server = Server::new(vec![limits(), put_reply(visibility, true)]);
        let result = put(&server, &source, &["news/x.txt", "--yes"]);
        assert!(result.status.success(), "{}", output(&result));
        let text = output(&result);
        assert!(text.contains("Replaced https://"), "{text}");
        assert_eq!(text.contains("cache"), cache_note, "{text}");
        let requests = server.requests.lock().unwrap();
        assert_eq!(requests.len(), 2);
        assert!(!requests[1].headers.contains("if-none-match"));
    }
}

#[test]
fn put_reports_an_unknown_result_for_a_failure_with_the_code_file_exists() {
    let (_dir, source) = file("hello");
    let body = r#"{"error":{"code":"file_exists","message":"The file exists."}}"#;
    for status in [500, 408] {
        let server = Server::new(vec![limits(), reply(status, body)]);
        let result = put(&server, &source, &["news/x.txt"]);
        assert!(!result.status.success());
        let text = output(&result);
        assert!(text.contains("may already have changed"), "{text}");
        assert!(!text.contains("Add --yes to replace it"), "{text}");
        assert_eq!(server.requests.lock().unwrap().len(), 2);
    }
}

#[test]
fn put_refuses_a_link_to_a_dotfile() {
    let dir = TempDir::new().unwrap();
    let target = dir.path().join(".env");
    std::fs::write(&target, "x").unwrap();
    let link = dir.path().join("config.txt");
    #[cfg(unix)]
    let made = std::os::unix::fs::symlink(&target, &link);
    #[cfg(windows)]
    let made = std::os::windows::fs::symlink_file(&target, &link);
    if made.is_err() {
        // Windows needs Developer Mode or admin rights for a symlink.
        eprintln!("skipped: cannot make a symlink on this computer");
        return;
    }
    let server = Server::new(vec![]);
    let result = put(&server, &link, &["news/config.txt", "--yes"]);
    assert!(!result.status.success());
    assert!(output(&result).contains(".env"), "{}", output(&result));
    assert!(output(&result).contains("dotfile"), "{}", output(&result));
    assert!(server.requests.lock().unwrap().is_empty());
}

#[test]
fn put_checks_stop_the_upload() {
    let secret = format!("shelf_{}", "k".repeat(43));
    for (contents, max, args, message) in [
        (
            "hello",
            3,
            &["news/x.txt", "--yes"][..],
            "larger than 3 bytes",
        ),
        ("hello", 100, &["news/aux.txt", "--yes"], "not a valid file"),
        ("hello", 100, &["news/a#b.txt"], "--yes"),
        (&secret, 100, &["news/x.txt", "--yes"], "--allow-secrets"),
    ] {
        let (_dir, source) = file(contents);
        let server = Server::new(vec![limits_with(max)]);
        let result = put(&server, &source, args);
        assert!(!result.status.success());
        assert!(output(&result).contains(message), "{}", output(&result));
        assert_eq!(server.requests.lock().unwrap().len(), 1);
    }

    let (_dir, source) = file(&secret);
    let server = Server::new(vec![limits(), put_reply("private", false)]);
    let result = put(
        &server,
        &source,
        &["news/x.txt", "--yes", "--allow-secrets"],
    );
    assert!(result.status.success(), "{}", output(&result));
}

fn key_info() -> Option<String> {
    let in_30_days = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs()
        + 30 * 86_400;
    reply(
        200,
        &json!({"device_name": "Laptop", "expires_at": in_30_days}).to_string(),
    )
}

#[test]
fn status_shows_the_device_and_the_end_of_the_key() {
    let server = Server::new(vec![key_info()]);
    let result = server.command().arg("status").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(
        output(&result),
        format!(
            "✓ Logged in to {} as Laptop\n  The key ends in 30 days.\n  With SHELF_KEY.\n",
            server.url
        )
    );
    let requests = server.requests.lock().unwrap();
    assert_eq!(requests[0].line, "GET /api/v1/cli/key HTTP/1.1\r\n");
    assert!(
        requests[0]
            .headers
            .contains("authorization: bearer shelf_test_key\r\n")
    );
    assert!(requests[0].headers.contains(concat!(
        "user-agent: shelf-cli/",
        env!("CARGO_PKG_VERSION"),
        "\r\n"
    )));
}

#[test]
fn status_with_a_cancelled_key_says_not_logged_in() {
    let server = Server::new(vec![reply(
        401,
        r#"{"error":{"code":"unauthorized","message":"No."}}"#,
    )]);
    let result = server.command().arg("status").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(
        output(&result),
        format!(
            "✗ Not logged in to {}\n  The key was cancelled, or it ended.\n  Run: shelf login\n",
            server.url
        )
    );
}

#[test]
fn logout_cancels_the_key_on_the_server() {
    let server = Server::new(vec![reply(200, "{}")]);
    let result = server.command().arg("logout").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(
        output(&result),
        format!(
            "✓ Logged out of {}\n! Remove SHELF_KEY from your environment.\n",
            server.url
        )
    );
    let requests = server.requests.lock().unwrap();
    assert_eq!(requests[0].line, "POST /api/v1/cli/logout HTTP/1.1\r\n");
}

#[test]
fn set_name_sends_the_device_name() {
    let server = Server::new(vec![key_info()]);
    let result = server
        .command()
        .args(["set", "--name", "Laptop"])
        .output()
        .unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert_eq!(output(&result), "✓ The device name is now Laptop\n");
    let requests = server.requests.lock().unwrap();
    assert_eq!(requests[0].line, "PATCH /api/v1/cli/key HTTP/1.1\r\n");
    assert_eq!(requests[0].body, br#"{"device_name":"Laptop"}"#);
}
