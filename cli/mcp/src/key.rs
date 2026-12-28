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
/// The server drops a login after 10 minutes. Start a new one a little earlier.
const LOGIN_TTL: Duration = Duration::from_secs(9 * 60);
/// How long one shelf_login_finish call waits for the approval.
const FINISH_WAIT: Duration = Duration::from_secs(20);

pub(super) struct Shelf {
    server: String,
    key_file: PathBuf,
    env_key: Option<String>,
    pending: Mutex<Option<(LoginStart, Instant)>>,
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
        let mut pending = self.pending();
        if pending
            .as_ref()
            .is_none_or(|(_, started)| started.elapsed() > LOGIN_TTL)
        {
            *pending = Some((self.client()?.start_login(DEVICE_NAME)?, Instant::now()));
        }
        let (start, _) = pending.as_ref().expect("set above");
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
        let Some((start, _)) = pending.as_ref() else {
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

        let old = self.saved().ok().flatten();
        if let Err(e) = self.save(&key) {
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
        *self.pending() = None;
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
        fs::remove_file(&self.key_file).context("The key is cancelled, but its file remains.")?;
        Ok(json!({"logged_in": false, "message": "The key is cancelled."}))
    }

    fn pending(&self) -> MutexGuard<'_, Option<(LoginStart, Instant)>> {
        self.pending.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn saved(&self) -> Result<Option<SavedKey>> {
        let bytes = match fs::read(&self.key_file) {
            Err(e) if e.kind() == ErrorKind::NotFound => return Ok(None),
            result => result.context("Cannot read the key file of the MCP.")?,
        };
        // Do not add the parse error: it can quote the file.
        let file: KeyFile = serde_json::from_slice(&bytes)
            .map_err(|_| anyhow!("The key file of the MCP is not valid. Delete it."))?;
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
        let new = self.key_file.with_extension("new");
        write_private(&new, &text)?;
        fs::rename(&new, &self.key_file)?;
        Ok(())
    }
}

/// Only the user of the MCP process can read the file (on Unix).
fn write_private(path: &Path, text: &[u8]) -> std::io::Result<()> {
    match fs::remove_file(path) {
        Err(e) if e.kind() != ErrorKind::NotFound => return Err(e),
        _ => {}
    }
    let mut options = fs::OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let mut file = options.open(path)?;
    file.write_all(text)?;
    file.sync_all()
}
