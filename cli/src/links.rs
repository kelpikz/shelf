//! Link checks for HTML and CSS. A link that starts with "/" goes to the top of
//! the domain, not to the Site, and a link to a file that is not in the upload
//! breaks. Warnings only: links that JavaScript makes are not seen.

use std::collections::HashSet;
use std::fmt;
use std::sync::LazyLock;

use html5gum::{DefaultEmitter, Token, Tokenizer};
use regex::Regex;

/// In CSS: a comment, a string, or url(...) with the link in group 1, 2, or 3
/// (double quotes, single quotes, or none). Comments and strings match only to
/// skip them, so url(...) inside them is not a link.
static CSS: LazyLock<Regex> = LazyLock::new(|| {
    let esc = r"\\(?:[0-9a-f]{1,6}\s?|.)"; // CSS Syntax 4.3.7
    Regex::new(&format!(
        r#"(?is)/\*.*?(?:\*/|$)|"(?:[^"\\\n]|{esc})*"|'(?:[^'\\\n]|{esc})*'|url\(\s*(?:"((?:[^"\\\n]|{esc})*)"|'((?:[^'\\\n]|{esc})*)'|((?:[^)"'\s\\]|{esc})*))\s*\)"#
    ))
    .unwrap()
});

/// A scheme, as in "https:" or "mailto:" (RFC 3986, section 3.1).
static SCHEME: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^[A-Za-z][A-Za-z0-9+.-]*:").unwrap());

/// A bad link: the file that holds it, its line, and the text.
#[derive(Debug, Clone)]
pub struct Warning {
    pub file: String,
    pub line: usize,
    pub text: String,
}

impl fmt::Display for Warning {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        write!(f, "{}:{}: {}", self.file, self.line, self.text)
    }
}

/// Warnings for the links in the .html, .htm, and .css files of an upload,
/// in the order of the files, then the links. data[i] is the content of
/// files[i]. one_file: the upload is one file, not a folder.
pub fn check(files: &[String], data: &[Vec<u8>], one_file: bool) -> Vec<Warning> {
    let names: HashSet<&str> = files.iter().map(String::as_str).collect();
    let mut warnings = Vec::new();
    for (f, data) in files.iter().zip(data) {
        for (line, link) in links_in(f, data) {
            if let Some(text) = problem(f, &link, &names, one_file) {
                warnings.push(Warning {
                    file: f.clone(),
                    line,
                    text,
                });
            }
        }
    }
    warnings
}

/// The file has links that the checks read: .html, .htm, or .css.
pub(crate) fn has_links(file: &str) -> bool {
    matches!(ext(file).as_deref(), Some("html" | "htm" | "css"))
}

/// (line, link) for each link in the file; none if it is not HTML or CSS.
pub(crate) fn links_in(file: &str, data: &[u8]) -> Vec<(usize, String)> {
    let text = String::from_utf8_lossy(data);
    match ext(file).as_deref() {
        Some("html" | "htm") => html_links(&text),
        Some("css") => css_links(&text, 1),
        _ => Vec::new(),
    }
}

fn ext(file: &str) -> Option<String> {
    file.rsplit_once('.').map(|(_, e)| e.to_ascii_lowercase())
}

/// Where a link goes, before a file lookup.
pub(crate) enum Local {
    /// Not a local file: empty, "#top", "?page=2", "//host", or "https:".
    None,
    /// Starts with "/".
    Root,
    /// Goes above the top of the Site.
    Above,
    /// The path from the top of the Site, decoded, without "?" or "#".
    Path(String),
}

/// Where `link` in the file `from` goes.
pub(crate) fn local(from: &str, link: &str) -> Local {
    let link = link.trim(); // as the URL parser does
    if link.is_empty() || link.starts_with('#') || link.starts_with("//") || SCHEME.is_match(link) {
        return Local::None;
    }
    if link.starts_with('/') {
        return Local::Root;
    }
    let path = link.split(['?', '#']).next().unwrap_or_default();
    if path.is_empty() {
        return Local::None; // "?page=2" is this page
    }
    match resolve(from, &decode(path)) {
        Some(target) => Local::Path(target),
        None => Local::Above,
    }
}

pub(crate) enum Problem<'a> {
    Root,
    Outside,
    Above,
    Folder,
    /// The exact name of the file.
    Case(&'a str),
    Missing,
    /// A dotfile, node_modules, or __MACOSX.
    NotSent,
    Symlink,
}

/// The warning text for a bad link.
pub(crate) fn message(link: &str, problem: &Problem) -> String {
    let link = link.trim();
    match problem {
        Problem::Root => {
            format!("{link} starts with \"/\". It goes to the top of the domain, not to this Site.")
        }
        Problem::Outside => {
            format!("{link} goes outside this Site. A Site with one file has no other files.")
        }
        Problem::Above => format!("{link} goes above the top of the Site."),
        Problem::Folder => {
            format!("{link} goes to a folder. Add \"/\" at the end of the folder name.")
        }
        Problem::Case(f) => {
            format!("{link} is not in the upload. The file is {f}: the case is different.")
        }
        Problem::Missing => format!("{link} is not in the upload."),
        Problem::NotSent => format!(
            "{link} is not uploaded. Dotfiles, node_modules, and __MACOSX stay on this computer."
        ),
        Problem::Symlink => format!("{link} goes through a symlink. Symlinks are not uploaded."),
    }
}

