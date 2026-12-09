//! Packs the files of an upload into one .tar.zst or .tar.gz archive, the body
//! of the upload request.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fmt::Write as _;
use std::io::Write;

use anyhow::{Context, Result, bail};
use flate2::Compression;
use flate2::write::GzEncoder;
use serde::Serialize;
use sha2::{Digest, Sha256};
use tar::{Builder, EntryType, Header};

use crate::checks::Upload;

/// The server's limit for the compressed archive (server/internal/sites).
pub const MAX_UPLOAD: usize = 10 << 20;

/// Tar entry name and server size cap for the delta reuse manifest.
const DELTA_MANIFEST_NAME: &str = ".shelf-delta.json";
const MAX_DELTA_MANIFEST: usize = 2 << 20;

/// Window bounds for zstd compression. The server enforces a max window of 8 MiB (2^23).
const ZSTD_MIN_WINDOW_LOG: u32 = 10;
const ZSTD_MAX_WINDOW_LOG: u32 = 23;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Format {
    Gzip,
    Zstd,
    DeltaZstd,
}

impl Format {
    pub fn content_type(self) -> &'static str {
        match self {
            Self::Gzip => "application/gzip",
            Self::Zstd => "application/zstd",
            Self::DeltaZstd => "application/vnd.shelf.delta+zstd",
        }
    }
}

/// Packs the bytes that the checks read into a .tar.gz archive. Only for an
/// upload with no errors.
#[cfg_attr(not(test), allow(dead_code))]
pub fn pack(up: &Upload) -> Result<Vec<u8>> {
    pack_with(up, Format::Gzip, MAX_UPLOAD)
}

/// Packs the bytes that the checks read into a .tar.zst archive. Only for an
/// upload with no errors.
pub fn pack_zstd(up: &Upload) -> Result<Vec<u8>> {
    pack_with(up, Format::Zstd, MAX_UPLOAD)
}

/// Packs the bytes that the checks read in the requested archive format.
pub fn pack_as(up: &Upload, format: Format) -> Result<Vec<u8>> {
    pack_with(up, format, MAX_UPLOAD)
}

fn extension(name: &str) -> String {
    let base = name.rsplit('/').next().unwrap_or(name);
    base.rsplit_once('.')
        .map(|(_, ext)| ext.to_ascii_lowercase())
        .unwrap_or_default()
}

fn is_incompressible(ext: &str) -> bool {
    matches!(
        ext,
        "png"
            | "jpg"
            | "jpeg"
            | "webp"
            | "avif"
            | "gif"
            | "jxl"
            | "heic"
            | "heif"
            | "woff"
            | "woff2"
            | "mp4"
            | "webm"
            | "mov"
            | "mkv"
            | "m4v"
            | "mp3"
            | "ogg"
            | "opus"
            | "aac"
            | "m4a"
            | "flac"
            | "zip"
            | "gz"
            | "gzip"
            | "zst"
            | "br"
            | "xz"
            | "bz2"
            | "7z"
            | "rar"
            | "pdf"
    )
}

/// Groups compressible files by lowercase extension and moves already-compressed
/// files to the end so text files sit adjacent in the sliding compression window.
fn sort_entries<'a>(entries: Vec<(&'a str, &'a [u8])>) -> Vec<(&'a str, &'a [u8])> {
    let mut keyed: Vec<_> = entries
        .into_iter()
        .map(|(name, data)| {
            let ext = extension(name);
            let incompressible = is_incompressible(&ext);
            (incompressible, ext, name, data)
        })
        .collect();
    keyed.sort_by(|a, b| (a.0, &a.1, a.2).cmp(&(b.0, &b.1, b.2)));
    keyed
        .into_iter()
        .map(|(_, _, name, data)| (name, data))
        .collect()
}

