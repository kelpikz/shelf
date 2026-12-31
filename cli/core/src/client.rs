//! One function for each API request. Every error has the
//! shape {"error": {"code": "...", "message": "..."}}.

use std::fmt;
use std::io::{BufReader, Read};
use std::time::Duration;

use anyhow::{Context, Result, bail};
use reqwest::blocking::Response;
use reqwest::{Method, Url};
use serde::{Deserialize, Serialize};
use serde_json::json;

use crate::checks::{Limits, validate_relative_name};

#[derive(Debug, Deserialize, Serialize)]
pub struct FileEntry {
    pub name: String,
    pub size: u64,
}

#[derive(Debug, Deserialize, Serialize)]
pub struct FileList {
    #[serde(skip)] // The HTTP header, never a field in the tool result.
    pub etag: String,
    pub site: Site,
    pub files: Vec<FileEntry>,
    pub total: usize,
    #[serde(default)]
    pub next_cursor: Option<String>,
}

#[derive(Debug)]
pub struct ArchiveStream {
    pub kind: SiteKind,
    pub etag: String,
    pub reader: Response,
}

#[derive(Debug)]
pub struct FileStream {
    pub kind: SiteKind,
    pub etag: String,
    pub size: u64,
    pub reader: Response,
}

pub struct Client {
    base: String,
    http: reqwest::blocking::Client,
}

#[derive(Deserialize)]
pub struct LoginStart {
    pub device_code: String,
    pub user_code: String,
    pub verification_uri: String,
    pub interval: u64, // seconds between polls
}

/// A key from an approved login, as saved in the key store.
#[derive(Serialize, Deserialize)]
pub struct SavedKey {
    pub key: String,
    #[serde(default)] // keys saved before device names
    pub device_name: String,
    pub expires_at: i64, // Unix seconds
}

/// What the server knows about a key.
#[derive(Deserialize)]
pub struct KeyInfo {
    pub device_name: String,
    pub expires_at: i64, // Unix seconds
}

#[derive(Deserialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub enum Poll {
    Wait,
    SlowDown,
    Denied,
    Expired,
    Approved(SavedKey),
}

#[derive(Deserialize)]
struct ErrorBody {
    error: ApiError,
}

#[derive(Debug, Deserialize)]
pub struct ApiError {
    #[serde(skip)] // from the HTTP status line, not the body
    pub status: u16,
    #[serde(default)]
    pub code: String,
    pub message: String,
}

#[derive(Debug, Clone, Copy, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum SiteKind {
    File,
    Folder,
}

impl SiteKind {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::File => "file",
            Self::Folder => "folder",
        }
    }
}

#[derive(Debug, Clone, Copy, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum Visibility {
    Public,
    Private,
    Unlisted,
}

/// The settings to change. A None field stays the same and is not sent.
#[derive(Clone, Default, Serialize)]
pub struct SiteChange {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub visibility: Option<Visibility>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub archived: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
}

impl SiteChange {
    pub fn visibility(value: Visibility) -> Self {
        Self {
            visibility: Some(value),
            ..Self::default()
        }
    }

    pub fn archived(value: bool) -> Self {
        Self {
            archived: Some(value),
            ..Self::default()
        }
    }

    /// The server trims the text; trim it here too, so the reply matches.
    pub fn info(name: Option<String>, description: Option<String>) -> Self {
        Self {
            name: name.map(|s| s.trim().to_string()),
            description: description.map(|s| s.trim().to_string()),
            ..Self::default()
        }
    }

    fn matches(&self, site: &Site) -> bool {
        self.visibility.is_none_or(|v| site.visibility == v)
            && self.archived.is_none_or(|v| site.archived == v)
            && self.name.as_ref().is_none_or(|v| &site.name == v)
            && self
                .description
                .as_ref()
                .is_none_or(|v| &site.description == v)
    }
}

impl Visibility {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Public => "public",
            Self::Private => "private",
            Self::Unlisted => "unlisted",
        }
    }
}

#[derive(Debug, Deserialize, Serialize)]
pub struct Site {
    pub path: String,
    pub kind: SiteKind,
    pub file: String,
    pub visibility: Visibility,
    pub archived: bool,
    pub updated_at: i64,
    pub url: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub description: String,
}

