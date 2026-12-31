mod auth;
mod fetch;
mod put;
#[cfg(test)]
mod tests;
mod tools;
mod upload;

use std::process::ExitCode;
use std::sync::{Arc, Mutex, Weak};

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
use shelf_core::client::Client;
use tokio::sync::{OwnedSemaphorePermit, Semaphore};

use auth::Settings;
use tools::Tools;

/// What the MCP asks for. A connection with only shelf:read cannot change Sites.
const SCOPES: [&str; 2] = ["shelf:read", "shelf:write"];

/// The largest request, with the files of an upload. Base64 makes a file 4/3 larger,
/// so this holds 12 MiB of binary files. nginx and mem_limit must allow it too.
const MAX_BODY: usize = 16 << 20;

/// Only one request larger than this is in memory at a time.
const LARGE: u64 = 1 << 20;

/// The permit of a large request.
type LargeRequest = Arc<OwnedSemaphorePermit>;

/// Dead after the client disconnects. rmcp runs a tool in its own task, which
/// a disconnect does not stop.
type OpenRequest = Weak<()>;

#[derive(Clone, Copy)]
pub(crate) enum AuthFailure {
    InvalidToken,
    InsufficientScope,
}

/// Set by a tool when an auth refusal occurs before a partial write, so the
/// HTTP middleware returns a standards-compliant 401 or 403 challenge.
pub(crate) type AuthOutcome = Arc<Mutex<Option<AuthFailure>>>;

pub(crate) struct Shelf {
    server: String,
}

impl Shelf {
    pub fn new(server: String) -> Self {
        Self { server }
    }

    pub fn server(&self) -> &str {
        &self.server
    }

    pub fn client(&self) -> Result<Client> {
        Client::new(&self.server)
    }
}

#[derive(Clone)]
struct AppState {
    config: Settings,
    http: reqwest::Client,
    large: Arc<Semaphore>,
}

