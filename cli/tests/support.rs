use serde_json::{Value, json};
use std::io::{BufRead, BufReader, Write};
use std::net::TcpListener;
use std::thread;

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
    json_reply(
        json!({"site":{"path":"news","kind":"folder","file":"","visibility":"private",
        "archived":true,"updated_at":123,"url":"https://files.example/news/"},
        "files":[{"name":name,"size":3}],"total":2,"next_cursor":next}),
    )
}

pub fn reply(status: u16, mime: &str, data: &[u8], extra: &str) -> Vec<u8> {
    let mut bytes = format!("HTTP/1.1 {status} Test\r\nContent-Type: {mime}\r\nContent-Length: {}\r\nETag: \"v1\"\r\n{extra}Connection: close\r\n\r\n",data.len()).into_bytes();
    bytes.extend(data);
    bytes
}

pub fn file(data: &[u8]) -> Vec<u8> {
    reply(
        200,
        "application/octet-stream",
        data,
        "X-Shelf-Site-Kind: folder\r\nContent-Disposition: attachment\r\n",
    )
}

pub fn archive(kind: &str, data: &[u8]) -> Vec<u8> {
    reply(
        200,
        "application/gzip",
        data,
        &format!("X-Shelf-Site-Kind: {kind}\r\n"),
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

/// Check each authenticated request before sending the next response.
pub fn server(requests: Vec<(&'static str, Vec<u8>)>) -> String {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    thread::spawn(move || {
        for (path, response) in requests {
            let (mut stream, _) = listener.accept().unwrap();
            let mut lines = BufReader::new(&stream).lines();
            assert_eq!(
                lines.next().unwrap().unwrap(),
                format!("GET /api/v1/{path} HTTP/1.1")
            );
            assert!(
                lines
                    .map(Result::unwrap)
                    .take_while(|l| !l.is_empty())
                    .any(|l| l.eq_ignore_ascii_case("authorization: Bearer test"))
            );
            stream.write_all(&response).unwrap();
        }
    });
    base
}