fn ordered_entries(up: &Upload) -> Vec<(&str, &[u8])> {
    sort_entries(
        up.files
            .iter()
            .zip(&up.data)
            .map(|(name, data)| (name.as_str(), data.as_slice()))
            .collect(),
    )
}

fn sha256_hex(data: &[u8]) -> String {
    let digest = Sha256::digest(data);
    let mut out = String::with_capacity(64);
    for byte in digest {
        let _ = write!(out, "{byte:02x}");
    }
    out
}

fn zstd_level(bytes: u64) -> i32 {
    if bytes <= 2 << 20 {
        15
    } else if bytes <= 10 << 20 {
        11
    } else {
        7
    }
}

fn zstd_window_log_for(bytes: u64, entry_count: usize) -> u32 {
    let estimated = bytes.saturating_add((entry_count as u64 + 2).saturating_mul(1024));
    let log = 64 - estimated.saturating_sub(1).leading_zeros();
    log.clamp(ZSTD_MIN_WINDOW_LOG, ZSTD_MAX_WINDOW_LOG)
}

#[cfg_attr(not(test), allow(dead_code))]
fn zstd_window_log(up: &Upload) -> u32 {
    zstd_window_log_for(up.bytes, up.files.len())
}

#[derive(Serialize)]
struct DeltaManifest<'a> {
    base_version: &'a str,
    reuse: BTreeMap<&'a str, String>,
}

/// Packs a content-addressed delta .tar.zst archive reusing files whose SHA-256
/// digest already exists on the server. Returns Ok(None) when nothing can be
/// reused or the manifest exceeds the server's limit, so the caller sends a
/// full archive instead.
pub fn pack_delta_zstd(
    up: &Upload,
    base_version: &str,
    existing_hashes: &HashMap<String, String>,
) -> Result<Option<(Vec<u8>, usize)>> {
    pack_delta_zstd_with(up, base_version, existing_hashes, MAX_UPLOAD)
}

fn pack_delta_zstd_with(
    up: &Upload,
    base_version: &str,
    existing_hashes: &HashMap<String, String>,
    max: usize,
) -> Result<Option<(Vec<u8>, usize)>> {
    if base_version.is_empty() || existing_hashes.is_empty() {
        return Ok(None);
    }
    let available: HashSet<&str> = existing_hashes.values().map(String::as_str).collect();
    let mut reuse: BTreeMap<&str, String> = BTreeMap::new();
    let mut changed: Vec<(&str, &[u8])> = Vec::new();
    for (name, data) in up.files.iter().zip(&up.data) {
        let hash = sha256_hex(data);
        if available.contains(hash.as_str()) {
            reuse.insert(name.as_str(), hash);
        } else {
            changed.push((name.as_str(), data.as_slice()));
        }
    }
    if reuse.is_empty() {
        return Ok(None);
    }
    let reused_count = reuse.len();
    let manifest = serde_json::to_vec(&DeltaManifest {
        base_version,
        reuse,
    })
    .context("Cannot build the delta manifest.")?;
    if manifest.len() > MAX_DELTA_MANIFEST {
        return Ok(None);
    }
    let changed = sort_entries(changed);
    let payload_bytes = changed
        .iter()
        .fold(manifest.len() as u64, |acc, (_, data)| {
            acc.saturating_add(data.len() as u64)
        });
    let mut entries = Vec::with_capacity(changed.len() + 1);
    entries.push((DELTA_MANIFEST_NAME, manifest.as_slice()));
    entries.extend(changed);
    let archive = pack_zstd_entries(&entries, payload_bytes, max)?;
    Ok(Some((archive, reused_count)))
}

