use super::*;
use crate::auth::{Identity, Secret};
use axum::body::{Body, to_bytes};
use axum::http::Request;
use shelf_core::util::now;
use tower::ServiceExt;

const TEST_SECRET: &str = "0123456789abcdef0123456789abcdef";

fn settings() -> Settings {
    Settings::parse(
        "http://localhost:8081/mcp",
        "127.0.0.1:8081",
        "http://localhost:8080",
        TEST_SECRET,
    )
    .unwrap()
}

fn app(config: Settings) -> Router {
    let shelf = Shelf::new(config.issuer.clone());
    router(config, shelf).unwrap()
}

#[test]
fn configuration_refuses_remote_http_unsafe_urls_and_bad_secrets() {
    for url in [
        "http://evil.example/mcp",
        "https://mcp.example/mcp?token=secret",
        "https://name:password@mcp.example/mcp",
        "https://mcp.example/other",
    ] {
        assert!(
            Settings::parse(url, "127.0.0.1:8081", "http://localhost:8080", TEST_SECRET).is_err()
        );
    }
    assert!(
        Settings::parse(
            "http://localhost:8081/mcp",
            "127.0.0.1:8081",
            "http://evil.example",
            TEST_SECRET,
        )
        .is_err()
    );
    let too_short = "s".repeat(31);
    let too_long = "s".repeat(257);
    let with_space = format!("{} ", "s".repeat(31));
    let non_ascii = "é".repeat(32);
    for secret in ["", &too_short, &too_long, &with_space, &non_ascii] {
        assert!(
            Settings::parse(
                "http://localhost:8081/mcp",
                "127.0.0.1:8081",
                "http://localhost:8080",
                secret,
            )
            .is_err()
        );
    }
    // Redacted Debug never leaks credentials.
    let s = Secret::parse(TEST_SECRET).unwrap();
    assert!(!format!("{s:?}").contains(TEST_SECRET));
    let api = auth::ApiToken::new("shelf_api_secret_value".into());
    assert!(!format!("{api:?}").contains("shelf_api_secret_value"));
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
    use axum::routing::post;
    use std::sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    };
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let issuer = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let config = Settings::parse(
        "https://mcp.example/mcp",
        "127.0.0.1:8081",
        &issuer,
        TEST_SECRET,
    )
    .unwrap();
    let issuer_copy = issuer.clone();
    let revoked = Arc::new(AtomicBool::new(false));
    let revoked_copy = revoked.clone();
    let fake = Router::new().route(
        "/oauth/session",
        post(move |headers: axum::http::HeaderMap| {
            let revoked = revoked_copy.clone();
            let issuer = issuer_copy.clone();
            async move {
                if headers
                    .get("x-shelf-mcp-secret")
                    .and_then(|h| h.to_str().ok())
                    != Some(TEST_SECRET)
                {
                    return StatusCode::FORBIDDEN.into_response();
                }
                if revoked.load(Ordering::SeqCst)
                    || headers.get("authorization").and_then(|h| h.to_str().ok())
                        != Some("Bearer test-opaque-token")
                {
                    return StatusCode::UNAUTHORIZED.into_response();
                }
                Json(json!({
                    "iss": issuer,
                    "sub": "1",
                    "aud": "https://mcp.example/mcp",
                    "scope": "shelf:read",
                    "expires_at": now() + 60,
                    "api_token": "shelf_api_test_credential",
                    "api_expires_at": now() + 60,
                }))
                .into_response()
            }
        }),
    );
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
        let body_text = String::from_utf8_lossy(&body);
        assert!(!body_text.contains("test-opaque-token"));
        assert!(!body_text.contains("shelf_api_test_credential"));
        assert!(!body_text.contains(TEST_SECRET));
        let result: serde_json::Value = serde_json::from_slice(&body).unwrap();
        assert!(result.get("error").is_none(), "{result}");
        if payload["method"] == "tools/list" {
            let mut names: Vec<_> = result["result"]["tools"]
                .as_array()
                .unwrap()
                .iter()
                .map(|t| t["name"].as_str().unwrap())
                .collect();
            names.sort();
            assert_eq!(
                names,
                [
                    "shelf_check",
                    "shelf_delete",
                    "shelf_fetch",
                    "shelf_info",
                    "shelf_list",
                    "shelf_list_files",
                    "shelf_put_file",
                    "shelf_set_archived",
                    "shelf_set_info",
                    "shelf_set_visibility",
                    "shelf_status",
                    "shelf_upload",
                ]
            );
            for name in ["shelf_list_files", "shelf_fetch"] {
                let tool = result["result"]["tools"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .find(|t| t["name"] == name)
                    .unwrap();
                assert_eq!(tool["annotations"]["readOnlyHint"], true);
                assert_eq!(tool["annotations"]["destructiveHint"], false);
            }
        }
        if payload["method"] == "tools/call" {
            let status = &result["result"]["structuredContent"];
            assert_eq!(status["authenticated"], true);
            assert!(status.get("logged_in").is_none());
            assert_eq!(status["scope"], "shelf:read");
        }
    }

    // Read-only connection calling a write tool receives HTTP 403 insufficient_scope.
    let write_req = Request::builder()
        .method("POST")
        .uri("/mcp")
        .header("host", "mcp.example")
        .header("authorization", "Bearer test-opaque-token")
        .header("content-type", "application/json")
        .header("accept", "application/json, text/event-stream")
        .header("mcp-protocol-version", "2025-06-18")
        .body(Body::from(
            json!({"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"shelf_delete","arguments":{"path":"notes","confirm_path":"notes"}}})
                .to_string(),
        ))
        .unwrap();
    let write_resp = app.clone().oneshot(write_req).await.unwrap();
    assert_eq!(write_resp.status(), StatusCode::FORBIDDEN);
    assert!(
        write_resp.headers()["www-authenticate"]
            .to_str()
            .unwrap()
            .contains("insufficient_scope")
    );

    // Revocation triggers HTTP 401 with WWW-Authenticate.
    revoked.store(true, Ordering::SeqCst);
    let request = Request::builder()
        .uri("/mcp")
        .method("POST")
        .header("host", "mcp.example")
        .header("authorization", "Bearer test-opaque-token")
        .body(Body::empty())
        .unwrap();
    let resp = app.oneshot(request).await.unwrap();
    assert_eq!(resp.status(), StatusCode::UNAUTHORIZED);
    assert!(
        resp.headers()["www-authenticate"]
            .to_str()
            .unwrap()
            .contains("invalid_token")
    );
    server.abort();
}

#[tokio::test]
async fn wrong_mcp_secret_returns_503_and_mid_call_401_triggers_http_401_except_partial_upload() {
    use axum::routing::{get, post};
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let issuer = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let issuer_copy = issuer.clone();
    let fake = Router::new()
        .route(
            "/oauth/session",
            post(move |headers: axum::http::HeaderMap| {
                let issuer = issuer_copy.clone();
                async move {
                    if headers
                        .get("x-shelf-mcp-secret")
                        .and_then(|h| h.to_str().ok())
                        != Some(TEST_SECRET)
                    {
                        return StatusCode::FORBIDDEN.into_response();
                    }
                    Json(json!({
                        "iss": issuer,
                        "sub": "1",
                        "aud": "https://mcp.example/mcp",
                        "scope": "shelf:read shelf:write",
                        "expires_at": now() + 60,
                        "api_token": "shelf_api_expiring_token",
                        "api_expires_at": now() + 60,
                    }))
                    .into_response()
                }
            }),
        )
        .route(
            "/api/v1/sites",
            get(|| async {
                (
                    StatusCode::UNAUTHORIZED,
                    Json(json!({"error":{"code":"unauthorized","message":"expired"}})),
                )
            }),
        )
        .route(
            "/api/v1/limits",
            get(|| async {
                Json(json!({"max_upload_bytes":10<<20,"max_unpacked_bytes":50<<20,"max_files":1000,"upload_timeout_seconds":120}))
            }),
        )
        .route(
            "/api/v1/sites/partial",
            get(|| async { Json(json!({"taken":false,"site":null})) })
                .put(|| async {
                    Json(json!({
                        "path":"partial","kind":"file","file":"a.txt","visibility":"private",
                        "archived":false,"updated_at":123,"url":"https://files.example/partial",
                        "name":"partial","description":""
                    }))
                })
                .patch(|| async {
                    (
                        StatusCode::UNAUTHORIZED,
                        Json(json!({"error":{"code":"unauthorized","message":"expired"}})),
                    )
                }),
        );
    let server = tokio::spawn(async move { axum::serve(listener, fake).await.unwrap() });

    // Wrong MCP secret -> 503 (never 401).
    let wrong_cfg = Settings::parse(
        "https://mcp.example/mcp",
        "127.0.0.1:8081",
        &issuer,
        "fedcba9876543210fedcba9876543210",
    )
    .unwrap();
    let req = Request::builder()
        .method("POST")
        .uri("/mcp")
        .header("host", "mcp.example")
        .header("authorization", "Bearer any-token")
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        app(wrong_cfg).oneshot(req).await.unwrap().status(),
        StatusCode::SERVICE_UNAVAILABLE
    );

    let cfg = Settings::parse(
        "https://mcp.example/mcp",
        "127.0.0.1:8081",
        &issuer,
        TEST_SECRET,
    )
    .unwrap();
    let app = app(cfg);

    // Mid-call 401 on a read tool returns HTTP 401 with WWW-Authenticate.
    let list_req = Request::builder()
        .method("POST")
        .uri("/mcp")
        .header("host", "mcp.example")
        .header("authorization", "Bearer any-token")
        .header("content-type", "application/json")
        .header("accept", "application/json, text/event-stream")
        .header("mcp-protocol-version", "2025-06-18")
        .body(Body::from(
            json!({"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"shelf_list","arguments":{}}})
                .to_string(),
        ))
        .unwrap();
    let list_resp = app.clone().oneshot(list_req).await.unwrap();
    assert_eq!(list_resp.status(), StatusCode::UNAUTHORIZED);
    assert!(
        list_resp.headers()["www-authenticate"]
            .to_str()
            .unwrap()
            .contains("invalid_token")
    );

    // Token expiry between PUT and PATCH preserves partial-success message (HTTP 200 tool error, no blind retry).
    let upload_req = Request::builder()
        .method("POST")
        .uri("/mcp")
        .header("host", "mcp.example")
        .header("authorization", "Bearer any-token")
        .header("content-type", "application/json")
        .header("accept", "application/json, text/event-stream")
        .header("mcp-protocol-version", "2025-06-18")
        .body(Body::from(
            json!({"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"shelf_upload","arguments":{
                "path":"partial","kind":"file","name":"My title",
                "files":[{"name":"a.txt","content":"hello"}]
            }}})
            .to_string(),
        ))
        .unwrap();
    let upload_resp = app.oneshot(upload_req).await.unwrap();
    assert_eq!(upload_resp.status(), StatusCode::OK);
    let body = to_bytes(upload_resp.into_body(), 32768).await.unwrap();
    let text = String::from_utf8_lossy(&body);
    assert!(
        text.contains("The files are uploaded, but the name and the description are not saved."),
        "{text}"
    );
    assert!(text.contains("shelf_info"), "{text}");
    assert!(!text.contains("shelf_api_expiring_token"));

    server.abort();
}