/// The reply to put_file.
#[derive(Debug, Deserialize)]
pub struct PutFileResult {
    pub site: Site,
    pub replaced: bool,
}

impl Site {
    /// The URL of one file in a folder Site, percent-encoded.
    pub fn file_url(&self, name: &str) -> Result<String> {
        let mut url = Url::parse(&self.url).context("The Site URL is not valid.")?;
        url.path_segments_mut()
            .map_err(|_| anyhow::anyhow!("The Site URL is not valid."))?
            .pop_if_empty()
            .extend(name.split('/'));
        Ok(url.into())
    }

    fn validate(&self, path: &str) -> Result<()> {
        validate_path(path)?;
        let url = Url::parse(&self.url).context("The Site URL is not valid.")?;
        let expected = match self.kind {
            SiteKind::File => format!("/{path}"),
            SiteKind::Folder => format!("/{path}/"),
        };
        if self.path != path
            || self.updated_at < 0
            || url.path() != expected
            || !matches!(url.scheme(), "http" | "https")
            || url.host_str().is_none()
            || !url.username().is_empty()
            || url.password().is_some()
            || url.query().is_some()
            || url.fragment().is_some()
            || (self.kind == SiteKind::File && (self.file.is_empty() || self.file.contains('/')))
            || (self.kind == SiteKind::Folder && !self.file.is_empty())
        {
            bail!("The server returned an unexpected Site.");
        }
        Ok(())
    }
}

#[derive(Deserialize)]
struct PathCheck {
    taken: bool,
    site: Option<Site>,
}

impl fmt::Display for ApiError {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for ApiError {}

impl Client {
    pub fn new(base: &str) -> Result<Self> {
        let http = reqwest::blocking::Client::builder()
            .user_agent(concat!("shelf-cli/", env!("CARGO_PKG_VERSION")))
            .timeout(Duration::from_secs(30))
            .redirect(reqwest::redirect::Policy::none())
            .retry(reqwest::retry::never())
            .build()?;
        Ok(Self {
            base: base.to_string(),
            http,
        })
    }

    pub fn start_login(&self, device_name: &str) -> Result<LoginStart> {
        Ok(self
            .send(
                Method::POST,
                "/cli/login",
                None,
                Some(json!({ "device_name": device_name })),
            )?
            .json()?)
    }

    pub fn poll(&self, device_code: &str) -> Result<Poll> {
        Ok(self
            .send(
                Method::POST,
                "/cli/login/poll",
                None,
                Some(json!({ "device_code": device_code })),
            )?
            .json()?)
    }

    pub fn logout(&self, key: &str) -> Result<()> {
        self.send(Method::POST, "/cli/logout", Some(key), None)?;
        Ok(())
    }

    /// Asks the server about the key. A cancelled or ended key gives 401.
    pub fn key_info(&self, key: &str) -> Result<KeyInfo> {
        Ok(self
            .send(Method::GET, "/cli/key", Some(key), None)?
            .json()?)
    }

    /// Renames the key on the server.
    pub fn set_device_name(&self, key: &str, name: &str) -> Result<KeyInfo> {
        Ok(self
            .send(
                Method::PATCH,
                "/cli/key",
                Some(key),
                Some(json!({ "device_name": name })),
            )?
            .json()?)
    }

    /// The server's upload limits.
    pub fn limits(&self, key: &str) -> Result<Limits> {
        let response = self.send(Method::GET, "/limits", Some(key), None)?;
        let limits: Limits = serde_json::from_reader(BufReader::new(response.take(64 << 10)))
            .context("The limits response is not valid.")?;
        if limits.bytes == 0
            || limits.entries == 0
            || limits.packed == 0
            || limits.timeout_secs == 0
        {
            bail!("The limits response is not valid.");
        }
        Ok(limits)
    }

    fn site_url(&self, path: &str) -> Result<Url> {
        validate_path(path)?;
        let mut url = Url::parse(&format!("{}/api/v1/sites/", self.base))?;
        url.path_segments_mut()
            .map_err(|_| anyhow::anyhow!("The server URL is not valid."))?
            .pop_if_empty()
            .push(path);
        Ok(url)
    }

