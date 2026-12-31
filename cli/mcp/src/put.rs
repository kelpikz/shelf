//! Add or replace one file in a folder Site. The other files stay.

use anyhow::{Context, Result, bail};
use base64::{Engine, prelude::BASE64_STANDARD};
use rmcp::schemars::{self, JsonSchema};
use serde::Deserialize;
use serde_json::{Value, json};
use shelf_core::checks;
use shelf_core::client::{Visibility, is_api_error};

use crate::Shelf;
use crate::upload::Encoding;

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
pub(super) struct PutFileArgs {
    /// The Site path, for example "news". The Site must be a folder that exists.
    path: String,
    /// The file name inside the Site, for example "data/2026-12-30.json".
    file: String,
    /// The whole file: UTF-8 text, or base64 when encoding is "base64".
    content: String,
    #[serde(default)]
    encoding: Encoding,
    /// Replace the file if it exists. Set it only if the Owner's instructions cover this file.
    #[serde(default)]
    replace: bool,
    /// Upload the file with the secrets that the checks found. Ask the Owner first.
    #[serde(default)]
    allow_secrets: bool,
}

pub(super) fn put(shelf: &Shelf, token: &str, args: PutFileArgs) -> Result<Value> {
    let PutFileArgs { path, file, .. } = args;
    let data = match args.encoding {
        Encoding::Text => args.content.into_bytes(),
        Encoding::Base64 => BASE64_STANDARD
            .decode(args.content)
            .context("Nothing was uploaded. The content is not valid base64.")?,
    };
    let client = shelf.client()?;
    let limits = client.limits(token)?;
    let checked = checks::check_site_file(&file, &data, &limits, args.allow_secrets);
    if !checked.errors.is_empty() {
        bail!(
            "Nothing was uploaded. Fix these errors:\n{}",
            checked
                .errors
                .join("\n")
                .replace("add --allow-secrets", "set allow_secrets to true")
        );
    }
    let bytes = data.len();
    let result = match client.put_file(token, &path, &file, data, limits.timeout_secs, args.replace)
    {
        Err(e) if is_api_error(&e, 412, "file_exists") => bail!(
            "Nothing was uploaded. {file} is already in the Site {path}. To replace it, set replace to true. Ask the Owner first, unless their instructions already cover this file."
        ),
        result => result?,
    };
    let mut reply = json!({
        "url": result.site.file_url(&file)?,
        "file": file,
        "bytes": bytes,
        "replaced": result.replaced,
        "warnings": checked.warnings,
    });
    if result.replaced && result.site.visibility != Visibility::Private {
        reply["note"] = json!("Browsers can show the old file from their cache.");
    }
    reply["site"] = serde_json::to_value(result.site)?;
    Ok(reply)
}
