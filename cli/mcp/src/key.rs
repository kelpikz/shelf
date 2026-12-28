//! The CLI key that the MCP uses for the Sites API, and the login that gets it.
//! No tool returns the key.

use std::fs;
use std::io::{ErrorKind, Write};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, MutexGuard, PoisonError};
use std::thread::sleep;
use std::time::{Duration, Instant};

use anyhow::{Context, Result, anyhow, bail};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use shelf_core::client::{Client, LoginStart, Poll, SavedKey, is_unauthorized};

const DEVICE_NAME: &str = "Shelf MCP";
/// How long one shelf_login_finish call waits for the approval.
const FINISH_WAIT: Duration = Duration::from_secs(20);

pub(super) struct Shelf {
    server: String,
    key_file: PathBuf,
    env_key: Option<String>,
    pending: Mutex<Option<LoginStart>>,
}

/// The key belongs to one server. It is never sent to a different one.
#[derive(Serialize, Deserialize)]
struct KeyFile {
    server: String,
    #[serde(flatten)]
    key: SavedKey,
}

impl Shelf {
    pub fn new(server: String, key_file: PathBuf, env_key: Option<String>) -> Self {
        Self {
            server,
            key_file,
            env_key,
            pending: Mutex::new(None),
        }
    }

    /// Call after Settings::load, which reads .env.
    pub fn load(server: String) -> Self {
        let key_file = std::env::var_os("SHELF_MCP_KEY_FILE")
            .filter(|f| !f.is_empty())
            .map_or_else(|| ".shelf-mcp-key.json".into(), PathBuf::from);
        let env_key = std::env::var("SHELF_KEY").ok().filter(|k| !k.is_empty());
        Self::new(server, key_file, env_key)
    }

    pub fn client(&self) -> Result<Client> {
        Client::new(&self.server)
    }

    /// The API client and the key, for a tool that needs a login.
    pub fn connect(&self) -> Result<(Client, String)> {
        let key = self
            .key()?
            .context("The MCP is not logged in to Shelf. Call shelf_login first.")?;
        Ok((self.client()?, key))
    }

    /// SHELF_KEY, or the saved key. The same order as in the CLI.
    pub fn key(&self) -> Result<Option<String>> {
        match &self.env_key {
            Some(key) => Ok(Some(key.clone())),
            None => Ok(self.saved()?.map(|k| k.key)),
        }
    }

    pub fn status(&self) -> Result<Value> {
        let mut status = json!({
            "server": self.server,
            "logged_in": false,
            "key_from_env": self.env_key.is_some(),
        });
        let Some(key) = self.key()? else {
            return Ok(status);
        };
        match self.client()?.key_info(&key) {
            Ok(info) => {
                status["logged_in"] = json!(true);
                status["device_name"] = json!(info.device_name);
                status["key_expires_at"] = json!(info.expires_at);
            }
            Err(e) if is_unauthorized(&e) => {
                status["message"] = json!("The key was cancelled, or it ended. Call shelf_login.");
            }
            Err(e) => return Err(e.context("Could not check the key.")),
        }
        Ok(status)
    }

    pub fn login(&self) -> Result<Value> {
        if self.env_key.is_some() {
            bail!(
                "SHELF_KEY is set on the MCP server. Remove it there before you use shelf_login."
            );
        }
        let client = self.client()?;
        let mut pending = self.pending();
        // An open login keeps its code, so that a repeated call does not break it.
        if let Some(start) = pending.as_ref() {
            let mut poll = client.poll(&start.device_code)?;
            if matches!(poll, Poll::SlowDown) {
                // Polled a moment ago: this answer hides a denial or an approval.
                sleep(Duration::from_secs(start.interval + 1));
                poll = client.poll(&start.device_code)?;
            }
            match poll {
                Poll::Approved(key) => {
                    *pending = None;
                    return self.store(&client, &key);
                }
                Poll::Denied | Poll::Expired => *pending = None,
                Poll::SlowDown | Poll::Wait => {}
            }
        }
        let start = match pending.as_ref() {
            Some(start) => start,
            None => pending.insert(client.start_login(DEVICE_NAME)?),
        };
        Ok(json!({
            "status": "waiting_for_owner",
            "verification_uri": start.verification_uri,
            "user_code": start.user_code,
            "next": "Show the Owner the address and the code. After the Owner approves, call shelf_login_finish.",
        }))
    }

    pub fn login_finish(&self) -> Result<Value> {
        // Hold the lock: the server gives the key only once.
        let mut pending = self.pending();
        let Some(start) = pending.as_ref() else {
            bail!("No login is open. Call shelf_login first.");
        };
        let client = self.client()?;
        let mut pause = Duration::from_secs(start.interval.max(1));
        let end = Instant::now() + FINISH_WAIT;
        let key = loop {
            match client.poll(&start.device_code)? {
                Poll::Approved(key) => break key,
                Poll::Denied => {
                    *pending = None;
                    bail!("The Owner denied the login.");
                }
                Poll::Expired => {
                    *pending = None;
                    bail!("The login ended before an approval. Call shelf_login again.");
                }
                Poll::SlowDown => pause += Duration::from_secs(1),
                Poll::Wait => {}
            }
            if Instant::now() + pause > end {
                return Ok(json!({
                    "status": "waiting_for_owner",
                    "next": "The Owner did not approve yet. Call shelf_login_finish again after the approval.",
                }));
            }
            sleep(pause);
        };
        *pending = None;
        self.store(&client, &key)
    }

