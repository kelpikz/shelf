use std::{fmt, net::SocketAddr, time::Duration};

use anyhow::{Context, Result, bail};
use reqwest::Url;
use serde::{Deserialize, Serialize};
use shelf_core::util::now;

/// A secret shared only between shelf-mcp and the Shelf server.
#[derive(Clone)]
pub(super) struct Secret(String);

impl Secret {
    pub fn parse(raw: &str) -> Result<Self> {
        if !(32..=256).contains(&raw.len()) || !raw.bytes().all(|b| (0x21..=0x7e).contains(&b)) {
            bail!("SHELF_MCP_SECRET must be 32 to 256 printable ASCII characters with no spaces.");
        }
        Ok(Self(raw.to_owned()))
    }

    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for Secret {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Secret([redacted])")
    }
}

/// A short-lived API credential issued by Shelf for one verified MCP request.
/// Never serialized or printed.
#[derive(Clone)]
pub(super) struct ApiToken(String);

impl ApiToken {
    pub fn new(token: String) -> Self {
        Self(token)
    }

    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for ApiToken {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("ApiToken([redacted])")
    }
}

#[derive(Clone)]
pub(super) struct Settings {
    pub resource: String,
    pub issuer: String,
    pub bind: SocketAddr,
    pub public_url: Url,
    pub secret: Secret,
}

impl Settings {
    pub fn load() -> Result<Self> {
        // Only the current folder. Variables that are already set win.
        match dotenvy::from_path(".env") {
            Err(e) if !e.not_found() => return Err(e).context("Cannot read .env."),
            _ => {}
        }
        let read = |key: &str, default: &str| std::env::var(key).unwrap_or_else(|_| default.into());
        let secret = std::env::var("SHELF_MCP_SECRET").unwrap_or_default();
        Self::parse(
            &read("SHELF_MCP_URL", "http://localhost:8081/mcp"),
            &read("SHELF_MCP_BIND", "127.0.0.1:8081"),
            &read("SHELF_URL", "http://localhost:8080"),
            &secret,
        )
    }

    pub fn parse(resource: &str, bind: &str, issuer: &str, secret: &str) -> Result<Self> {
        let public_url = safe_url(resource)?;
        if public_url.path() != "/mcp" {
            bail!("SHELF_MCP_URL must end in /mcp.");
        }
        let issuer_url = safe_url(issuer)?;
        if issuer_url.path() != "/" {
            bail!("SHELF_URL must be only an origin.");
        }
        let bind: SocketAddr = bind
            .parse()
            .context("SHELF_MCP_BIND must be an IP address and port.")?;
        if public_url.scheme() == "http" && !bind.ip().is_loopback() {
            bail!("Local HTTP must bind to a loopback address.");
        }
        let secret = Secret::parse(secret)?;
        Ok(Self {
            resource: public_url.to_string(),
            issuer: issuer_url.origin().ascii_serialization(),
            bind,
            public_url,
            secret,
        })
    }

    /// Shelf gives an identity only for a connection that the Owner approved.
    pub fn accepts(&self, identity: &Identity) -> bool {
        identity.iss == self.issuer
            && identity.aud == self.resource
            && identity.expires_at > now()
            && identity.has("shelf:read")
    }

    pub fn metadata_url(&self) -> String {
        format!("{}/.well-known/oauth-protected-resource/mcp", self.origin())
    }

    pub fn origin(&self) -> String {
        self.public_url.origin().ascii_serialization()
    }

    pub fn accepts_host(&self, host: &str) -> bool {
        let Ok(url) = Url::parse(&format!("{}://{host}", self.public_url.scheme())) else {
            return false;
        };
        url.username().is_empty()
            && url.password().is_none()
            && url.path() == "/"
            && url.query().is_none()
            && url.fragment().is_none()
            && url.host_str() == self.public_url.host_str()
            && url.port_or_known_default() == self.public_url.port_or_known_default()
    }
}

fn safe_url(raw: &str) -> Result<Url> {
    let url = Url::parse(raw).context("Invalid MCP or Shelf URL.")?;
    let loopback = matches!(url.host_str(), Some("localhost" | "127.0.0.1" | "[::1]"));
    if url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
        || raw.contains('#')
        || !(url.scheme() == "https" || url.scheme() == "http" && loopback)
    {
        bail!(
            "Use HTTPS, or HTTP on a loopback host. URLs must not contain credentials, queries, or fragments."
        );
    }
    Ok(url)
}

#[derive(Clone, Deserialize, Serialize)]
pub(super) struct Identity {
    pub iss: String,
    pub sub: String,
    pub aud: String,
    pub scope: String,
    pub expires_at: i64,
}

impl Identity {
    fn has(&self, scope: &str) -> bool {
        self.scope.split_ascii_whitespace().any(|s| s == scope)
    }

    pub fn can_write(&self) -> bool {
        self.has("shelf:write")
    }
}

pub(super) struct VerifiedSession {
    pub identity: Identity,
    pub api_token: ApiToken,
}

#[derive(Deserialize)]
struct ExchangeResponse {
    iss: String,
    sub: String,
    aud: String,
    scope: String,
    expires_at: i64,
    api_token: String,
    api_expires_at: i64,
}

pub(super) fn http_client() -> Result<reqwest::Client> {
    Ok(reqwest::Client::builder()
        .timeout(Duration::from_secs(10))
        .redirect(reqwest::redirect::Policy::none())
        .retry(reqwest::retry::never())
        .build()?)
}

// Tokens are opaque. Verify online with the configured issuer on every request
// and exchange for a short-lived API credential, so revoked grants stop working
// without a local token-cache delay.
pub(super) async fn verify(
    config: &Settings,
    http: &reqwest::Client,
    token: &str,
) -> Result<Option<VerifiedSession>> {
    let mut endpoint = Url::parse(&format!("{}/oauth/session", config.issuer))?;
    endpoint
        .query_pairs_mut()
        .append_pair("resource", &config.resource);
    let mut response = http
        .post(endpoint)
        .bearer_auth(token)
        .header("X-Shelf-MCP-Secret", config.secret.as_str())
        .send()
        .await?;
    // 401 means the app's OAuth token is invalid, expired, or revoked.
    // 403 (bad MCP secret) and 5xx are server/config errors -> 503 to the app.
    let status = response.status().as_u16();
    if status == 401 {
        return Ok(None);
    }
    if status == 403 {
        bail!(
            "Shelf refused the MCP secret (HTTP 403). Check that SHELF_MCP_SECRET matches MCP_EXCHANGE_SECRET."
        );
    }
    if !response.status().is_success() {
        bail!("The authorization server returned HTTP {status}.");
    }
    let mut bytes = Vec::new();
    while let Some(chunk) = response.chunk().await? {
        if bytes.len() + chunk.len() > 8192 {
            bail!("The authorization response is too large.");
        }
        bytes.extend_from_slice(&chunk);
    }
    let exchanged: ExchangeResponse =
        serde_json::from_slice(&bytes).context("Invalid authorization response.")?;
    let identity = Identity {
        iss: exchanged.iss,
        sub: exchanged.sub,
        aud: exchanged.aud,
        scope: exchanged.scope,
        expires_at: exchanged.expires_at,
    };
    if !config.accepts(&identity)
        || exchanged.api_token.is_empty()
        || exchanged.api_expires_at <= now()
    {
        return Ok(None);
    }
    Ok(Some(VerifiedSession {
        identity,
        api_token: ApiToken::new(exchanged.api_token),
    }))
}
