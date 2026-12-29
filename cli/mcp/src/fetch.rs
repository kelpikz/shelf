//! The MCP keeps downloads in memory. Only the CLI writes them to disk.

use std::io::{self, Read, Write};

use anyhow::{Context, Result, ensure};
use base64::{Engine, prelude::BASE64_STANDARD};
use rmcp::{
    model::CallToolResult,
    schemars::{self, JsonSchema},
};
use serde::Deserialize;
use serde_json::{Value, json};
use shelf_core::unpack;

use crate::key::Shelf;

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
pub(super) struct FilesArgs {
    /// The Site path.
    path: String,
    /// A folder inside the Site, for example "data/2026".
    folder: Option<String>,
    /// The last name on the previous page.
    cursor: Option<String>,
    /// Files per page, from 1 to 500. The default is 50.
    limit: Option<usize>,
}

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
pub(super) struct FetchArgs {
    /// The Site path. Leave out folder and file to get the whole Site.
    path: String,
    /// One folder inside the Site. Do not set file.
    folder: Option<String>,
    /// One file inside the Site, for example "data/notes.txt". Do not set folder.
    file: Option<String>,
    /// Include binary files as base64. The default is false.
    #[serde(default)]
    include_binary: bool,
}

pub(super) fn list(shelf: &Shelf, args: FilesArgs) -> Result<Value> {
    let limit = args.limit.unwrap_or(50);
    ensure!((1..=500).contains(&limit), "Use a limit from 1 to 500.");
    let (client, key) = shelf.connect()?;
    let list = client.list_files(
        &key,
        &args.path,
        args.folder.as_deref(),
        args.cursor.as_deref(),
        Some(limit),
    )?;
    Ok(serde_json::to_value(list)?)
}

pub(super) struct Budget {
    pub source: u64,
    pub json: usize,
}

pub(super) const BUDGET: Budget = Budget {
    source: 4 << 20,
    json: 8 << 20,
};

const TOO_LARGE: &str = "The download is too large for this tool. Call shelf_list_files. Fetch a smaller folder or a specific file with shelf_fetch. For large downloads, ask the Owner to use shelf fetch in the CLI.";

pub(super) fn download(
    shelf: &Shelf,
    args: FetchArgs,
    mut budget: Budget,
) -> Result<CallToolResult> {
    ensure!(
        args.folder.is_none() || args.file.is_none(),
        "Set folder or file, not both."
    );
    let (client, key) = shelf.connect()?;
    let limits = client.limits(&key)?;
    let timeout = limits.download_timeout();

    let mut result = json!({"path":args.path,"files":[],"omitted":[],"complete":true});
    let empty = CallToolResult::structured(result.clone());
    budget.charge(serde_json::to_vec(&empty)?.len())?;

    let mut add = |name: &str, size: u64, reader: &mut dyn Read| -> Result<()> {
        let (field, item) = if let Some((encoding, content)) =
            read_content(reader, size, args.include_binary, budget.source)?
        {
            budget.source -= size;
            let mut item = json!({"name":name,"size":size,"encoding":encoding});
            item["content"] = Value::String(content);
            ("files", item)
        } else {
            if result["complete"] == true {
                budget.charge(2)?; // "false" is one byte longer in each copy
                result["complete"] = Value::Bool(false);
            }
            (
                "omitted",
                json!({"name":name,"size":size,"reason":"binary"}),
            )
        };
        let items = result[field].as_array_mut().unwrap();
        if !items.is_empty() {
            budget.charge(2)?; // comma in both copies
        }
        serde_json::to_writer(&mut budget, &item).map_err(|_| anyhow::anyhow!(TOO_LARGE))?;
        items.push(item);
        Ok(())
    };
    if let Some(name) = args.file {
        let mut file = client.fetch_file(&key, &args.path, &name, timeout)?;
        ensure!(file.size <= limits.bytes, TOO_LARGE);
        add(&name, file.size, &mut file.reader)?;
    } else {
        let folder = args.folder.as_deref();
        let archive = client.fetch_archive(&key, &args.path, folder, timeout)?;
        unpack::visit(
            archive.reader,
            limits,
            archive.kind,
            folder,
            unpack::Destination::Memory,
            |entry, body| add(entry.name, entry.size, body),
        )?;
    }
    Ok(CallToolResult::structured(result))
}

/// Only returned bytes use the content budget. The archive limits still
/// apply to every byte, including the files we discard.
fn read_content(
    reader: &mut dyn Read,
    size: u64,
    include_binary: bool,
    remaining: u64,
) -> Result<Option<(&'static str, String)>> {
    let prefix = if include_binary { 0 } else { size.min(8192) };
    let mut bytes = vec![0; prefix as usize];
    reader.read_exact(&mut bytes)?;
    // A partial UTF-8 character at the end may continue in the next block.
    let binary = bytes.contains(&0)
        || std::str::from_utf8(&bytes).is_err_and(|e| e.error_len().is_some() || prefix == size);
    if binary {
        let rest = size - prefix;
        ensure!(
            io::copy(&mut reader.take(rest), &mut io::sink())? == rest,
            "The file is incomplete."
        );
        return Ok(None);
    }
    ensure!(size <= remaining, TOO_LARGE);
    bytes.resize(usize::try_from(size)?, 0);
    reader.read_exact(&mut bytes[prefix as usize..])?;
    if !bytes.contains(&0)
        && let Ok(text) = std::str::from_utf8(&bytes)
    {
        return Ok(Some(("text", text.to_owned())));
    }
    Ok(include_binary.then(|| ("base64", BASE64_STANDARD.encode(bytes))))
}

impl Budget {
    fn charge(&mut self, n: usize) -> Result<()> {
        self.json = self.json.checked_sub(n).context(TOO_LARGE)?;
        Ok(())
    }
}

/// rmcp sends compact JSON twice. In the text copy, each quote and backslash
/// takes one more byte. Count each item once without buffering a second copy.
impl Write for Budget {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        let extra = buf.iter().filter(|&&b| matches!(b, b'"' | b'\\')).count();
        self.charge(2 * buf.len() + extra)
            .map_err(io::Error::other)?;
        Ok(buf.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}