    pub fn check_path(&self, key: &str, path: &str) -> Result<Option<Site>> {
        let resp = self
            .http
            .get(self.site_url(path)?)
            .bearer_auth(key)
            .send()
            .context("Could not check the Site path.")?;
        let check: PathCheck = checked_response(resp)?
            .json()
            .context("The path-check response is not valid.")?;
        if check.taken != check.site.is_some() {
            bail!("The path-check response is not valid.");
        }
        if let Some(site) = &check.site {
            site.validate(path)?;
        }
        Ok(check.site)
    }

    pub fn list_sites(&self, key: &str, all: bool) -> Result<Vec<Site>> {
        let path = if all { "/sites?all=true" } else { "/sites" };
        let sites: Vec<Site> = self.send(Method::GET, path, Some(key), None)?.json()?;
        for site in &sites {
            site.validate(&site.path)?;
        }
        Ok(sites)
    }

    fn files_url(&self, path: &str, route: &str, folder: Option<&str>) -> Result<Url> {
        let mut url = self.site_url(path)?;
        url.path_segments_mut().unwrap().push(route);
        if let Some(folder) = folder {
            validate_relative_name(folder)?;
            url.query_pairs_mut().append_pair("folder", folder);
        }
        Ok(url)
    }

    pub fn list_files(
        &self,
        key: &str,
        path: &str,
        folder: Option<&str>,
        cursor: Option<&str>,
        limit: Option<usize>,
    ) -> Result<FileList> {
        let mut url = self.files_url(path, "files", folder)?;
        if let Some(cursor) = cursor {
            validate_relative_name(cursor)?;
            url.query_pairs_mut().append_pair("cursor", cursor);
        }
        if let Some(n) = limit {
            if !(1..=1000).contains(&n) {
                bail!("Use a limit from 1 to 1000.");
            }
            url.query_pairs_mut().append_pair("limit", &n.to_string());
        }
        let response = checked_response(self.http.get(url).bearer_auth(key).send()?)?;
        if response.status() != 200 {
            bail!("The server did not return a file list.");
        }
        let etag = site_etag(&response)?;
        // Allow for 1000 names of 1024 bytes and JSON escapes per page.
        let mut page: FileList = serde_json::from_reader(BufReader::new(response.take(8 << 20)))
            .context("The file list is not valid.")?;
        page.etag = etag;
        page.site.validate(path)?;
        if page.site.kind == SiteKind::File {
            validate_relative_name(&page.site.file)?;
        }
        let prefix = folder.map(|f| format!("{f}/")).unwrap_or_default();
        let mut previous = cursor;
        for file in &page.files {
            validate_relative_name(&file.name)?;
            if !file.name.starts_with(&prefix)
                || previous.is_some_and(|p| p >= file.name.as_str())
                || (page.site.kind == SiteKind::File && file.name != page.site.file)
            {
                bail!("The server returned an unexpected file name.");
            }
            previous = Some(&file.name);
        }
        page.next_cursor = page.next_cursor.filter(|s| !s.is_empty());
        if limit.is_some_and(|limit| page.files.len() > limit)
            || page.files.len() > page.total
            || page
                .next_cursor
                .as_ref()
                .is_some_and(|s| Some(s) != page.files.last().map(|f| &f.name))
        {
            bail!("The server returned an invalid file list.");
        }
        Ok(page)
    }

    pub fn fetch_archive(
        &self,
        key: &str,
        path: &str,
        folder: Option<&str>,
        timeout: Duration,
    ) -> Result<ArchiveStream> {
        let url = self.files_url(path, "archive", folder)?;
        self.download(key, url, timeout, "application/gzip")
    }

    pub fn fetch_file(
        &self,
        key: &str,
        path: &str,
        name: &str,
        timeout: Duration,
    ) -> Result<FileStream> {
        validate_relative_name(name)?;
        let mut url = self.files_url(path, "files", None)?;
        url.path_segments_mut().unwrap().extend(name.split('/'));
        let ArchiveStream { kind, etag, reader } =
            self.download(key, url, timeout, "application/octet-stream")?;
        let size = reader
            .headers()
            .get("Content-Length")
            .context("Missing file size.")?
            .to_str()?
            .parse()?;
        Ok(FileStream {
            kind,
            etag,
            size,
            reader,
        })
    }

