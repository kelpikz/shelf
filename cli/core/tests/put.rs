use shelf_core::client::{Client, is_api_error};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::thread::{self, JoinHandle};

/// Records each request as (lower case headers, body). An empty reply closes
/// the connection.
struct Server {
    url: String,
    worker: JoinHandle<Vec<(String, Vec<u8>)>>,
}

impl Server {
    fn new(replies: Vec<String>) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = listener.local_addr().unwrap().to_string();
        let worker = thread::spawn(move || {
            let mut replies = replies.into_iter();
            let mut requests = vec![];
            loop {
                let (mut stream, _) = listener.accept().unwrap();
                let mut reader = BufReader::new(&stream);
                let mut head = String::new();
                while !head.ends_with("\r\n\r\n") {
                    assert!(reader.read_line(&mut head).unwrap() > 0);
                }
                if head.starts_with("STOP") {
                    return requests;
                }
                let (line, headers) = head.split_once("\r\n").unwrap();
                let headers = headers.to_ascii_lowercase();
                let size = headers
                    .lines()
                    .find_map(|l| l.strip_prefix("content-length: "))
                    .map_or(0, |n| n.parse().unwrap());
                let mut body = vec![0; size];
                reader.read_exact(&mut body).unwrap();
                requests.push((format!("{line}\r\n{headers}"), body));
                stream
                    .write_all(replies.next().unwrap_or_default().as_bytes())
                    .unwrap();
            }
        });
        Self { url, worker }
    }

    fn client(&self) -> Client {
        Client::new(&format!("http://{}", self.url)).unwrap()
    }

    /// All the requests, also an unexpected retry.
    fn requests(self) -> Vec<(String, Vec<u8>)> {
        let mut stream = TcpStream::connect(&self.url).unwrap();
        stream.write_all(b"STOP\r\n\r\n").unwrap();
        self.worker.join().unwrap()
    }
}

fn reply(status: u16, body: &str) -> String {
    format!(
        "HTTP/1.1 {status} Test\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    )
}

fn success(replaced: bool) -> String {
    format!(
        r#"{{"site":{{"path":"news","kind":"folder","file":"","visibility":"private","archived":false,"updated_at":1,"url":"https://files.example/news/"}},"replaced":{replaced}}}"#
    )
}

#[test]
fn put_file_sends_the_raw_bytes_and_encodes_each_segment() {
    let server = Server::new(vec![
        reply(200, &success(false)),
        reply(200, &success(true)),
    ]);
    let client = server.client();
    let name = "a/b #?%.bin";
    let put = |replace| client.put_file("test", "news", name, b"\x00\xffx".to_vec(), 5, replace);
    let created = put(false).unwrap();
    assert!(!created.replaced);
    assert_eq!(
        created.site.file_url(name).unwrap(),
        "https://files.example/news/a/b%20%23%3F%25.bin"
    );
    assert!(put(true).unwrap().replaced);
    assert!(
        client
            .put_file("test", "news", "../x", vec![], 5, true)
            .is_err()
    );

    let requests = server.requests();
    assert_eq!(requests.len(), 2);
    for (head, body) in &requests {
        assert!(
            head.starts_with("PUT /api/v1/sites/news/files/a/b%20%23%3F%25.bin HTTP/1.1\r\n"),
            "{head}"
        );
        assert!(head.contains("\r\nauthorization: bearer test\r\n"));
        assert!(head.contains("\r\ncontent-type: application/octet-stream\r\n"));
        assert!(!head.contains("content-encoding"));
        assert_eq!(body, b"\x00\xffx");
    }
    assert!(requests[0].0.contains("\r\nif-none-match: *\r\n"));
    assert!(!requests[1].0.contains("if-none-match"));
}

#[test]
fn put_file_keeps_a_refusal_and_reports_an_unknown_result_without_a_retry() {
    let error =
        |code: &str| format!(r#"{{"error":{{"code":"{code}","message":"server message"}}}}"#);
    for (response, known) in [
        (reply(412, &error("file_exists")), true),
        (reply(409, &error("not_a_folder")), true),
        (reply(503, &error("upload_busy")), true),
        (reply(507, &error("storage_full")), true),
        (reply(408, &error("upload_timeout")), false),
        (reply(500, &error("server_error")), false),
        (reply(500, &error("file_exists")), false),
        (reply(408, &error("file_exists")), false),
        (reply(200, "{}"), false),
        (reply(200, &success(false).replace("news", "other")), false),
        (String::new(), false),
    ] {
        let exists = known && response.contains("file_exists");
        let server = Server::new(vec![response.clone()]);
        let err = server
            .client()
            .put_file("test", "news", "x", b"x".to_vec(), 5, false)
            .unwrap_err();
        let expected = if known {
            "server message"
        } else {
            "result is unknown"
        };
        assert!(err.to_string().contains(expected), "{response}: {err}");
        assert_eq!(is_api_error(&err, 412, "file_exists"), exists, "{response}");
        assert_eq!(server.requests().len(), 1, "{response}");
    }
}