fn pack_zstd_entries(entries: &[(&str, &[u8])], payload_bytes: u64, max: usize) -> Result<Vec<u8>> {
    let too_large = || {
        format!(
            "The upload is more than {} MB after compression.",
            max >> 20
        )
    };
    let mut encoder = zstd::stream::write::Encoder::new(Vec::new(), zstd_level(payload_bytes))
        .context("Cannot start zstd compression.")?;
    encoder
        .window_log(zstd_window_log_for(payload_bytes, entries.len()))
        .context("Cannot set zstd window size.")?;
    encoder
        .include_checksum(true)
        .context("Cannot enable zstd checksum.")?;
    let mut tar = Builder::new(encoder);
    append_entries(&mut tar, entries, max, |w| w.get_ref().len(), &too_large)?;
    let out = tar.into_inner()?.finish()?;
    if out.len() > max {
        bail!(too_large());
    }
    Ok(out)
}

fn append_entries<W: Write>(
    tar: &mut Builder<W>,
    entries: &[(&str, &[u8])],
    max: usize,
    compressed_len: impl Fn(&W) -> usize,
    too_large: &impl Fn() -> String,
) -> Result<()> {
    for &(name, data) in entries {
        // Only name, size, and mode: no owner, time, or other local data.
        let mut header = Header::new_gnu();
        header.set_entry_type(EntryType::Regular);
        header.set_size(data.len() as u64);
        header.set_mode(0o644);
        // name uses "/" on all systems; tar writes it as it is.
        tar.append_data(&mut header, name, data)
            .with_context(|| format!("Cannot pack {name}"))?;
        // Stop early; the encoder may still hold some bytes.
        if compressed_len(tar.get_ref()) > max {
            bail!(too_large());
        }
    }
    Ok(())
}

