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

use crate::Shelf;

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

pub(super) fn list(shelf: &Shelf, token: &str, args: FilesArgs) -> Result<Value> {
    let limit = args.limit.unwrap_or(50);
    ensure!((1..=500).contains(&limit), "Use a limit from 1 to 500.");
    let client = shelf.client()?;
    let list = client.list_files(
        token,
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
    token: &str,
    args: FetchArgs,
    mut budget: Budget,
) -> Result<CallToolResult> {
    ensure!(
        args.folder.is_none() || args.file.is_none(),
        "Set folder or file, not both."
    );
    let client = shelf.client()?;
    let limits = client.limits(token)?;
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
        let mut file = client.fetch_file(token, &args.path, &name, timeout)?;
        ensure!(file.size <= limits.bytes, TOO_LARGE);
        add(&name, file.size, &mut file.reader)?;
    } else {
        let folder = args.folder.as_deref();
        let archive = client.fetch_archive(token, &args.path, folder, timeout)?;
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
    if include_binary {
        ensure!(size <= remaining, TOO_LARGE);
        let mut bytes = vec![0; usize::try_from(size)?];
        reader.read_exact(&mut bytes)?;
        return Ok(Some(match String::from_utf8(bytes) {
            Ok(text) if !text.contains('\0') => ("text", text),
            Ok(text) => ("base64", BASE64_STANDARD.encode(text)),
            Err(e) => ("base64", BASE64_STANDARD.encode(e.as_bytes())),
        }));
    }

    // An oversized file can still be omitted. Scan it to the first binary
    // byte or EOF without keeping its contents. Carry at most 3 UTF-8 bytes.
    let mut text = String::new();
    let mut chunk = [0; 8192];
    let mut carry = 0;
    let mut left = size;
    while left > 0 {
        let n = left.min((chunk.len() - carry) as u64) as usize;
        let end = carry + n;
        reader.read_exact(&mut chunk[carry..end])?;
        left -= n as u64;
        let block = &chunk[..end];
        let valid = match std::str::from_utf8(block) {
            Ok(s) => s,
            Err(e) if e.error_len().is_none() && left > 0 => {
                std::str::from_utf8(&block[..e.valid_up_to()])?
            }
            Err(_) => return omit(reader, left),
        };
        if valid.contains('\0') {
            return omit(reader, left);
        }
        if size <= remaining {
            text.push_str(valid);
        }
        let used = valid.len();
        carry = end - used;
        chunk.copy_within(used..end, 0);
    }
    ensure!(size <= remaining, TOO_LARGE);
    Ok(Some(("text", text)))
}

fn omit(reader: &mut dyn Read, left: u64) -> Result<Option<(&'static str, String)>> {
    ensure!(
        io::copy(&mut reader.take(left), &mut io::sink())? == left,
        "The file is incomplete."
    );
    Ok(None)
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