/// (line, link) for each src and href, and each url(...) in a <style> block.
fn html_links(html: &str) -> Vec<(usize, String)> {
    let lines = LineNumbers::new(html);
    let mut emitter = DefaultEmitter::<usize>::new_with_span();
    // Reads <script> and <style> content as text, as a browser does, so
    // markup inside them gives no links.
    emitter.naively_switch_states(true);
    let mut links = Vec::new();
    let mut in_style = false;
    for token in Tokenizer::new_with_emitter(html, emitter).flatten() {
        match token {
            Token::StartTag(tag) => {
                in_style = tag.name == b"style";
                for name in [b"src".as_slice(), b"href"] {
                    if let Some(v) = tag.attributes.get(name) {
                        let link = String::from_utf8_lossy(&v.value).into_owned();
                        links.push((lines.at(v.span.start), link));
                    }
                }
            }
            Token::EndTag(_) => in_style = false,
            Token::String(text) if in_style => {
                let css = String::from_utf8_lossy(&text.value);
                links.extend(css_links(&css, lines.at(text.span.start)));
            }
            _ => {}
        }
    }
    links
}

/// (line, link) for each url(...). first_line is the line of the first byte.
fn css_links(css: &str, first_line: usize) -> Vec<(usize, String)> {
    let lines = LineNumbers::new(css);
    CSS.captures_iter(css)
        .filter_map(|c| c.get(1).or(c.get(2)).or(c.get(3)))
        .map(|m| (first_line + lines.at(m.start()) - 1, unescape(m.as_str())))
        .collect()
}

/// Decodes CSS escapes: `\ ` and `\20 ` are a space. A `\` before a new line
/// in a string is removed.
fn unescape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut chars = s.chars().peekable();
    while let Some(c) = chars.next() {
        if c != '\\' {
            out.push(c);
            continue;
        }
        let mut hex = String::new();
        while hex.len() < 6
            && let Some(h) = chars.next_if(char::is_ascii_hexdigit)
        {
            hex.push(h);
        }
        if hex.is_empty() {
            match chars.next() {
                Some('\n') | None => {}
                Some(c) => out.push(c),
            }
        } else {
            chars.next_if(|c| c.is_ascii_whitespace());
            let code = u32::from_str_radix(&hex, 16).unwrap();
            out.push(char::from_u32(code).unwrap_or(char::REPLACEMENT_CHARACTER));
        }
    }
    out
}

/// Indexes line breaks once, so each lookup avoids scanning the file again.
struct LineNumbers(Vec<usize>);

impl LineNumbers {
    fn new(text: &str) -> Self {
        Self(
            text.bytes()
                .enumerate()
                .filter_map(|(i, b)| (b == b'\n').then_some(i))
                .collect(),
        )
    }

    /// The line (from 1) of a byte offset.
    fn at(&self, offset: usize) -> usize {
        self.0.partition_point(|&newline| newline < offset) + 1
    }
}

/// The warning for one link in the file `from`, or None.
fn problem(from: &str, link: &str, files: &HashSet<&str>, one_file: bool) -> Option<String> {
    let target = match local(from, link) {
        Local::None => return None,
        Local::Root => return Some(message(link, &Problem::Root)),
        // A one-file Site is at /site, with no "/" at the end, so a relative
        // link starts from the top of the domain.
        _ if one_file => return Some(message(link, &Problem::Outside)),
        Local::Above => return Some(message(link, &Problem::Above)),
        Local::Path(target) => target,
    };
    if files.contains(target.as_str()) {
        return None;
    }
    // Only the top of the Site redirects /site to /site/. For /site/about the
    // server finds no file.
    if files.contains(format!("{target}/index.html").as_str()) {
        return Some(message(link, &Problem::Folder));
    }
    // On Windows the browser finds Photo.png for photo.png; the server does not.
    let problem = match files.iter().find(|f| f.eq_ignore_ascii_case(&target)) {
        Some(f) => Problem::Case(f),
        None => Problem::Missing,
    };
    Some(message(link, &problem))
}

/// The file that `link` in the file `from` points to, from the root. A link to
/// a folder ("img/", ".", "..") means its index.html. None above the root.
fn resolve(from: &str, link: &str) -> Option<String> {
    let mut parts: Vec<&str> = from.split('/').collect();
    parts.pop(); // the name of `from`
    let mut folder = false;
    for seg in link.split('/') {
        folder = matches!(seg, "" | "." | "..");
        match seg {
            "" | "." => {}
            ".." => {
                parts.pop()?;
            }
            s => parts.push(s),
        }
    }
    if folder {
        parts.push("index.html");
    }
    Some(parts.join("/"))
}

