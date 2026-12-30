#[path = "../../tests/support.rs"]
mod support;

use super::*;
use crate::fetch::{self, Budget, FetchArgs, FilesArgs};
use support::*;

fn tools(requests: Vec<(&'static str, Vec<u8>)>) -> (Tools, (tempfile::TempDir, Server)) {
    let server = server(requests);
    let dir = tempfile::tempdir().unwrap();
    let key_file = dir.path().join("key.json");
    std::fs::write(
        &key_file,
        json!({
            "server": server.url,
            "key": "test",
            "device_name": "Shelf MCP",
            "expires_at": 0,
        })
        .to_string(),
    )
    .unwrap();
    let shelf = Shelf::new(server.url.clone(), key_file);
    (Tools::new(Arc::new(shelf)), (dir, server))
}

fn read_only(open: &Arc<()>) -> Extension<Parts> {
    let (mut parts, _) = axum::http::Request::new(()).into_parts();
    parts.extensions.insert(Arc::downgrade(open));
    parts.extensions.insert(Identity {
        iss: "test".into(),
        sub: "1".into(),
        aud: "test".into(),
        scope: "shelf:read".into(),
        expires_at: i64::MAX,
    });
    Extension(parts)
}

fn args(value: Value) -> Parameters<FetchArgs> {
    Parameters(serde_json::from_value(value).unwrap())
}

#[tokio::test]
async fn read_scope_lists_pages_and_fetches_a_whole_site_with_more_than_32_files() {
    let open = Arc::new(());
    let names: Vec<_> = (0..40).map(|n| format!("data/{n:02}")).collect();
    let files: Vec<_> = names.iter().map(|n| (n.as_str(), &b"abc"[..])).collect();
    let (tools, _server) = tools(vec![
        (
            "sites/news/files?folder=data&limit=50",
            page("data/00", "data/00"),
        ),
        (
            "sites/news/files?folder=data&cursor=data%2F00&limit=1",
            page("data/01", ""),
        ),
        ("limits", limits()),
        ("sites/news/archive", archive("folder", &gzip(&files))),
    ]);
    for (input, next) in [
        (json!({"path":"news","folder":"data"}), json!("data/00")),
        (
            json!({"path":"news","folder":"data","cursor":"data/00","limit":1}),
            Value::Null,
        ),
    ] {
        let page = tools
            .shelf_list_files(
                read_only(&open),
                Parameters(serde_json::from_value(input).unwrap()),
            )
            .await
            .unwrap()
            .structured_content
            .unwrap();
        assert_eq!(page["next_cursor"], next);
        assert!(page.get("etag").is_none());
        assert_eq!(page["total"], 2);
    }
    let result = tools
        .shelf_fetch(read_only(&open), args(json!({"path":"news"})))
        .await
        .unwrap()
        .structured_content
        .unwrap();
    assert_eq!(result["files"].as_array().unwrap().len(), 40);
    assert_eq!(result["complete"], true);
}

#[tokio::test]
async fn an_empty_subfolder_is_complete() {
    let open = Arc::new(());
    let (tools, _server) = tools(vec![
        ("limits", limits()),
        (
            "sites/news/archive?folder=empty",
            archive("folder", &gzip(&[])),
        ),
    ]);
    let response = tools
        .shelf_fetch(
            read_only(&open),
            args(json!({"path":"news","folder":"empty"})),
        )
        .await
        .unwrap();
    assert_eq!(
        response.structured_content,
        Some(json!({"path":"news","files":[],"omitted":[],"complete":true}))
    );
}

#[tokio::test]
async fn fetch_preserves_site_names_that_cannot_be_saved_on_windows() {
    let open = Arc::new(());
    let data = gzip(&[
        ("A", b"1"),
        ("a", b"2"),
        ("aux.html", b"3"),
        ("notes.", b"4"),
    ]);
    let (tools, _server) = tools(vec![
        ("limits", limits()),
        ("sites/news/archive", archive("folder", &data)),
    ]);
    let result = tools
        .shelf_fetch(read_only(&open), args(json!({"path":"news"})))
        .await
        .unwrap()
        .structured_content
        .unwrap();
    let names: Vec<_> = result["files"]
        .as_array()
        .unwrap()
        .iter()
        .map(|file| file["name"].as_str().unwrap())
        .collect();
    assert_eq!(names, ["A", "a", "aux.html", "notes."]);
}

#[tokio::test]
async fn folder_keeps_names_and_binary_bytes_are_opt_in() {
    let open = Arc::new(());
    let (tools, _server) = tools(vec![
        ("limits", limits()),
        (
            "sites/news/archive?folder=data",
            archive(
                "folder",
                &gzip(&[("data/a", b"hi"), ("data/b", b"\x00"), ("data/c", b"\xff")]),
            ),
        ),
        ("limits", limits()),
        ("sites/news/files/data/b", file(b"\x00")),
    ]);
    let folder = tools
        .shelf_fetch(
            read_only(&open),
            args(json!({"path":"news","folder":"data"})),
        )
        .await
        .unwrap()
        .structured_content
        .unwrap();
    assert_eq!(
        folder,
        json!({"path":"news","files":[{"name":"data/a","content":"hi","size":2,"encoding":"text"}],
        "omitted":[{"name":"data/b","reason":"binary","size":1},{"name":"data/c","reason":"binary","size":1}],"complete":false})
    );
    let single = tools
        .shelf_fetch(
            read_only(&open),
            args(json!({"path":"news","file":"data/b","include_binary":true})),
        )
        .await
        .unwrap()
        .structured_content
        .unwrap();
    assert_eq!(
        single["files"][0],
        json!({"name":"data/b","content":"AA==","encoding":"base64","size":1})
    );
    assert_eq!(single["complete"], true);
}

#[tokio::test]
async fn bad_targets_and_a_disconnect_while_waiting_do_no_work() {
    let (tools, _server) = tools(vec![]);
    let open = Arc::new(());
    let result = tools
        .shelf_fetch(
            read_only(&open),
            args(json!({"path":"news","folder":"a","file":"b"})),
        )
        .await
        .unwrap();
    assert_eq!(result.is_error, Some(true));
    assert!(serde_json::from_value::<FetchArgs>(json!({"path":"news","unknown":true})).is_err());
    assert!(serde_json::from_value::<FilesArgs>(json!({"path":"news","unknown":true})).is_err());
    for limit in [0, 501] {
        let result = tools
            .shelf_list_files(
                read_only(&open),
                Parameters(serde_json::from_value(json!({"path":"news","limit":limit})).unwrap()),
            )
            .await
            .unwrap();
        assert!(serde_json::to_string(&result).unwrap().contains("500"));
    }
    let lock = upload::ONE.lock().await;
    let task = tools.shelf_fetch(read_only(&open), args(json!({"path":"news"})));
    tokio::pin!(task);
    tokio::select! {
        biased;
        _=&mut task=>panic!("fetch did not wait"),
        _=tokio::task::yield_now()=>(),
    }
    drop(open);
    drop(lock);
    let reply = task.await.unwrap();
    assert!(serde_json::to_string(&reply).unwrap().contains("cancelled"));
}

#[test]
fn omitted_large_images_do_not_use_the_content_budget() {
    let mut image = vec![b'a'; 5 << 20];
    image[16 << 10] = 0;
    let text = format!("{}é", "a".repeat(8191));
    let data = gzip(&[("a.png", &image), ("index.html", text.as_bytes())]);
    let (tools, _server) = tools(vec![
        ("limits", limits()),
        ("sites/news/archive", archive("folder", &data)),
        ("limits", limits()),
        ("sites/news/files/a.png", file(&image)),
        ("limits", limits()),
        ("sites/news/archive", archive("folder", &data)),
    ]);
    let get = |input| fetch::download(&tools.shelf, args(input).0, fetch::BUDGET);
    for input in [
        json!({"path":"news"}),
        json!({"path":"news","file":"a.png"}),
    ] {
        let result = get(input.clone()).unwrap().structured_content.unwrap();
        assert_eq!(result["complete"], false);
        assert_eq!(
            result["omitted"],
            json!([{"name":"a.png","reason":"binary","size":image.len()}])
        );
        if input.get("file").is_none() {
            assert_eq!(result["files"][0]["content"], text);
        } else {
            assert_eq!(result["files"], json!([]));
        }
    }
    assert!(
        get(json!({"path":"news","include_binary":true}))
            .unwrap_err()
            .to_string()
            .contains("shelf_list_files")
    );
}

#[test]
fn oversized_text_with_split_characters_is_not_binary() {
    let mut text = vec![b'a'; (4 << 20) + 1];
    text[8191..8195].copy_from_slice("🦀".as_bytes());
    let (tools, _server) = tools(vec![
        ("limits", limits()),
        (
            "sites/news/archive",
            archive("folder", &gzip(&[("text", &text)])),
        ),
        ("limits", limits()),
        ("sites/news/files/text", file(&text)),
    ]);
    for input in [json!({"path":"news"}), json!({"path":"news","file":"text"})] {
        let err = fetch::download(&tools.shelf, args(input).0, fetch::BUDGET).unwrap_err();
        assert!(err.to_string().contains("shelf_list_files"), "{err}");
    }
}

#[test]
fn source_and_serialized_limits_are_independent() {
    let make = || {
        tools(vec![
            ("limits", limits()),
            (
                "sites/news/archive",
                archive("folder", &gzip(&[("a", b"\x00"), ("b", b"\"\n")])),
            ),
        ])
    };
    let fetch = |budget| {
        let (tools, _server) = make();
        fetch::download(&tools.shelf, args(json!({"path":"news"})).0, budget)
    };
    let reply = fetch(Budget {
        source: 2,
        json: 1024,
    })
    .unwrap();
    let exact = serde_json::to_vec(&reply).unwrap().len();
    fetch(Budget {
        source: 2,
        json: exact,
    })
    .unwrap();
    for budget in [
        Budget {
            source: 1,
            json: 1024,
        },
        Budget {
            source: 2,
            json: exact - 1,
        },
    ] {
        let err = fetch(budget).unwrap_err().to_string();
        assert!(
            err.contains("shelf_list_files") && err.contains("shelf fetch"),
            "{err}"
        );
    }
}
