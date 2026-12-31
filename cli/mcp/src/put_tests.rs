use super::*;
use axum::Json;
use axum::body::Bytes;
use axum::extract::Path;
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::get;
use std::sync::Mutex;

/// (file name, body, If-None-Match is set) of each PUT.
type Puts = Arc<Mutex<Vec<(String, Vec<u8>, bool)>>>;

fn site() -> Value {
    json!({"path":"news","kind":"folder","file":"","visibility":"public","archived":false,
        "updated_at":1,"url":"https://files.example/news/","name":"news","description":""})
}

/// A fake Shelf server with one Public folder Site. Only "old.txt" is in it.
/// A PUT of "status-500" gets HTTP 500 with the code file_exists.
async fn tools() -> (Tools, Puts) {
    let puts = Puts::default();
    let seen = puts.clone();
    let app = axum::Router::new()
        .route(
            "/api/v1/limits",
            get(|| async {
                Json(
                    json!({"max_upload_bytes":100,"max_unpacked_bytes":1000,"max_files":10,"upload_timeout_seconds":5}),
                )
            }),
        )
        .route(
            "/api/v1/sites/news",
            get(|| async { Json(json!({"taken":true,"site":site()})) }),
        )
        .route(
            "/api/v1/sites/news/files/{*name}",
            axum::routing::put(
                |Path(name): Path<String>, headers: HeaderMap, body: Bytes| async move {
                    let exists = name == "old.txt";
                    let guarded = headers.contains_key("if-none-match");
                    let broken = name
                        .strip_prefix("status-")
                        .map(|status| status.parse::<StatusCode>().unwrap());
                    seen.lock().unwrap().push((name, body.to_vec(), guarded));
                    if let Some(status) = broken {
                        return (
                            status,
                            Json(json!({"error":{"code":"file_exists","message":"exists"}})),
                        )
                            .into_response();
                    }
                    if exists && guarded {
                        return (
                            StatusCode::PRECONDITION_FAILED,
                            Json(json!({"error":{"code":"file_exists","message":"exists"}})),
                        )
                            .into_response();
                    }
                    Json(json!({"site":site(),"replaced":exists})).into_response()
                },
            ),
        );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
    (Tools::new(Arc::new(Shelf::new(url))), puts)
}

fn parts(open: &Arc<()>, scope: &str) -> Extension<Parts> {
    let (mut parts, _) = axum::http::Request::new(()).into_parts();
    parts.extensions.insert(Arc::downgrade(open));
    parts.extensions.insert(ApiToken::new("test".into()));
    parts.extensions.insert(Identity {
        iss: "test".into(),
        sub: "1".into(),
        aud: "test".into(),
        scope: scope.into(),
        expires_at: i64::MAX,
    });
    Extension(parts)
}

const WRITE: &str = "shelf:read shelf:write";

fn args(value: Value) -> Parameters<PutFileArgs> {
    Parameters(serde_json::from_value(value).unwrap())
}

/// The structured result, or the text of the refusal.
async fn put(tools: &Tools, input: Value) -> std::result::Result<Value, String> {
    let open = Arc::new(());
    let result = tools
        .shelf_put_file(parts(&open, WRITE), args(input))
        .await
        .unwrap();
    if result.is_error == Some(true) {
        return Err(serde_json::to_string(&result).unwrap());
    }
    Ok(result.structured_content.unwrap())
}

#[tokio::test]
async fn put_file_sends_text_or_base64_and_returns_name_warnings() {
    let (tools, puts) = tools().await;
    let result = put(
        &tools,
        json!({"path":"news","file":"data/a.json","content":"{}é"}),
    )
    .await
    .unwrap();
    assert_eq!(
        result,
        json!({"site":site(),"file":"data/a.json","url":"https://files.example/news/data/a.json",
            "bytes":4,"replaced":false,"warnings":[]})
    );
    let result = put(
        &tools,
        json!({"path":"news","file":"a#1.bin","content":"AP8=","encoding":"base64"}),
    )
    .await
    .unwrap();
    assert_eq!(result["url"], "https://files.example/news/a%231.bin");
    assert_eq!(result["bytes"], 2);
    assert_eq!(result["warnings"].as_array().unwrap().len(), 1);
    assert_eq!(
        *puts.lock().unwrap(),
        [
            ("data/a.json".into(), "{}é".into(), true),
            ("a#1.bin".into(), vec![0, 0xff], true),
        ]
    );
}