/// Decodes %XX escapes; "%20" is a space. A bad escape stays as it is.
fn decode(s: &str) -> String {
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'%'
            && let Some(hex) = s.get(i + 1..i + 3)
            && hex.bytes().all(|c| c.is_ascii_hexdigit())
        {
            out.push(u8::from_str_radix(hex, 16).unwrap());
            i += 3;
            continue;
        }
        out.push(b[i]);
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn links(pairs: &[(usize, &str)]) -> Vec<(usize, String)> {
        pairs.iter().map(|&(l, s)| (l, s.to_string())).collect()
    }

    #[test]
    fn line_numbers_handle_byte_offsets_in_any_order() {
        let lines = LineNumbers::new("é\r\n二\nlast\n");
        for (offset, expected) in [
            (13, 4),
            (0, 1),
            (8, 3),
            (4, 2),
            (3, 1),
            (7, 2),
            (12, 3),
            (usize::MAX, 4),
        ] {
            assert_eq!(lines.at(offset), expected, "offset {offset}");
        }
        assert_eq!(LineNumbers::new("").at(0), 1);
    }

    #[test]
    fn html_links_keeps_lines_for_reordered_attributes_and_style_blocks() {
        let html = "é\r\n\
                    <object\n\
                      href=\"h.png\"\n\
                      src=\"s.png\">\n\
                    </object>\n\
                    <style>\n\
                    p { background: url(\n\
                      'bg.png') }\n\
                    </style>\n\
                    <img src=\"last.png\">\n";
        assert_eq!(
            html_links(html),
            links(&[(4, "s.png"), (3, "h.png"), (8, "bg.png"), (10, "last.png")])
        );
    }

    #[test]
    fn html_links_reads_src_and_href_but_not_comments_or_scripts() {
        let html = "<!doctype html>\n\
                    <!-- <a href=\"comment.html\"> -->\n\
                    <img src=a.png>\n\
                    <script>let s = '<a href=\"script.html\">';</script>\n\
                    <a\n  \
                    href=\"b.html\">B</a>\n\
                    <style>\n\
                    body { background: url('c.png') }\n\
                    </style>\n";
        assert_eq!(
            html_links(html),
            links(&[(3, "a.png"), (6, "b.html"), (8, "c.png")])
        );
    }

    #[test]
    fn css_links_reads_url_with_and_without_quotes() {
        let css = "a { b: url(x.png) }\nc { d: url( \"y.png\" ) }\ne { f: URL('z.png') }";
        assert_eq!(
            css_links(css, 5),
            links(&[(5, "x.png"), (6, "y.png"), (7, "z.png")])
        );
    }

    #[test]
    fn css_links_skips_comments_and_strings_and_reads_escapes() {
        let css = "/* url(a.png)\n   url(b.png) */\n\
                   p::before { content: \"url(c.png)\" }\n\
                   p { background: url(\"d\\ e.png\"), url(\\66 .png) }";
        assert_eq!(css_links(css, 1), links(&[(4, "d e.png"), (4, "f.png")]));
    }

    #[test]
    fn problem_finds_root_links_and_missing_files() {
        let files: HashSet<&str> = [
            "index.html",
            "a/page.html",
            "a/img/photo.png",
            "a/x y.png",
            "about/index.html",
        ]
        .into();
        let p = |link| problem("a/page.html", link, &files, false);

        for fine in [
            "",
            "#top",
            "?page=2",
            "https://example.com/x.png",
            "//cdn.example.com/x.js",
            "mailto:me@example.com",
            "img/photo.png?v=2#top",
            " img/photo.png ",
            "x%20y.png",
            "../index.html",
            "..",
            "../about/",
        ] {
            assert_eq!(p(fine), None, "{fine:?}");
        }
        assert!(p("/img/photo.png").unwrap().contains("starts with \"/\""));
        assert!(p("missing.png").is_some());
        assert!(p("./").is_some()); // a/index.html
        assert!(p("../../x.png").is_some());
        // The server does not redirect /site/about to /site/about/.
        assert!(p("../about").unwrap().contains("Add \"/\""));
        // The exact name, for a link with the wrong case.
        assert!(p("img/Photo.png").unwrap().contains("a/img/photo.png"));
    }

    #[test]
    fn problem_in_a_one_file_site() {
        // The Site is at /site, so "notes.html" goes to /notes.html.
        let files: HashSet<&str> = ["notes.html"].into();
        let p = |link| problem("notes.html", link, &files, true);
        for fine in ["#top", "?page=2", "https://example.com/"] {
            assert_eq!(p(fine), None, "{fine:?}");
        }
        assert!(p("notes.html").is_some());
        assert!(p("img/a.png").is_some());
    }
}