#[tokio::test]
async fn shelf_check_propagates_401_but_falls_back_on_server_errors() {
    use axum::routing::{get, post};
    use std::sync::{
        Arc,
        atomic::{AtomicU16, Ordering},
    };
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let issuer = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let issuer_copy = issuer.clone();
    let limits_status = Arc::new(AtomicU16::new(401));
    let limits_copy = limits_status.clone();
    let fake = Router::new()
        .route(
            "/oauth/session",
            post(move || {
                let issuer = issuer_copy.clone();
                async move {
                    Json(json!({
                        "iss": issuer,
                        "sub": "1",
                        "aud": "https://mcp.example/mcp",
                        "scope": "shelf:read",
                        "expires_at": now() + 60,
                        "api_token": "shelf_api_check_token",
                        "api_expires_at": now() + 60,
                    }))
                }
            }),
        )
        .route(
            "/api/v1/limits",
            get(move || {
                let code = limits_copy.load(Ordering::SeqCst);
                async move {
                    (
                        StatusCode::from_u16(code).unwrap(),
                        Json(json!({"error":{"code":"err","message":"fail"}})),
                    )
                }
            }),
        );
    let server = tokio::spawn(async move { axum::serve(listener, fake).await.unwrap() });
    let cfg = Settings::parse(
        "https://mcp.example/mcp",
        "127.0.0.1:8081",
        &issuer,
        TEST_SECRET,
    )
    .unwrap();
    let app = app(cfg);
    let make_req = || {
        Request::builder()
            .method("POST")
            .uri("/mcp")
            .header("host", "mcp.example")
            .header("authorization", "Bearer any-token")
            .header("content-type", "application/json")
            .header("accept", "application/json, text/event-stream")
            .header("mcp-protocol-version", "2025-06-18")
            .body(Body::from(
                json!({"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"shelf_check","arguments":{
                    "kind":"file","files":[{"name":"a.txt","content":"hi"}]
                }}})
                .to_string(),
            ))
            .unwrap()
    };

    // 401 from /api/v1/limits must trigger HTTP 401, not silently fall back to defaults.
    let resp = app.clone().oneshot(make_req()).await.unwrap();
    assert_eq!(resp.status(), StatusCode::UNAUTHORIZED);

    // 500 from /api/v1/limits still falls back to DEFAULT_LIMITS.
    limits_status.store(500, Ordering::SeqCst);
    let resp = app.clone().oneshot(make_req()).await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let body = to_bytes(resp.into_body(), 32768).await.unwrap();
    let result: serde_json::Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(
        result["result"]["structuredContent"]["limits_from"],
        "defaults"
    );

    // A generic 403 (not code="insufficient_scope", e.g. proxy/firewall) must not
    // be misreported as an OAuth insufficient_scope challenge.
    limits_status.store(403, Ordering::SeqCst);
    let resp = app.oneshot(make_req()).await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let body = to_bytes(resp.into_body(), 32768).await.unwrap();
    let result: serde_json::Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(
        result["result"]["structuredContent"]["limits_from"],
        "defaults"
    );

    server.abort();
}

