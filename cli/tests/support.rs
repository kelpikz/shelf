use serde_json::{Value, json};
use std::io::{BufRead, BufReader, Write};
use std::net::TcpListener;
use std::sync::mpsc;
use std::thread;
use std::time::Duration;

pub fn json_reply(value: Value) -> Vec<u8> {
    reply(
        200,
        "application/json",
        &serde_json::to_vec(&value).unwrap(),
        "",
    )
}

pub fn limits() -> Vec<u8> {
    json_reply(
        json!({"max_upload_bytes": 10 << 20,"max_unpacked_bytes":50 << 20,
        "max_files":10000,"upload_timeout_seconds":120}),
    )
}

pub fn page(name: &str, next: &str) -> Vec<u8> {
    page_with_etag(name, next, "\"v1\"")
}

pub fn page_with_etag(name: &str, next: &str, etag: &str) -> Vec<u8> {
    let page = json!({"site":{"path":"news","kind":"folder","file":"","visibility":"private",
        "archived":true,"updated_at":123,"url":"https://files.example/news/"},
        "files":[{"name":name,"size":3}],"total":2,"next_cursor":next});
    reply(
        200,
        "application/json",
        &serde_json::to_vec(&page).unwrap(),
        &format!("ETag: {etag}\r\n"),
    )
}

pub fn reply(status: u16, mime: &str, data: &[u8], extra: &str) -> Vec<u8> {
    let mut bytes = format!("HTTP/1.1 {status} Test\r\nContent-Type: {mime}\r\nContent-Length: {}\r\n{extra}Connection: close\r\n\r\n",data.len()).into_bytes();
    bytes.extend(data);
    bytes
}

pub fn file(data: &[u8]) -> Vec<u8> {
    reply(
        200,
        "application/octet-stream",
        data,
        "ETag: \"v1\"\r\nX-Shelf-Site-Kind: folder\r\nContent-Disposition: attachment\r\n",
    )
}

pub fn archive(kind: &str, data: &[u8]) -> Vec<u8> {
    reply(
        200,
        "application/gzip",
        data,
        &format!("ETag: \"v1\"\r\nX-Shelf-Site-Kind: {kind}\r\n"),
    )
}

pub fn gzip(files: &[(&str, &[u8])]) -> Vec<u8> {
    let mut tar = tar::Builder::new(flate2::write::GzEncoder::new(
        vec![],
        flate2::Compression::fast(),
    ));
    for &(name, data) in files {
        let mut header = tar::Header::new_gnu();
        header.set_size(data.len() as u64);
        tar.append_data(&mut header, name, data).unwrap();
    }
    tar.into_inner().unwrap().finish().unwrap()
}

/// Keep accepting requests after the last reply to catch unexpected retries.
pub struct Server {
    pub url: String,
    stop: mpsc::Sender<()>,
    worker: Option<thread::JoinHandle<()>>,
}

impl Drop for Server {
    fn drop(&mut self) {
        let _ = self.stop.send(());
        let result = self.worker.take().unwrap().join();
        if !thread::panicking()
            && let Err(panic) = result
        {
            std::panic::resume_unwind(panic);
        }
    }
}

pub fn server(requests: Vec<(&'static str, Vec<u8>)>) -> Server {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    listener.set_nonblocking(true).unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    let (stop, done) = mpsc::channel();
    let worker = thread::spawn(move || {
        let expected: Vec<_> = requests
            .iter()
            .map(|(path, _)| format!("GET /api/v1/{path} HTTP/1.1"))
            .collect();
        let mut received = Vec::new();
        let mut replies = requests.into_iter();
        loop {
            let (mut stream, _) = match listener.accept() {
                Ok(pair) => pair,
                Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                    if done.recv_timeout(Duration::from_millis(2)).is_ok() {
                        break;
                    }
                    continue;
                }
                Err(e) => panic!("accept: {e}"),
            };
            stream.set_nonblocking(false).unwrap();
            stream
                .set_read_timeout(Some(Duration::from_secs(5)))
                .unwrap();
            let mut lines = BufReader::new(&stream).lines();
            received.push(lines.next().unwrap().unwrap());
            assert!(
                lines
                    .map(Result::unwrap)
                    .take_while(|l| !l.is_empty())
                    .filter(|l| l.eq_ignore_ascii_case("authorization: Bearer test"))
                    .count()
                    == 1
            );
            if let Some((_, response)) = replies.next() {
                stream.write_all(&response).unwrap();
            } else {
                stream
                    .write_all(b"HTTP/1.1 500 Unexpected\r\nContent-Length: 0\r\n\r\n")
                    .unwrap();
            }
        }
        assert_eq!(received, expected, "unexpected HTTP request sequence");
    });
    Server {
        url,
        stop,
        worker: Some(worker),
    }
}