fn router(config: Settings, shelf: Shelf) -> Result<Router> {
    let state = Arc::new(AppState {
        config,
        http: auth::http_client()?,
        large: Arc::new(Semaphore::new(1)),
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
            .with_max_request_body_bytes(MAX_BODY),
    );
    let protected = Router::new()
        .route_service("/mcp", service)
        .layer(middleware::from_fn_with_state(state.clone(), require_owner));
    let app = Router::new()
        .route("/.well-known/oauth-protected-resource/mcp", get(metadata))
        .route("/.well-known/oauth-protected-resource", get(metadata))
        .merge(protected)
        .with_state(state.clone())
        .layer(tower_http::limit::RequestBodyLimitLayer::new(MAX_BODY))
        .layer(middleware::from_fn_with_state(state, check_address));
    // Outside check_address: a health check on the Docker host has a different Host.
    Ok(Router::new()
        .route("/healthz", get(|| async { "ok\n" }))
        .fallback_service(app))
}

async fn metadata(State(state): State<Arc<AppState>>) -> Json<serde_json::Value> {
    Json(
        json!({"resource":state.config.resource,"authorization_servers":[state.config.issuer],"scopes_supported":SCOPES,"bearer_methods_supported":["header"]}),
    )
}

fn challenge(config: &Settings, error: Option<&str>) -> Response {
    let mut response = (
        StatusCode::UNAUTHORIZED,
        Json(json!({"error":"invalid_token"})),
    )
        .into_response();
    let value = match error {
        Some(code) => format!(
            "Bearer error=\"{code}\", resource_metadata=\"{}\", scope=\"{}\"",
            config.metadata_url(),
            SCOPES.join(" ")
        ),
        None => format!(
            "Bearer resource_metadata=\"{}\", scope=\"{}\"",
            config.metadata_url(),
            SCOPES.join(" ")
        ),
    };
    if let Ok(value) = value.parse() {
        response
            .headers_mut()
            .insert(header::WWW_AUTHENTICATE, value);
    }
    response
}

fn insufficient_scope(config: &Settings) -> Response {
    let mut response = (
        StatusCode::FORBIDDEN,
        Json(json!({
            "error": "insufficient_scope",
            "error_description": "This connection can only read. To change Sites, the Owner must connect again and approve the shelf:write scope."
        })),
    )
        .into_response();
    let value = format!(
        "Bearer error=\"insufficient_scope\", resource_metadata=\"{}\", scope=\"{}\"",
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
    let headers = request.headers();
    if headers.get_all(header::AUTHORIZATION).iter().count() != 1 {
        return challenge(&state.config, None);
    }
    let Some(token) = headers
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.split_once(' '))
        .filter(|(scheme, _)| scheme.eq_ignore_ascii_case("Bearer"))
        .map(|(_, token)| token.to_owned())
        .filter(|v| !v.is_empty() && v.len() <= 256 && !v.chars().any(char::is_whitespace))
    else {
        return challenge(&state.config, None);
    };
    // Remove the client's OAuth token before rmcp clones request Parts.
    request.headers_mut().remove(header::AUTHORIZATION);
    match auth::verify(&state.config, &state.http, &token).await {
        Ok(Some(session)) => {
            request.extensions_mut().insert(session.identity);
            request.extensions_mut().insert(session.api_token);
            let outcome: AuthOutcome = Arc::new(Mutex::new(None));
            request.extensions_mut().insert(outcome.clone());
            // Before the body is read, so that a waiting request uses no memory.
            if is_large(&request) {
                let permit = state.large.clone().acquire_owned().await;
                let permit: LargeRequest = Arc::new(permit.expect("never closed"));
                request.extensions_mut().insert(permit);
            }
            let open = Arc::new(());
            let link: OpenRequest = Arc::downgrade(&open);
            request.extensions_mut().insert(link);
            let response = next.run(request).await;
            drop(open);
            match *outcome.lock().unwrap_or_else(|e| e.into_inner()) {
                Some(AuthFailure::InvalidToken) => challenge(&state.config, Some("invalid_token")),
                Some(AuthFailure::InsufficientScope) => insufficient_scope(&state.config),
                None => response,
            }
        }
        Ok(None) => challenge(&state.config, Some("invalid_token")),
        Err(e) => {
            eprintln!("auth exchange failed: {e}");
            (
                StatusCode::SERVICE_UNAVAILABLE,
                Json(json!({"error":"authorization_unavailable"})),
            )
                .into_response()
        }
    }
}

/// A POST without a length can be large too.
fn is_large(request: &Request) -> bool {
    request.method() == axum::http::Method::POST
        && request
            .headers()
            .get(header::CONTENT_LENGTH)
            .and_then(|v| v.to_str().ok()?.parse::<u64>().ok())
            .is_none_or(|length| length > LARGE)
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
    // Browsers send Origin. A page of another website must not call the MCP.
    let own = state.config.origin();
    if headers.get_all(header::ORIGIN).iter().any(|o| *o != own) {
        return StatusCode::FORBIDDEN.into_response();
    }
    let mut response = next.run(request).await;
    response
        .headers_mut()
        .insert(header::CACHE_CONTROL, "no-store".parse().unwrap());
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

/// Ctrl+C, or SIGTERM from `docker stop`. An open upload can finish first.
async fn stopped() {
    #[cfg(unix)]
    {
        use tokio::signal::unix::{SignalKind, signal};
        if let Ok(mut term) = signal(SignalKind::terminate()) {
            tokio::select! {
                _ = term.recv() => {}
                _ = tokio::signal::ctrl_c() => {}
            }
            return;
        }
    }
    let _ = tokio::signal::ctrl_c().await;
}

fn run() -> Result<()> {
    let config = Settings::load()?;
    let bind = config.bind;
    let runtime = tokio::runtime::Runtime::new()?;
    runtime.block_on(async move {
        let shelf = Shelf::new(config.issuer.clone());
        let app = router(config, shelf)?;
        let listener = tokio::net::TcpListener::bind(bind).await?;
        eprintln!("Shelf MCP listening on {bind}.");
        axum::serve(listener, app)
            .with_graceful_shutdown(stopped())
            .await?;
        Ok(())
    })
}
