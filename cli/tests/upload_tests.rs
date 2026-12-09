use std::collections::VecDeque;
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::process::{Command, Output, Stdio};
use std::sync::{
    Arc, Mutex,
    atomic::{AtomicBool, Ordering},
};
use std::thread::{self, JoinHandle};
use std::time::Duration;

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
        Self::new_bytes(
            replies
                .into_iter()
                .map(|r| r.map(String::into_bytes))
                .collect(),
        )
    }

    fn new_bytes(replies: Vec<Option<Vec<u8>>>) -> Self {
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
                            stream.write_all(&reply).unwrap();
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
        reply(200, r#"{"taken":false,"site":null}"#),
        reply(200, &site("private", false).to_string()),
    ]);
    let (_dir, source) = file("hello");
    let result = server.run(&source, &[]);
    assert!(result.status.success(), "{}", output(&result));
    let requests = server.requests.lock().unwrap();
    assert_eq!(requests.len(), 2);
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
    let server = Server::new(vec![reply(200, &existing)]);
    let result = server.run(&source, &[]);
    assert!(!result.status.success());
    assert!(output(&result).contains("--yes"), "{}", output(&result));
    assert!(output(&result).contains("public"));
    assert!(output(&result).contains("Archived"));
    assert_eq!(server.requests.lock().unwrap().len(), 1);
    let server = Server::new(vec![
        reply(200, &existing),
        reply(200, &site("public", true).to_string()),
    ]);
    let result = server.run(&source, &["--yes"]);
    assert!(result.status.success(), "{}", output(&result));
    assert!(output(&result).contains("Archived"));
    assert!(output(&result).contains("cache"));
}

