mod auth;
mod key;
#[cfg(test)]
mod tests;
mod tools;
mod upload;

use std::process::ExitCode;
use std::sync::Arc;

use anyhow::Result;
use axum::{
    Json, Router,
    extract::{Request, State},
    http::{StatusCode, header},
    middleware::{self, Next},
    response::{IntoResponse, Response},
    routing::get,
};
use rmcp::transport::streamable_http_server::{
    StreamableHttpServerConfig, StreamableHttpService, session::local::LocalSessionManager,
};
use serde_json::json;

use auth::Settings;
use key::Shelf;
use tools::Tools;

/// What the MCP asks for. A connection with only shelf:read cannot change Sites.
const SCOPES: [&str; 2] = ["shelf:read", "shelf:write"];

#[derive(Clone)]
struct AppState {
    config: Settings,
    http: reqwest::Client,
}

fn router(config: Settings, shelf: Shelf) -> Result<Router> {
    let max_body = config.max_body;
    let state = Arc::new(AppState {
        config,
        http: auth::http_client()?,
    });
    let shelf = Arc::new(shelf);
    let service = StreamableHttpService::new(
        move || Ok(Tools::new(shelf.clone())),
        LocalSessionManager::default().into(),
        StreamableHttpServerConfig::default()
            // rmcp allows only loopback hosts by default; check_address enforces the configured host.
            .disable_allowed_hosts()
            .with_legacy_session_mode(false)
            .with_json_response(true)
            .with_max_request_body_bytes(max_body),
    );
    let protected = Router::new()
        .route_service("/mcp", service)
        .layer(middleware::from_fn_with_state(state.clone(), require_owner));
    Ok(Router::new()
        .route("/.well-known/oauth-protected-resource/mcp", get(metadata))
        .route("/.well-known/oauth-protected-resource", get(metadata))
        .merge(protected)
        .with_state(state.clone())
        .layer(tower_http::limit::RequestBodyLimitLayer::new(max_body))
        .layer(middleware::from_fn_with_state(state, check_address)))
}

async fn metadata(State(state): State<Arc<AppState>>) -> Json<serde_json::Value> {
    Json(
        json!({"resource":state.config.resource,"authorization_servers":[state.config.issuer],"scopes_supported":SCOPES,"bearer_methods_supported":["header"]}),
    )
}

fn challenge(config: &Settings) -> Response {
    let mut response = (
        StatusCode::UNAUTHORIZED,
        Json(json!({"error":"invalid_token"})),
    )
        .into_response();
    let value = format!(
        "Bearer resource_metadata=\"{}\", scope=\"{}\"",
        config.metadata_url(),
        SCOPES.join(" ")
    );
    if let Ok(value) = value.parse() {
        response
            .headers_mut()
            .insert(header::WWW_AUTHENTICATE, value);
    }
    response
}

async fn require_owner(
    State(state): State<Arc<AppState>>,
    mut request: Request,
    next: Next,
) -> Response {
    if request.method() == axum::http::Method::OPTIONS {
        return StatusCode::NO_CONTENT.into_response();
    }
    let headers = request.headers();
    if headers.get_all(header::AUTHORIZATION).iter().count() != 1 {
        return challenge(&state.config);
    }
    let Some(token) = headers
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.split_once(' '))
        .filter(|(scheme, _)| scheme.eq_ignore_ascii_case("Bearer"))
        .map(|(_, token)| token)
        .filter(|v| !v.is_empty() && v.len() <= 256)
    else {
        return challenge(&state.config);
    };
    match auth::verify(&state.config, &state.http, token).await {
        Ok(Some(identity)) => {
            request.extensions_mut().insert(identity);
            next.run(request).await
        }
        Ok(None) => challenge(&state.config),
        Err(_) => (
            StatusCode::SERVICE_UNAVAILABLE,
            Json(json!({"error":"authorization_unavailable"})),
        )
            .into_response(),
    }
}

async fn check_address(
    State(state): State<Arc<AppState>>,
    request: Request,
    next: Next,
) -> Response {
    let headers = request.headers();
    if headers.get_all(header::HOST).iter().count() != 1
        || !headers
            .get(header::HOST)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|host| state.config.accepts_host(host))
    {
        return StatusCode::FORBIDDEN.into_response();
    }
    if headers.get_all(header::ORIGIN).iter().count() > 1 {
        return StatusCode::FORBIDDEN.into_response();
    }
    let origin = headers.get(header::ORIGIN).cloned();
    if origin.as_ref().is_some_and(|origin| {
        origin
            .to_str()
            .ok()
            .is_none_or(|o| !state.config.origins.iter().any(|allowed| allowed == o))
    }) {
        return StatusCode::FORBIDDEN.into_response();
    }
    let mut response = next.run(request).await;
    response
        .headers_mut()
        .insert(header::CACHE_CONTROL, "no-store".parse().unwrap());
    if let Some(origin) = origin {
        let headers = response.headers_mut();
        headers.insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, origin);
        headers.insert(header::VARY, "Origin".parse().unwrap());
        headers.insert(
            header::ACCESS_CONTROL_ALLOW_METHODS,
            "POST, GET, DELETE, OPTIONS".parse().unwrap(),
        );
        headers.insert(
            header::ACCESS_CONTROL_ALLOW_HEADERS,
            "Authorization, Content-Type, Accept, MCP-Protocol-Version, MCP-Session-Id"
                .parse()
                .unwrap(),
        );
        headers.insert(
            header::ACCESS_CONTROL_EXPOSE_HEADERS,
            "WWW-Authenticate, MCP-Session-Id, MCP-Protocol-Version"
                .parse()
                .unwrap(),
        );
    }
    response
}

const HELP: &str = "\
Serve the authenticated MCP endpoint (settings come from env variables)

Usage: shelf-mcp

Options:
  -h, --help  Print help";

fn main() -> ExitCode {
    // All the settings are env variables, so an argument never starts the server.
    if let Some(arg) = std::env::args_os().nth(1) {
        if arg == "--help" || arg == "-h" {
            println!("{HELP}");
            return ExitCode::SUCCESS;
        }
        eprintln!(
            "error: unexpected argument '{}' found\n\nFor more information, try '--help'.",
            arg.to_string_lossy()
        );
        return ExitCode::from(2);
    }
    match run() {
        Ok(()) => ExitCode::SUCCESS,
        Err(e) => {
            // The same text as an error of the CLI.
            eprintln!("error: {e}");
            for cause in e.chain().skip(1) {
                eprintln!("  {cause}");
            }
            ExitCode::FAILURE
        }
    }
}

fn run() -> Result<()> {
    let config = Settings::load()?;
    let bind = config.bind;
    let runtime = tokio::runtime::Runtime::new()?;
    runtime.block_on(async move {
        let shelf = Shelf::load(config.issuer.clone());
        let app = router(config, shelf)?;
        let listener = tokio::net::TcpListener::bind(bind).await?;
        eprintln!("Shelf MCP listening on {bind}.");
        axum::serve(listener, app)
            .with_graceful_shutdown(async {
                let _ = tokio::signal::ctrl_c().await;
            })
            .await?;
        Ok(())
    })
}
