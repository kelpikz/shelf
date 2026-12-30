use super::*;
use crate::auth::Identity;
use axum::body::{Body, to_bytes};
use axum::http::Request;
use shelf_core::util::now;
use tower::ServiceExt;

fn settings() -> Settings {
    Settings::parse(
        "http://localhost:8081/mcp",
        "127.0.0.1:8081",
        "http://localhost:8080",
    )
    .unwrap()
}

fn app(config: Settings) -> Router {
    let shelf = Shelf::new(config.issuer.clone(), "no-key-file.json".into());
    router(config, shelf).unwrap()
}

#[test]
fn configuration_refuses_remote_http_and_unsafe_urls() {
    for url in [
        "http://evil.example/mcp",
        "https://mcp.example/mcp?token=secret",
        "https://name:password@mcp.example/mcp",
        "https://mcp.example/other",
    ] {
        assert!(Settings::parse(url, "127.0.0.1:8081", "http://localhost:8080").is_err());
    }
    assert!(
        Settings::parse(
            "http://localhost:8081/mcp",
            "127.0.0.1:8081",
            "http://evil.example",
        )
        .is_err()
    );
}

#[tokio::test]
async fn discovery_is_public_but_cookie_only_and_bad_hosts_cannot_call_tools() {
    let app = app(settings());
    let response = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/.well-known/oauth-protected-resource/mcp")
                .header("host", "localhost:8081")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(response.status(), StatusCode::OK);
    let metadata: serde_json::Value =
        serde_json::from_slice(&to_bytes(response.into_body(), 8192).await.unwrap()).unwrap();
    assert_eq!(metadata["resource"], "http://localhost:8081/mcp");
    let response = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/mcp")
                .method("POST")
                .header("host", "localhost:8081")
                .header("cookie", "shelf_session=not-a-token")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
    assert!(
        response.headers()["www-authenticate"]
            .to_str()
            .unwrap()
            .contains("resource_metadata=")
    );
    for (header, value) in [("host", "evil.example"), ("origin", "https://evil.example")] {
        let mut request = Request::builder()
            .uri("/mcp")
            .header("host", "localhost:8081")
            .body(Body::empty())
            .unwrap();
        request.headers_mut().insert(header, value.parse().unwrap());
        assert_eq!(
            app.clone().oneshot(request).await.unwrap().status(),
            StatusCode::FORBIDDEN
        );
    }
}

#[test]
fn token_identity_must_match_issuer_audience_expiry_and_scope() {
    let config = settings();
    let valid = || Identity {
        iss: config.issuer.clone(),
        sub: "1".into(),
        aud: config.resource.clone(),
        scope: "shelf:read".into(),
        expires_at: now() + 60,
    };
    assert!(config.accepts(&valid()));
    for field in ["iss", "aud", "scope", "expires"] {
        let mut identity = valid();
        match field {
            "iss" => identity.iss = "https://evil.example".into(),
            "aud" => identity.aud = "other".into(),
            "scope" => identity.scope = "shelf:reader".into(),
            _ => identity.expires_at = now() - 1,
        }
        assert!(!config.accepts(&identity), "accepted wrong {field}");
    }
}

#[tokio::test]
async fn authenticated_client_can_discover_and_call_status_then_revocation_blocks_it() {
    use axum::routing::get;
    use std::sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    };
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let issuer = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let config = Settings::parse("https://mcp.example/mcp", "127.0.0.1:8081", &issuer).unwrap();
    let issuer_copy = issuer.clone();
    let revoked = Arc::new(AtomicBool::new(false));
    let revoked_copy = revoked.clone();
    let fake=Router::new().route("/oauth/session",get(move |headers:axum::http::HeaderMap|{
        let revoked=revoked_copy.clone();let issuer=issuer_copy.clone();
        async move {
            if revoked.load(Ordering::SeqCst)||headers.get("authorization").and_then(|h|h.to_str().ok())!=Some("Bearer test-opaque-token") {return StatusCode::UNAUTHORIZED.into_response()}
            Json(json!({"iss":issuer,"sub":"1","aud":"https://mcp.example/mcp","scope":"shelf:read","expires_at":now()+60})).into_response()
        }
    }));
    let server = tokio::spawn(async move { axum::serve(listener, fake).await.unwrap() });
    let app = app(config);
    for payload in [
        json!({"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}),
        json!({"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}),
        json!({"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"shelf_status","arguments":{}}}),
    ] {
        let request = Request::builder()
            .method("POST")
            .uri("/mcp")
            .header("host", "mcp.example")
            .header("authorization", "Bearer test-opaque-token")
            .header("content-type", "application/json")
            .header("accept", "application/json, text/event-stream")
            .header("mcp-protocol-version", "2025-06-18")
            .body(Body::from(payload.to_string()))
            .unwrap();
        let response = app.clone().oneshot(request).await.unwrap();
        let status = response.status();
        let body = to_bytes(response.into_body(), 32768).await.unwrap();
        assert_eq!(status, StatusCode::OK, "{}", String::from_utf8_lossy(&body));
        let result: serde_json::Value = serde_json::from_slice(&body).unwrap();
        assert!(result.get("error").is_none(), "{result}");
        assert!(!String::from_utf8_lossy(&body).contains("test-opaque-token"));
        if payload["method"] == "tools/list" {
            let tools = result["result"]["tools"].as_array().unwrap();
            assert!(tools.iter().any(|t| t["name"] == "shelf_status"));
            for name in ["shelf_list_files", "shelf_fetch"] {
                let tool = tools.iter().find(|t| t["name"] == name).unwrap();
                assert_eq!(tool["annotations"]["readOnlyHint"], true);
                assert_eq!(tool["annotations"]["destructiveHint"], false);
            }
        }
        if payload["method"] == "tools/call" {
            let status = &result["result"]["structuredContent"];
            assert_eq!(status["authenticated"], true);
            assert_eq!(status["logged_in"], false);
        }
    }
    revoked.store(true, Ordering::SeqCst);
    let request = Request::builder()
        .uri("/mcp")
        .method("POST")
        .header("host", "mcp.example")
        .header("authorization", "Bearer test-opaque-token")
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        app.oneshot(request).await.unwrap().status(),
        StatusCode::UNAUTHORIZED
    );
    server.abort();
}

#[tokio::test]
async fn a_request_over_the_limit_is_refused_before_it_is_read() {
    let request = Request::builder()
        .uri("/mcp")
        .method("POST")
        .header("host", "localhost:8081")
        .header("content-length", MAX_BODY + 1)
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        app(settings()).oneshot(request).await.unwrap().status(),
        StatusCode::PAYLOAD_TOO_LARGE
    );
}

#[tokio::test]
async fn health_check_works_with_any_host() {
    let request = Request::builder()
        .uri("/healthz")
        .header("host", "127.0.0.1:8081")
        .body(Body::empty())
        .unwrap();
    let config = Settings::parse(
        "https://mcp.example/mcp",
        "0.0.0.0:8081",
        "https://shelf.example",
    )
    .unwrap();
    assert_eq!(
        app(config).oneshot(request).await.unwrap().status(),
        StatusCode::OK
    );
}