fn pack_with(up: &Upload, format: Format, max: usize) -> Result<Vec<u8>> {
    let too_large = || {
        format!(
            "The upload is more than {} MB after compression.",
            max >> 20
        )
    };
    let entries = ordered_entries(up);
    let out = match format {
        Format::Gzip => {
            let mut tar = Builder::new(GzEncoder::new(Vec::new(), Compression::default()));
            append_entries(&mut tar, &entries, max, |w| w.get_ref().len(), &too_large)?;
            tar.into_inner()?.finish()?
        }
        Format::Zstd => return pack_zstd_entries(&entries, up.bytes, max),
        Format::DeltaZstd => bail!("Use pack_delta_zstd for delta uploads."),
    };
    if out.len() > max {
        bail!(too_large());
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::io::Read;

    use flate2::read::GzDecoder;
    use tempfile::TempDir;

    use super::*;
    use crate::checks;

    fn site() -> TempDir {
        let dir = TempDir::new().unwrap();
        fs::create_dir(dir.path().join("css")).unwrap();
        fs::write(dir.path().join("index.html"), "<h1>hi</h1>").unwrap();
        fs::write(dir.path().join("css").join("site.css"), "body {}").unwrap();
        dir
    }

    #[test]
    fn pack_keeps_the_names_with_slashes_and_the_checked_bytes() {
        let dir = site();
        let up = checks::check(dir.path(), false).unwrap();
        // A change after the checks does not get into the upload unchecked.
        fs::write(dir.path().join("index.html"), "changed").unwrap();
        let gz = pack(&up).unwrap();

        let mut archive = tar::Archive::new(GzDecoder::new(&gz[..]));
        let mut got = Vec::new();
        for entry in archive.entries().unwrap() {
            let mut entry = entry.unwrap();
            // The raw name, as the server reads it: "/" also on Windows.
            let name = String::from_utf8(entry.path_bytes().into_owned()).unwrap();
            let mut body = String::new();
            entry.read_to_string(&mut body).unwrap();
            got.push((name, body));
        }
        assert_eq!(
            got,
            [
                ("css/site.css".to_string(), "body {}".to_string()),
                ("index.html".to_string(), "<h1>hi</h1>".to_string()),
            ]
        );
    }

    #[test]
    fn pack_stops_over_the_limit() {
        let dir = site();
        let up = checks::check(dir.path(), false).unwrap();
        assert!(pack_with(&up, Format::Gzip, 10).is_err());
        assert!(pack_with(&up, Format::Zstd, 10).is_err());
    }

    #[test]
    fn pack_zstd_roundtrips_with_type_grouping_and_checksum() {
        let dir = TempDir::new().unwrap();
        fs::create_dir(dir.path().join("about")).unwrap();
        fs::create_dir(dir.path().join("css")).unwrap();
        fs::create_dir(dir.path().join("js")).unwrap();
        fs::create_dir(dir.path().join("data")).unwrap();
        fs::create_dir(dir.path().join("img")).unwrap();
        fs::write(dir.path().join("README"), "readme").unwrap();
        fs::write(dir.path().join("index.html"), "<h1>home</h1>").unwrap();
        fs::write(
            dir.path().join("about").join("index.html"),
            "<h1>about</h1>",
        )
        .unwrap();
        fs::write(dir.path().join("css").join("site.css"), "body{margin:0}").unwrap();
        fs::write(dir.path().join("js").join("app.js"), "console.log(1);").unwrap();
        fs::write(dir.path().join("data").join("posts.json"), r#"{"ok":true}"#).unwrap();
        fs::write(dir.path().join("img").join("icon.svg"), "<svg></svg>").unwrap();
        fs::write(dir.path().join("img").join("a_photo.JPG"), "fake-jpg").unwrap();
        fs::write(dir.path().join("img").join("z_photo.png"), "fake-png").unwrap();

        let up = checks::check(dir.path(), false).unwrap();
        let zst = pack_zstd(&up).unwrap();

        let mut archive = tar::Archive::new(zstd::stream::read::Decoder::new(&zst[..]).unwrap());
        let mut got = Vec::new();
        for entry in archive.entries().unwrap() {
            let mut entry = entry.unwrap();
            let name = String::from_utf8(entry.path_bytes().into_owned()).unwrap();
            let mut body = String::new();
            entry.read_to_string(&mut body).unwrap();
            got.push((name, body));
        }
        let names: Vec<&str> = got.iter().map(|(n, _)| n.as_str()).collect();
        assert_eq!(
            names,
            [
                "README",
                "css/site.css",
                "about/index.html",
                "index.html",
                "js/app.js",
                "data/posts.json",
                "img/icon.svg",
                "img/a_photo.JPG",
                "img/z_photo.png",
            ]
        );
        assert_eq!(got[3].1, "<h1>home</h1>");
        assert_eq!(got[8].1, "fake-png");

        // Flipping the last byte must fail xxHash32 checksum verification.
        let mut corrupt = zst;
        *corrupt.last_mut().unwrap() ^= 0xff;
        let mut dec = zstd::stream::read::Decoder::new(&corrupt[..]).unwrap();
        let mut out = Vec::new();
        assert!(dec.read_to_end(&mut out).is_err());
    }

    #[test]
    fn zstd_window_log_stays_within_server_cap() {
        let dir = site();
        let mut up = checks::check(dir.path(), false).unwrap();
        assert!((ZSTD_MIN_WINDOW_LOG..=ZSTD_MAX_WINDOW_LOG).contains(&zstd_window_log(&up)));
        up.bytes = 50 << 20;
        assert_eq!(zstd_window_log(&up), ZSTD_MAX_WINDOW_LOG);
    }

    #[test]
    fn pack_zstd_reduces_archive_size_over_gzip() {
        let dir = TempDir::new().unwrap();
        for sub in ["about", "css", "js", "data", "img"] {
            fs::create_dir(dir.path().join(sub)).unwrap();
        }
        let nav = "<header><nav><a href=\"index.html\">Home</a><a href=\"about/\">About</a></nav></header>";
        let mut index = String::from(
            "<!doctype html><html><head><link rel=\"stylesheet\" href=\"css/style.css\"></head><body>",
        );
        index.push_str(nav);
        for i in 0..180 {
            index.push_str(&format!(
                "<article id=\"post-{i}\"><h2>Note {i}: Static hosting with shelf</h2><p>Each Site keeps its files under one clean path and serves HTML, CSS, JS, JSON, and SVG directly.</p></article>\n"
            ));
        }
        index.push_str("<script src=\"js/app.js\"></script></body></html>");

        let mut about = String::from(
            "<!doctype html><html><head><link rel=\"stylesheet\" href=\"../css/style.css\"></head><body>",
        );
        about.push_str(nav);
        for i in 0..120 {
            about.push_str(&format!(
                "<section id=\"sec-{i}\"><h2>Detail {i}: Personal static Sites</h2><p>Each Site keeps its files under one clean path and serves HTML, CSS, JS, JSON, and SVG directly.</p></section>\n"
            ));
        }
        about.push_str("</body></html>");

        let mut css = String::new();
        for i in 0..220 {
            css.push_str(&format!(
                ".card-{i} {{ display: flex; gap: 1rem; padding: 1.25rem; border: 1px solid #d4d4d8; border-radius: 8px; background: #ffffff; color: #18181b; }}\n"
            ));
        }

        let mut js = String::new();
        for i in 0..320 {
            js.push_str(&format!(
                "export function renderCard{i}(root, item) {{ const el = document.createElement('section'); el.className = 'card-{i}'; el.textContent = `${{item.title}} (#{i}): ${{item.summary}}`; root.appendChild(el); }}\n"
            ));
        }

        let mut json = String::from("[\n");
        for i in 0..260 {
            if i > 0 {
                json.push_str(",\n");
            }
            json.push_str(&format!(
                "  {{\"id\":{i},\"slug\":\"note-{i}\",\"title\":\"Static Site Note {i}\",\"visibility\":\"public\",\"summary\":\"Published cleanly with shelf CLI.\"}}"
            ));
        }
        json.push_str("\n]\n");

        let mut svg =
            String::from("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 800 600\">\n");
        for i in 0..160 {
            svg.push_str(&format!(
                "  <rect x=\"{}\" y=\"{}\" width=\"24\" height=\"18\" rx=\"3\" fill=\"#2563eb\" stroke=\"#1e3a8a\" stroke-width=\"1.5\"/>\n",
                (i * 19) % 760,
                (i * 23) % 560
            ));
        }
        svg.push_str("</svg>\n");

        // Deterministic high-entropy bytes simulating an already-compressed PNG image.
        let mut png = Vec::with_capacity(25_000);
        png.extend_from_slice(&[0x89, b'P', b'N', b'G', 0x0d, 0x0a, 0x1a, 0x0a]);
        let mut state: u64 = 0x9e37_79b9_7f4a_7c15;
        while png.len() < 25_000 {
            state ^= state << 13;
            state ^= state >> 7;
            state ^= state << 17;
            png.extend_from_slice(&state.to_le_bytes());
        }
        png.truncate(25_000);

        fs::write(dir.path().join("index.html"), index).unwrap();
        fs::write(dir.path().join("about").join("index.html"), about).unwrap();
        fs::write(dir.path().join("css").join("style.css"), css).unwrap();
        fs::write(dir.path().join("js").join("app.js"), js).unwrap();
        fs::write(dir.path().join("data").join("posts.json"), json).unwrap();
        fs::write(dir.path().join("img").join("diagram.svg"), svg).unwrap();
        fs::write(dir.path().join("img").join("photo.png"), png).unwrap();

        let up = checks::check(dir.path(), false).unwrap();

        // Unsorted gzip baseline (original checks order).
        let mut raw_gz = Builder::new(GzEncoder::new(Vec::new(), Compression::default()));
        for (name, data) in up.files.iter().zip(&up.data) {
            let mut h = Header::new_gnu();
            h.set_entry_type(EntryType::Regular);
            h.set_size(data.len() as u64);
            h.set_mode(0o644);
            raw_gz.append_data(&mut h, name, data.as_slice()).unwrap();
        }
        let baseline_gz = raw_gz.into_inner().unwrap().finish().unwrap();
        let sorted_gz = pack(&up).unwrap();
        let sorted_zst = pack_zstd(&up).unwrap();

        eprintln!(
            "realistic_site: raw={} bytes, baseline_gz={} bytes, sorted_gz={} bytes, sorted_zst={} bytes",
            up.bytes,
            baseline_gz.len(),
            sorted_gz.len(),
            sorted_zst.len()
        );
        assert!(sorted_zst.len() < baseline_gz.len());
        assert!(sorted_zst.len() < sorted_gz.len());
    }

    #[test]
    fn pack_delta_zstd_skips_unchanged_and_reuses_renamed_files() {
        let dir = TempDir::new().unwrap();
        fs::create_dir(dir.path().join("assets")).unwrap();
        fs::create_dir(dir.path().join("img")).unwrap();
        fs::write(dir.path().join("index.html"), "<h1>v2</h1>").unwrap();
        fs::write(
            dir.path().join("assets").join("renamed.css"),
            "body{color:navy}",
        )
        .unwrap();
        fs::write(dir.path().join("img").join("photo.png"), vec![0x42u8; 4096]).unwrap();

        let up = checks::check(dir.path(), false).unwrap();
        let existing = HashMap::from([
            ("index.html".to_string(), sha256_hex(b"<h1>v1</h1>")),
            ("css/old.css".to_string(), sha256_hex(b"body{color:navy}")),
            ("img/photo.png".to_string(), sha256_hex(&vec![0x42u8; 4096])),
        ]);

        let (delta, reused) = pack_delta_zstd(&up, "demo-v1", &existing)
            .unwrap()
            .expect("expected delta archive");
        assert_eq!(reused, 2);

        let mut archive = tar::Archive::new(zstd::stream::read::Decoder::new(&delta[..]).unwrap());
        let mut entries = Vec::new();
        for entry in archive.entries().unwrap() {
            let mut entry = entry.unwrap();
            let name = String::from_utf8(entry.path_bytes().into_owned()).unwrap();
            let mut body = String::new();
            entry.read_to_string(&mut body).unwrap();
            entries.push((name, body));
        }
        assert_eq!(entries.len(), 2);
        assert_eq!(entries[0].0, DELTA_MANIFEST_NAME);
        let manifest: serde_json::Value = serde_json::from_str(&entries[0].1).unwrap();
        assert_eq!(manifest["base_version"], "demo-v1");
        assert_eq!(
            manifest["reuse"]["assets/renamed.css"],
            sha256_hex(b"body{color:navy}")
        );
        assert_eq!(
            manifest["reuse"]["img/photo.png"],
            sha256_hex(&vec![0x42u8; 4096])
        );
        assert_eq!(
            entries[1],
            ("index.html".to_string(), "<h1>v2</h1>".to_string())
        );
    }

    #[test]
    fn pack_delta_zstd_returns_none_when_nothing_reusable() {
        let dir = site();
        let up = checks::check(dir.path(), false).unwrap();
        let existing = HashMap::from([("other.txt".to_string(), sha256_hex(b"unrelated"))]);
        assert!(
            pack_delta_zstd(&up, "demo-v1", &existing)
                .unwrap()
                .is_none()
        );
        assert!(pack_delta_zstd(&up, "", &existing).unwrap().is_none());
        assert!(
            pack_delta_zstd(&up, "demo-v1", &HashMap::new())
                .unwrap()
                .is_none()
        );
    }

    #[test]
    fn pack_delta_zstd_stops_over_the_limit() {
        let dir = site();
        let up = checks::check(dir.path(), false).unwrap();
        let existing = HashMap::from([("css/site.css".to_string(), sha256_hex(b"body {}"))]);
        assert!(pack_delta_zstd_with(&up, "demo-v1", &existing, 10).is_err());
    }
}