    fn download(
        &self,
        key: &str,
        url: Url,
        timeout: Duration,
        mime: &str,
    ) -> Result<ArchiveStream> {
        let reader = checked_response(
            self.http
                .get(url)
                .bearer_auth(key)
                .timeout(timeout)
                .send()?,
        )?;
        let headers = reader.headers();
        if reader.status() != 200
            || headers.get("Content-Type").is_none_or(|v| v != mime)
            || headers.contains_key("Content-Encoding")
        {
            bail!("The server returned an unexpected download.");
        }
        let kind = match headers
            .get("X-Shelf-Site-Kind")
            .and_then(|v| v.to_str().ok())
        {
            Some("file") => SiteKind::File,
            Some("folder") => SiteKind::Folder,
            _ => bail!("The server did not give a valid Site kind."),
        };
        let etag = site_etag(&reader)?;
        Ok(ArchiveStream { kind, etag, reader })
    }

    pub fn change_site(&self, key: &str, path: &str, change: SiteChange) -> Result<Site> {
        let response = self
            .http
            .patch(self.site_url(path)?)
            .bearer_auth(key)
            .json(&change)
            .send()
            .context(UNKNOWN_CHANGE)?;
        let response = checked_write_response(response, 200, UNKNOWN_CHANGE)?;
        let site: Site = response.json().context(UNKNOWN_CHANGE)?;
        site.validate(path).context(UNKNOWN_CHANGE)?;
        if !change.matches(&site) {
            bail!(UNKNOWN_CHANGE);
        }
        Ok(site)
    }

    pub fn delete_site(&self, key: &str, path: &str) -> Result<()> {
        let response = self
            .http
            .delete(self.site_url(path)?)
            .bearer_auth(key)
            .send()
            .context(UNKNOWN_CHANGE)?;
        checked_write_response(response, 204, UNKNOWN_CHANGE)?;
        Ok(())
    }

    /// timeout_secs is the server's upload timeout. The CLI waits 60 s more,
    /// so the server's own timeout reply can still arrive.
    pub fn upload(
        &self,
        key: &str,
        path: &str,
        kind: SiteKind,
        archive: Vec<u8>,
        timeout_secs: u64,
        replace: bool,
    ) -> Result<Site> {
        let mut url = self.site_url(path)?;
        url.query_pairs_mut().append_pair("kind", kind.as_str());
        let mut req = self.http.put(url);
        if !replace {
            // The server refuses if a Site appeared after check_path.
            req = req.header("If-None-Match", "*");
        }
        let resp = req
            .bearer_auth(key)
            .header("Content-Type", "application/gzip")
            .timeout(Duration::from_secs(timeout_secs.saturating_add(60)))
            .body(archive)
            .send()
            .context(UNKNOWN_UPLOAD)?;
        let resp = checked_write_response(resp, 200, UNKNOWN_UPLOAD)?;
        let site: Site = resp.json().context(UNKNOWN_UPLOAD)?;
        site.validate(path).context(UNKNOWN_UPLOAD)?;
        if site.kind != kind {
            bail!(UNKNOWN_UPLOAD);
        }
        Ok(site)
    }

    /// Adds one file to a folder Site. Without replace, the server refuses
    /// with file_exists if the file is there. timeout_secs is as in upload.
    pub fn put_file(
        &self,
        key: &str,
        path: &str,
        name: &str,
        data: Vec<u8>,
        timeout_secs: u64,
        replace: bool,
    ) -> Result<PutFileResult> {
        validate_relative_name(name)?;
        let mut url = self.files_url(path, "files", None)?;
        url.path_segments_mut().unwrap().extend(name.split('/'));
        let mut req = self.http.put(url);
        if !replace {
            req = req.header("If-None-Match", "*");
        }
        let resp = req
            .bearer_auth(key)
            .header("Content-Type", "application/octet-stream")
            .timeout(Duration::from_secs(timeout_secs.saturating_add(60)))
            .body(data)
            .send()
            .context(UNKNOWN_UPLOAD)?;
        let resp = checked_write_response(resp, 200, UNKNOWN_UPLOAD)?;
        let result: PutFileResult = resp.json().context(UNKNOWN_UPLOAD)?;
        result.site.validate(path).context(UNKNOWN_UPLOAD)?;
        if result.site.kind != SiteKind::Folder {
            bail!(UNKNOWN_UPLOAD);
        }
        Ok(result)
    }