#[tokio::test]
async fn put_file_replaces_only_with_replace() {
    let (tools, puts) = tools().await;
    let mut input = json!({"path":"news","file":"old.txt","content":"x"});
    let refusal = put(&tools, input.clone()).await.unwrap_err();
    assert!(refusal.contains("set replace to true"), "{refusal}");
    input["replace"] = json!(true);
    let result = put(&tools, input).await.unwrap();
    assert_eq!(result["replaced"], true);
    assert!(result["note"].as_str().unwrap().contains("cache"));
    let guards: Vec<_> = puts.lock().unwrap().iter().map(|p| p.2).collect();
    assert_eq!(guards, [true, false]);
}

#[tokio::test]
async fn put_file_reports_an_unknown_result_for_a_failure_with_the_code_file_exists() {
    let (tools, puts) = tools().await;
    for file in ["status-500", "status-408"] {
        let input = json!({"path":"news","file":file,"content":"x"});
        let refusal = put(&tools, input).await.unwrap_err();
        assert!(refusal.contains("result is unknown"), "{refusal}");
        assert!(!refusal.contains("Nothing was uploaded"), "{refusal}");
        assert!(!refusal.contains("set replace to true"), "{refusal}");
    }
    assert_eq!(puts.lock().unwrap().len(), 2);
}

#[tokio::test]
async fn put_file_refuses_bad_files_before_the_upload() {
    let (tools, puts) = tools().await;
    let secret = format!("ghp_{}", "a".repeat(36));
    for (name, content, encoding, message) in [
        ("a.bin", "not base64!", "base64", "not valid base64"),
        ("aux.json", "x", "text", "not a valid file name"),
        (".env", "x", "text", "not a valid file name"),
        ("a?.json", "x", "text", "not a valid file name"),
        ("__MACOSX/a.json", "x", "text", "__MACOSX"),
        ("a.txt", &"x".repeat(101), "text", "larger than 100 bytes"),
        ("a.txt", &secret, "text", "set allow_secrets to true"),
    ] {
        let input = json!({"path":"news","file":name,"content":content,"encoding":encoding});
        let refusal = put(&tools, input).await.unwrap_err();
        assert!(refusal.contains(message), "{refusal}");
        assert!(!refusal.contains(&secret));
    }
    assert!(puts.lock().unwrap().is_empty());

    let allowed = json!({"path":"news","file":"a.txt","content":secret,"encoding":"text","allow_secrets":true});
    let result = put(&tools, allowed).await.unwrap();
    assert_eq!(result["warnings"].as_array().unwrap().len(), 1);

    let unknown = json!({"path":"news","file":"a","content":"x","accept_warnings":true});
    assert!(serde_json::from_value::<PutFileArgs>(unknown).is_err());
}

#[tokio::test]
async fn put_file_needs_the_write_scope_and_an_open_request() {
    let (tools, puts) = tools().await;
    let open = Arc::new(());
    let input = json!({"path":"news","file":"a.txt","content":"x"});
    let reply = tools
        .shelf_put_file(parts(&open, "shelf:read"), args(input.clone()))
        .await
        .unwrap();
    assert!(
        serde_json::to_string(&reply)
            .unwrap()
            .contains("shelf:write")
    );

    let lock = upload::ONE.lock().await;
    let task = tools.shelf_put_file(parts(&open, WRITE), args(input));
    tokio::pin!(task);
    tokio::select! {
        biased;
        _ = &mut task => panic!("put did not wait"),
        _ = tokio::task::yield_now() => (),
    }
    drop(open);
    drop(lock);
    let reply = task.await.unwrap();
    assert!(serde_json::to_string(&reply).unwrap().contains("cancelled"));
    assert!(puts.lock().unwrap().is_empty());
}

#[tokio::test]
async fn upload_to_an_existing_folder_site_points_to_put_file() {
    let (tools, _) = tools().await;
    let open = Arc::new(());
    let input =
        json!({"path":"news","kind":"folder","files":[{"name":"index.html","content":"x"}]});
    let reply = tools
        .shelf_upload(
            parts(&open, WRITE),
            Parameters(serde_json::from_value(input).unwrap()),
        )
        .await
        .unwrap();
    let text = serde_json::to_string(&reply).unwrap();
    let put_file = text.find("use shelf_put_file instead").unwrap();
    assert!(put_file < text.find("set replace to true").unwrap());
}