#[tokio::test]
async fn authorization_header_is_stripped_before_downstream_handler() {
    use axum::routing::post;
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let issuer = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let issuer_copy = issuer.clone();
    let fake = Router::new().route(
        "/oauth/session",
        post(move || {
            let issuer = issuer_copy.clone();
            async move {
                Json(json!({
                    "iss": issuer,
                    "sub": "1",
                    "aud": "https://mcp.example/mcp",
                    "scope": "shelf:read",
                    "expires_at": now() + 60,
                    "api_token": "shelf_api_stripped_test",
                    "api_expires_at": now() + 60,
                }))
            }
        }),
    );
    let server = tokio::spawn(async move { axum::serve(listener, fake).await.unwrap() });
    let config = Settings::parse(
        "https://mcp.example/mcp",
        "127.0.0.1:8081",
        &issuer,
        TEST_SECRET,
    )
    .unwrap();
    let state = Arc::new(AppState {
        config,
        http: auth::http_client().unwrap(),
        large: Arc::new(Semaphore::new(1)),
    });
    let test_router = Router::new()
        .route(
            "/mcp",
            post(|req: axum::extract::Request| async move {
                assert!(req.headers().get(header::AUTHORIZATION).is_none());
                assert!(req.extensions().get::<auth::ApiToken>().is_some());
                StatusCode::OK
            }),
        )
        .layer(middleware::from_fn_with_state(state, require_owner));
    let req = Request::builder()
        .method("POST")
        .uri("/mcp")
        .header("authorization", "Bearer client-raw-token")
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        test_router.oneshot(req).await.unwrap().status(),
        StatusCode::OK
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
        TEST_SECRET,
    )
    .unwrap();
    assert_eq!(
        app(config).oneshot(request).await.unwrap().status(),
        StatusCode::OK
    );
}