    /// Saves a new key and cancels the one that it replaces.
    fn store(&self, client: &Client, key: &SavedKey) -> Result<Value> {
        let old = self.saved().ok().flatten();
        if let Err(e) = self.save(key) {
            // The CLI shows the key in this case. Here the AI app would see it, so cancel it.
            let _ = client.logout(&key.key);
            return Err(e.context("Could not save the key. The new key is cancelled."));
        }
        if let Some(old) = old {
            let _ = client.logout(&old.key);
        }
        Ok(json!({
            "status": "logged_in",
            "server": self.server,
            "device_name": key.device_name,
            "key_expires_at": key.expires_at,
        }))
    }

    pub fn logout(&self) -> Result<Value> {
        // Hold the lock: a login cannot save a new key during the logout.
        let mut pending = self.pending();
        *pending = None;
        let Some(key) = self.key()? else {
            return Ok(json!({"logged_in": false, "message": "The MCP was not logged in."}));
        };
        match self.client()?.logout(&key) {
            Err(e) if !is_unauthorized(&e) => {
                return Err(e.context("Could not cancel the key on the server. The MCP keeps it."));
            }
            _ => {}
        }
        if self.env_key.is_some() {
            return Ok(json!({
                "logged_in": false,
                "message": "The key is cancelled. Remove SHELF_KEY from the MCP server.",
            }));
        }
        remove(&self.key_file).context("The key is cancelled, but its file remains.")?;
        Ok(json!({"logged_in": false, "message": "The key is cancelled."}))
    }

    fn pending(&self) -> MutexGuard<'_, Option<LoginStart>> {
        self.pending.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn saved(&self) -> Result<Option<SavedKey>> {
        let bytes = match fs::read(&self.key_file) {
            Err(e) if e.kind() == ErrorKind::NotFound => return Ok(None),
            result => result.context("Cannot read the key file of the MCP.")?,
        };
        // Do not add the parse error: it can quote the file.
        let file: KeyFile = serde_json::from_slice(&bytes).map_err(|_| {
            anyhow!("The key file of the MCP is not valid. Call shelf_login to replace it.")
        })?;
        Ok((file.server == self.server).then_some(file.key))
    }

    fn save(&self, key: &SavedKey) -> Result<()> {
        let text = serde_json::to_vec(&json!({
            "server": self.server,
            "key": key.key,
            "device_name": key.device_name,
            "expires_at": key.expires_at,
        }))?;
        // Write next to it, then rename: a crash leaves the old file or the new one.
        let mut new = self.key_file.clone().into_os_string();
        new.push(".new");
        let new = PathBuf::from(new);
        let saved = write_private(&new, &text).and_then(|()| fs::rename(&new, &self.key_file));
        if saved.is_err() {
            let _ = remove(&new);
        }
        Ok(saved?)
    }
}

/// Only the user of the MCP process can read the file (on Unix).
fn write_private(path: &Path, text: &[u8]) -> std::io::Result<()> {
    remove(path)?;
    let mut options = fs::OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let mut file = options.open(path)?;
    file.write_all(text)?;
    file.sync_all()
}

/// No error if the file does not exist.
fn remove(path: &Path) -> std::io::Result<()> {
    match fs::remove_file(path) {
        Err(e) if e.kind() != ErrorKind::NotFound => Err(e),
        _ => Ok(()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const SERVER: &str = "https://shelf.example";

    fn shelf(file: &str, env_key: Option<&str>) -> (tempfile::TempDir, Shelf) {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("key.json");
        fs::write(&path, file).unwrap();
        (
            dir,
            Shelf::new(SERVER.into(), path, env_key.map(Into::into)),
        )
    }

    #[test]
    fn a_saved_key_is_only_for_its_server() {
        let (_dir, mut shelf) = shelf("", None);
        let key = SavedKey {
            key: "secret".into(),
            device_name: "d".into(),
            expires_at: 1,
        };
        shelf.save(&key).unwrap();
        assert_eq!(shelf.key().unwrap().as_deref(), Some("secret"));
        shelf.server = "https://other.example".into();
        assert_eq!(shelf.key().unwrap(), None);
    }

    #[test]
    fn a_broken_key_file_is_not_quoted() {
        let (_dir, shelf) = shelf("{\"server\": \"s\", \"key\": secret}", None);
        let error = format!("{:#}", shelf.key().unwrap_err());
        assert!(error.contains("not valid") && !error.contains("secret"));
    }

    #[test]
    fn shelf_key_comes_first_and_stops_a_login() {
        let (_dir, shelf) = shelf("", Some("from-env"));
        assert_eq!(shelf.key().unwrap().as_deref(), Some("from-env"));
        assert!(
            shelf
                .login()
                .unwrap_err()
                .to_string()
                .contains("SHELF_KEY is set")
        );
    }
}