#[test]
fn warnings_and_hard_errors_stop_before_any_request() {
    let server = Server::new(vec![]);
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
    assert!(server.requests.lock().unwrap().is_empty());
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
        let server = Server::new(vec![reply(200, r#"{"taken":false,"site":null}"#), last]);
        let result = server.run(&source, &["--yes"]);
        assert!(!result.status.success());
        assert!(
            output(&result).contains("may already have changed"),
            "{}",
            output(&result)
        );
        assert!(!output(&result).contains("Uploaded"));
        assert_eq!(server.requests.lock().unwrap().len(), 2);
    }
}

#[test]
fn server_refusal_is_reported_without_success_or_replay() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![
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
    assert_eq!(server.requests.lock().unwrap().len(), 2);
}

#[test]
fn upload_redirect_is_not_followed() {
    let (_dir, source) = file("hello");
    let server = Server::new(vec![reply(200, r#"{"taken":false,"site":null}"#), Some("HTTP/1.1 307 Temporary Redirect\r\nLocation: /redirected\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".into())]);
    let result = server.run(&source, &["--yes"]);
    assert!(!result.status.success());
    assert_eq!(server.requests.lock().unwrap().len(), 2);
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
        reply(200, r#"{"taken":false,"site":null}"#),
        reply(200, &folder.to_string()),
    ]);
    let result = server.run(dir.path(), &["--yes", "--allow-secrets"]);
    assert!(result.status.success(), "{}", output(&result));
    let requests = server.requests.lock().unwrap();
    assert_eq!(
        requests[1].line,
        "PUT /api/v1/sites/demo?kind=folder HTTP/1.1\r\n"
    );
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
        let server = Server::new(vec![response]);
        let result = server.run(&source, &["--yes"]);
        assert!(!result.status.success());
        assert!(!output(&result).contains("Uploaded"));
        assert_eq!(server.requests.lock().unwrap().len(), 1);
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
        let server = Server::new(vec![reply(200, r#"{"taken":false,"site":null}"#), response]);
        let result = server.run(&source, &["--yes"]);
        assert!(!result.status.success());
        assert!(
            output(&result).contains("may already have changed"),
            "{}",
            output(&result)
        );
        assert_eq!(server.requests.lock().unwrap().len(), 2);
    }
}

#[test]
fn zstd_capable_server_receives_application_zstd_archive() {
    let dir = TempDir::new().unwrap();
    std::fs::create_dir(dir.path().join("css")).unwrap();
    std::fs::create_dir(dir.path().join("img")).unwrap();
    std::fs::write(dir.path().join("index.html"), "<h1>zstd</h1>").unwrap();
    std::fs::write(dir.path().join("css").join("site.css"), "h1{color:green}").unwrap();
    std::fs::write(dir.path().join("img").join("photo.png"), "png-bytes").unwrap();

    let mut folder = site("private", false);
    folder["kind"] = json!("folder");
    folder["file"] = json!("");
    folder["url"] = json!("https://files.example.com/demo/");

    let check_body = r#"{"taken":false,"site":null}"#;
    let check_reply = Some(format!(
        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nX-Shelf-Upload-Encodings: zstd,gzip\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{check_body}",
        check_body.len()
    ));
    let server = Server::new(vec![check_reply, reply(200, &folder.to_string())]);
    let result = server.run(dir.path(), &[]);
    assert!(result.status.success(), "{}", output(&result));

    let requests = server.requests.lock().unwrap();
    assert_eq!(requests.len(), 2);
    assert_eq!(
        requests[1].line,
        "PUT /api/v1/sites/demo?kind=folder HTTP/1.1\r\n"
    );
    assert!(
        requests[1]
            .headers
            .contains("content-type: application/zstd\r\n"),
        "headers: {}",
        requests[1].headers
    );
    let mut archive =
        tar::Archive::new(zstd::stream::read::Decoder::new(&requests[1].body[..]).unwrap());
    let mut got = Vec::new();
    for entry in archive.entries().unwrap() {
        let mut entry = entry.unwrap();
        let name = String::from_utf8(entry.path_bytes().into_owned()).unwrap();
        let mut data = String::new();
        entry.read_to_string(&mut data).unwrap();
        got.push((name, data));
    }
    assert_eq!(
        got,
        [
            ("css/site.css".to_string(), "h1{color:green}".to_string()),
            ("index.html".to_string(), "<h1>zstd</h1>".to_string()),
            ("img/photo.png".to_string(), "png-bytes".to_string()),
        ]
    );
}

#[test]
fn client_advertises_accept_encoding_and_decompresses_responses() {
    let payload = json!([site("public", false)]).to_string();

    let zstd_body = zstd::stream::encode_all(payload.as_bytes(), 3).unwrap();
    let mut zstd_resp = format!(
        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Encoding: zstd\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
        zstd_body.len()
    )
    .into_bytes();
    zstd_resp.extend_from_slice(&zstd_body);

    let server = Server::new_bytes(vec![Some(zstd_resp)]);
    let result = server.command().arg("list").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert!(String::from_utf8_lossy(&result.stdout).contains("demo"));

    let requests = server.requests.lock().unwrap();
    let accept_encoding = requests[0]
        .headers
        .lines()
        .find(|line| line.starts_with("accept-encoding:"))
        .expect("missing Accept-Encoding header");
    assert!(
        accept_encoding.contains("gzip")
            && accept_encoding.contains("br")
            && accept_encoding.contains("zstd"),
        "unexpected Accept-Encoding: {accept_encoding}"
    );

    let mut gz_enc = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::default());
    gz_enc.write_all(payload.as_bytes()).unwrap();
    let gz_body = gz_enc.finish().unwrap();
    let mut gz_resp = format!(
        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Encoding: gzip\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
        gz_body.len()
    )
    .into_bytes();
    gz_resp.extend_from_slice(&gz_body);

    let server = Server::new_bytes(vec![Some(gz_resp)]);
    let result = server.command().arg("list").output().unwrap();
    assert!(result.status.success(), "{}", output(&result));
    assert!(String::from_utf8_lossy(&result.stdout).contains("demo"));
}

fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::{Digest, Sha256};
    let digest = Sha256::digest(bytes);
    let mut out = String::with_capacity(64);
    for b in digest {
        use std::fmt::Write;
        let _ = write!(out, "{b:02x}");
    }
    out
}

fn reply_with_headers(status: u16, extra_headers: &str, body: &str) -> Option<String> {
    Some(format!(
        "HTTP/1.1 {status} Test\r\nContent-Type: application/json\r\n{extra_headers}Content-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    ))
}

#[test]
fn delta_capable_server_receives_delta_upload_and_opt_in_header() {
    let dir = TempDir::new().unwrap();
    std::fs::create_dir(dir.path().join("css")).unwrap();
    std::fs::create_dir(dir.path().join("img")).unwrap();
    std::fs::write(dir.path().join("index.html"), "<h1>v2</h1>").unwrap();
    std::fs::write(dir.path().join("css").join("site.css"), "h1{color:green}").unwrap();
    std::fs::write(dir.path().join("img").join("photo.png"), "png-bytes").unwrap();

    let mut folder = site("public", false);
    folder["kind"] = json!("folder");
    folder["file"] = json!("");
    folder["url"] = json!("https://files.example.com/demo/");

    let check_body = json!({
        "taken": true,
        "site": folder,
        "version": "demo-v1",
        "files": {
            "index.html": sha256_hex(b"<h1>v1</h1>"),
            "css/site.css": sha256_hex(b"h1{color:green}"),
            "img/photo.png": sha256_hex(b"png-bytes"),
        }
    })
    .to_string();

    let server = Server::new(vec![
        reply_with_headers(
            200,
            "X-Shelf-Upload-Encodings: delta+zstd,zstd,gzip\r\n",
            &check_body,
        ),
        reply(200, &folder.to_string()),
    ]);
    let result = server.run(dir.path(), &["--yes"]);
    assert!(result.status.success(), "{}", output(&result));

    let requests = server.requests.lock().unwrap();
    assert_eq!(requests.len(), 2);
    assert_eq!(requests[0].line, "GET /api/v1/sites/demo HTTP/1.1\r\n");
    assert!(
        requests[0]
            .headers
            .contains("x-shelf-include-manifest: 1\r\n"),
        "missing opt-in manifest header: {}",
        requests[0].headers
    );
    assert_eq!(
        requests[1].line,
        "PUT /api/v1/sites/demo?kind=folder HTTP/1.1\r\n"
    );
    assert!(
        requests[1]
            .headers
            .contains("content-type: application/vnd.shelf.delta+zstd\r\n"),
        "headers: {}",
        requests[1].headers
    );

    let mut archive =
        tar::Archive::new(zstd::stream::read::Decoder::new(&requests[1].body[..]).unwrap());
    let mut got = Vec::new();
    for entry in archive.entries().unwrap() {
        let mut entry = entry.unwrap();
        let name = String::from_utf8(entry.path_bytes().into_owned()).unwrap();
        let mut data = String::new();
        entry.read_to_string(&mut data).unwrap();
        got.push((name, data));
    }
    assert_eq!(got.len(), 2);
    assert_eq!(got[0].0, ".shelf-delta.json");
    let manifest: serde_json::Value = serde_json::from_str(&got[0].1).unwrap();
    assert_eq!(manifest["base_version"], "demo-v1");
    assert_eq!(
        manifest["reuse"]["css/site.css"],
        sha256_hex(b"h1{color:green}")
    );
    assert_eq!(manifest["reuse"]["img/photo.png"], sha256_hex(b"png-bytes"));
    assert_eq!(
        got[1],
        ("index.html".to_string(), "<h1>v2</h1>".to_string())
    );
}

#[test]
fn delta_base_mismatch_falls_back_once_to_full_zstd_upload() {
    let dir = TempDir::new().unwrap();
    std::fs::write(dir.path().join("index.html"), "<h1>v2</h1>").unwrap();
    std::fs::write(dir.path().join("style.css"), "body{margin:0}").unwrap();

    let mut folder = site("private", false);
    folder["kind"] = json!("folder");
    folder["file"] = json!("");
    folder["url"] = json!("https://files.example.com/demo/");

    let check_body = json!({
        "taken": true,
        "site": folder,
        "version": "demo-v1",
        "files": {
            "index.html": sha256_hex(b"<h1>v1</h1>"),
            "style.css": sha256_hex(b"body{margin:0}"),
        }
    })
    .to_string();

    let server = Server::new(vec![
        reply_with_headers(
            200,
            "X-Shelf-Upload-Encodings: delta+zstd,zstd,gzip\r\n",
            &check_body,
        ),
        reply(
            409,
            r#"{"error":{"code":"base_mismatch","message":"The Site changed before this delta upload."}}"#,
        ),
        reply(200, &folder.to_string()),
    ]);
    let result = server.run(dir.path(), &["--yes"]);
    assert!(result.status.success(), "{}", output(&result));

    let requests = server.requests.lock().unwrap();
    assert_eq!(requests.len(), 3);
    assert!(
        requests[1]
            .headers
            .contains("content-type: application/vnd.shelf.delta+zstd\r\n")
    );
    assert!(
        requests[2]
            .headers
            .contains("content-type: application/zstd\r\n")
    );

    let mut archive =
        tar::Archive::new(zstd::stream::read::Decoder::new(&requests[2].body[..]).unwrap());
    let mut names = Vec::new();
    for entry in archive.entries().unwrap() {
        let entry = entry.unwrap();
        names.push(String::from_utf8(entry.path_bytes().into_owned()).unwrap());
    }
    assert_eq!(names, ["style.css", "index.html"]);
}

#[test]
fn delta_upload_never_retries_on_unknown_errors_and_delete_omits_manifest_header() {
    let dir = TempDir::new().unwrap();
    std::fs::write(dir.path().join("index.html"), "<h1>v2</h1>").unwrap();
    std::fs::write(dir.path().join("style.css"), "body{margin:0}").unwrap();

    let mut folder = site("private", false);
    folder["kind"] = json!("folder");
    folder["file"] = json!("");
    folder["url"] = json!("https://files.example.com/demo/");

    let check_body = json!({
        "taken": true,
        "site": folder,
        "version": "demo-v1",
        "files": {
            "index.html": sha256_hex(b"<h1>v1</h1>"),
            "style.css": sha256_hex(b"body{margin:0}"),
        }
    })
    .to_string();

    for failure in [
        reply(
            500,
            r#"{"error":{"code":"server_error","message":"Something went wrong."}}"#,
        ),
        reply(
            408,
            r#"{"error":{"code":"upload_timeout","message":"Timed out."}}"#,
        ),
        None,
    ] {
        let server = Server::new(vec![
            reply_with_headers(
                200,
                "X-Shelf-Upload-Encodings: delta+zstd,zstd,gzip\r\n",
                &check_body,
            ),
            failure,
        ]);
        let result = server.run(dir.path(), &["--yes"]);
        assert!(!result.status.success());
        assert!(
            output(&result).contains("may already have changed"),
            "{}",
            output(&result)
        );
        assert_eq!(server.requests.lock().unwrap().len(), 2);
    }

    // shelf delete must NOT send X-Shelf-Include-Manifest.
    let server = Server::new(vec![
        reply(
            200,
            &json!({"taken": true, "site": site("private", false)}).to_string(),
        ),
        reply(204, ""),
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
    assert!(result.status.success(), "{}", output(&result));
    let requests = server.requests.lock().unwrap();
    assert!(!requests[0].headers.contains("x-shelf-include-manifest"));
}