    fn send(
        &self,
        method: Method,
        path: &str,
        key: Option<&str>,
        body: Option<serde_json::Value>,
    ) -> Result<Response> {
        let mut req = self
            .http
            .request(method, format!("{}/api/v1{path}", self.base));
        if let Some(body) = body {
            req = req.json(&body);
        }
        if let Some(key) = key {
            req = req.bearer_auth(key);
        }
        let resp = req
            .send()
            .with_context(|| format!("Could not reach {}", self.base))?;
        checked_response(resp)
    }
}

const UNKNOWN_UPLOAD: &str = "The upload result is unknown. The Site may already have changed. Check it before trying again. The upload was not repeated.";
const UNKNOWN_CHANGE: &str = "The result is unknown. The Site may already have changed. Check it before trying again. The request was not repeated.";

fn checked_write_response(
    resp: Response,
    expected: u16,
    unknown: &'static str,
) -> Result<Response> {
    let resp = checked_response(resp).map_err(|err| {
        let refused = err.downcast_ref::<ApiError>().is_some_and(|e| {
            (400..500).contains(&e.status) && e.status != 408
                || (e.status == 503 && e.code == "upload_busy")
                || (e.status == 507 && e.code == "storage_full")
        });
        if refused { err } else { err.context(unknown) }
    })?;
    if resp.status().as_u16() != expected {
        bail!(unknown);
    }
    Ok(resp)
}

fn validate_path(path: &str) -> Result<()> {
    if path.is_empty()
        || path.len() > 64
        || path.starts_with('-')
        || !path
            .bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'-')
    {
        bail!(
            "A Site path has 1 to 64 lower case letters, digits, and '-', and does not start with '-'."
        );
    }
    Ok(())
}

fn site_etag(response: &Response) -> Result<String> {
    Ok(response
        .headers()
        .get("ETag")
        .filter(|v| !v.is_empty())
        .context("Missing Site ETag.")?
        .to_str()?
        .to_owned())
}

fn checked_response(resp: Response) -> Result<Response> {
    let status = resp.status();
    if status.is_success() {
        return Ok(resp);
    }
    let mut err =
        serde_json::from_reader::<_, ErrorBody>(std::io::BufReader::new(resp.take(64 << 10)))
            .map(|b| b.error)
            .unwrap_or_else(|_| ApiError {
                status: 0,
                code: String::new(),
                message: format!("The server answered with HTTP {}.", status.as_u16()),
            });
    err.status = status.as_u16();
    Err(err.into())
}

/// True if the server refused the key: it was cancelled, or it ended.
pub fn is_unauthorized(err: &anyhow::Error) -> bool {
    err.downcast_ref::<ApiError>()
        .is_some_and(|e| e.status == 401)
}

/// True if the server answered with this HTTP status and this error code. The
/// code alone is not enough: after a 5xx or a 408, a write result is unknown.
pub fn is_api_error(err: &anyhow::Error, status: u16, code: &str) -> bool {
    err.downcast_ref::<ApiError>()
        .is_some_and(|e| e.status == status && e.code == code)
}

/// True if the server refused the request because the connection lacks scope.
pub fn is_insufficient_scope(err: &anyhow::Error) -> bool {
    err.downcast_ref::<ApiError>()
        .is_some_and(|e| e.status == 403 && e.code == "insufficient_scope")
}

#[cfg(test)]
mod tests {
    use super::{Poll, SavedKey};

    #[test]
    fn approved_poll_has_the_device_name() {
        let poll: Poll = serde_json::from_str(
            r#"{"status":"approved","key":"shelf_x","device_name":"Work laptop","expires_at":1}"#,
        )
        .unwrap();
        assert!(matches!(poll, Poll::Approved(k) if k.device_name == "Work laptop"));
    }

    #[test]
    fn a_key_saved_before_device_names_still_loads() {
        let key: SavedKey = serde_json::from_str(r#"{"key":"shelf_x","expires_at":1}"#).unwrap();
        assert_eq!(key.device_name, "");
    }
}
