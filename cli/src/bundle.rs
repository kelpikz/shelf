//! One HTML page with its local files. The CLI follows the links in the page,
//! and in each linked .html, .htm, and .css file, to find the files to send.

use std::collections::{HashMap, HashSet, VecDeque};
use std::fs;
use std::path::Path;

use anyhow::{Context, Result};

use crate::checks::{Limits, SKIP, over_limits};
use crate::links::{self, Local, Problem, Warning};

pub struct Bundle {
    /// (name in the upload, label), sorted by name. The label is the path
    /// from the root. The start page is index.html, and also keeps its own
    /// name when a file links back to it.
    pub files: Vec<(String, String)>,
    /// The .html, .htm, and .css files that the crawl read, by label. The
    /// checks and the pack use these bytes, so the links stay as checked.
    pub read: HashMap<String, Vec<u8>>,
    /// By label, then line. The file of a warning is its label.
    pub warnings: Vec<Warning>,
    pub errors: Vec<String>,
}

impl Bundle {
    /// Only the start page was found, with no error: upload it as one file.
    pub fn one_file(&self) -> bool {
        self.files.len() == 1 && self.errors.is_empty()
    }
}

/// The page `start` in the folder `root`, and the files that it links to.
/// The crawl stops at the limits, before it reads more.
pub fn find(root: &Path, start: &str, limits: &Limits) -> Result<Bundle> {
    // A link to index.html goes to the start page after the upload, unless a
    // real index.html is in the folder.
    let other_index = start != "index.html" && lookup(root, "index.html")? == Found::File;
    let mut seen = HashSet::from([start.to_owned()]);
    let mut queue = VecDeque::from([start.to_owned()]);
    let mut labels = Vec::new();
    let mut back_link = false;
    let mut bytes = 0;
    let mut read = HashMap::new();
    let mut warnings = Vec::new();
    let mut errors = Vec::new();
    let mut over = Vec::new();
    while let Some(label) = queue.pop_front() {
        let path = root.join(&label);
        bytes += fs::metadata(&path)
            .with_context(|| format!("Cannot read {label}"))?
            .len();
        // Files only: check_with counts the folders too.
        over = over_limits(labels.len() + 1, bytes, limits);
        if !over.is_empty() {
            break;
        }
        if links::has_links(&label) {
            let data = fs::read(&path).with_context(|| format!("Cannot read {label}"))?;
            for (line, link) in links::links_in(&label, &data) {
                let msg = |p: &Problem| links::message(&link, p);
                let warning = match links::local(&label, &link) {
                    Local::None => continue,
                    Local::Root => msg(&Problem::Root),
                    Local::Above => msg(&Problem::Above),
                    Local::Path(t) if t == start => {
                        back_link |= start != "index.html";
                        continue;
                    }
                    // The start page is packed as index.html, so index.html
                    // cannot be another file or a folder.
                    Local::Path(t)
                        if start != "index.html"
                            && (t == "index.html" || t.starts_with("index.html/")) =>
                    {
                        if other_index || t != "index.html" {
                            let link = link.trim();
                            errors.push(Warning {
                                file: label.clone(),
                                line,
                                text: format!(
                                    "{link} goes to index.html, but {start} is uploaded as \
                                     index.html. Upload the folder instead."
                                ),
                            });
                        }
                        continue;
                    }
                    Local::Path(t)
                        if t.split('/')
                            .any(|s| s.starts_with('.') || SKIP.contains(&s)) =>
                    {
                        msg(&Problem::NotSent)
                    }
                    Local::Path(t) => match lookup(root, &t)? {
                        Found::File => {
                            if seen.insert(t.clone()) {
                                queue.push_back(t);
                            }
                            continue;
                        }
                        Found::Case(exact) => msg(&Problem::Case(&exact)),
                        Found::Symlink => msg(&Problem::Symlink),
                        Found::Folder => msg(&Problem::Folder),
                        Found::Missing => msg(&Problem::Missing),
                    },
                };
                warnings.push(Warning {
                    file: label.clone(),
                    line,
                    text: warning,
                });
            }
            read.insert(label.clone(), data);
        }
        labels.push(label);
    }
    let mut files: Vec<(String, String)> = labels
        .into_iter()
        .map(|l| (if l == start { "index.html" } else { &l }.to_owned(), l))
        .collect();
    if back_link {
        files.push((start.to_owned(), start.to_owned()));
    }
    files.sort();
    // By label, then line; the order of the links in a line stays.
    let order = |a: &Warning, b: &Warning| (&a.file, a.line).cmp(&(&b.file, b.line));
    warnings.sort_by(order);
    errors.sort_by(order);
    let mut errors: Vec<String> = errors.iter().map(Warning::to_string).collect();
    errors.extend(over);
    Ok(Bundle {
        files,
        read,
        warnings,
        errors,
    })
}

#[derive(Debug, PartialEq)]
enum Found {
    File,
    /// The file or a folder on its path is a symlink.
    Symlink,
    /// The file, with this exact name; the link has a different case.
    Case(String),
    /// A folder with index.html; the link needs "/" at the end.
    Folder,
    Missing,
}

/// Finds `path` (from the root, "/"-separated) with the exact case. The disk
/// on Windows and macOS ignores case, but the server does not.
fn lookup(root: &Path, path: &str) -> Result<Found> {
    let mut dir = root.to_path_buf();
    let mut exact = Vec::new();
    let mut parts = path.split('/').peekable();
    while let Some(part) = parts.next() {
        let Some((name, ft)) = entry(&dir, part)? else {
            return Ok(Found::Missing);
        };
        // file_type does not follow links: a symlink is not a file or a folder.
        if !(ft.is_file() || ft.is_dir()) {
            return Ok(Found::Symlink);
        }
        dir.push(&name);
        exact.push(name);
        if parts.peek().is_some() {
            if !ft.is_dir() {
                return Ok(Found::Missing);
            }
            continue;
        }
        if ft.is_dir() {
            return Ok(match lookup(&dir, "index.html")? {
                Found::File => Found::Folder,
                _ => Found::Missing,
            });
        }
        let exact = exact.join("/");
        return Ok(if exact == path {
            Found::File
        } else {
            Found::Case(exact)
        });
    }
    Ok(Found::Missing)
}

/// The entry `name` in `dir`: the exact name, or else a name with another case.
fn entry(dir: &Path, name: &str) -> Result<Option<(String, fs::FileType)>> {
    // dir is the root or a folder that lookup found, so an error is real.
    let entries = fs::read_dir(dir).with_context(|| format!("Cannot read {}", dir.display()))?;
    let mut other_case = None;
    for e in entries {
        let e = e.with_context(|| format!("Cannot read {}", dir.display()))?;
        let Ok(n) = e.file_name().into_string() else {
            continue;
        };
        if n == name {
            return Ok(Some((n, e.file_type()?)));
        }
        if other_case.is_none() && n.eq_ignore_ascii_case(name) {
            other_case = Some((n, e.file_type()?));
        }
    }
    Ok(other_case)
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::path::{Path, PathBuf};

    use tempfile::TempDir;

    use super::find;
    use crate::checks::{Kind, Limits, Upload, check, check_with};

    fn fixture(case: &str) -> PathBuf {
        Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("tests/fixtures/bundle")
            .join(case)
    }

    fn run(case: &str, start: &str) -> Upload {
        check(&fixture(case).join(start), false, false).unwrap()
    }

    /// Each message starts with "<label>:<line>: " and holds the link and the text.
    fn assert_messages(got: &[impl ToString], want: &[(&str, &str, &str)]) {
        let got: Vec<String> = got.iter().map(ToString::to_string).collect();
        assert_eq!(got.len(), want.len(), "{got:#?}");
        for (msg, (at, link, text)) in got.iter().zip(want) {
            assert!(msg.starts_with(&format!("{at}: ")), "{msg} / {at}");
            assert!(msg.contains(link), "{msg} / {link}");
            assert!(msg.contains(text), "{msg} / {text}");
        }
    }

    fn assert_folder(up: &Upload, files: &[&str]) {
        assert_eq!(up.kind, Kind::Folder);
        assert_eq!(up.files, files);
        assert_eq!(up.data.len(), files.len());
    }

    const MISSING: &str = "is not in the upload";
    const OUTSIDE: &str = "goes outside this Site";

    #[test]
    fn a_page_takes_its_linked_files_and_becomes_index_html() {
        let up = run("basic", "page.html");
        assert_folder(
            &up,
            &[
                "css/site.css",
                "favicon.ico",
                "img/bg.png",
                "img/logo.png",
                "index.html",
                "js/app.js",
            ],
        );
        let page = fs::read(fixture("basic").join("page.html")).unwrap();
        assert_eq!(up.data[4], page);
        assert!(up.links.is_empty() && up.warnings.is_empty() && up.errors.is_empty());
    }

    #[test]
    fn only_file_keeps_one_file() {
        let up = check(&fixture("basic").join("page.html"), false, true).unwrap();
        assert_eq!(up.kind, Kind::File);
        assert_eq!(up.files, ["page.html"]);
        assert_messages(
            &up.links,
            &[
                ("page.html:4", "favicon.ico", OUTSIDE),
                ("page.html:5", "css/site.css", OUTSIDE),
                ("page.html:6", "js/app.js", OUTSIDE),
                ("page.html:9", "img/logo.png", OUTSIDE),
            ],
        );
    }

    #[test]
    fn follows_pages_css_folders_and_cycles_with_no_warnings() {
        for (case, files) in [
            (
                "nested-paths",
                &[
                    "assets/css/fonts/body.woff2",
                    "assets/css/main.css",
                    "assets/img/hero.png",
                    "assets/img/icons/star.svg",
                    "index.html",
                    "pages/team/about.html",
                    "pages/team/photo.png",
                    "pages/team/team.css",
                ][..],
            ),
            (
                "linked-pages",
                &[
                    "a.html",
                    "b.html",
                    "c.html",
                    "files/guide.pdf",
                    "img/a.png",
                    "img/c.png",
                    "img/legacy.png",
                    "index.html",
                    "legacy.htm",
                ],
            ),
            (
                "iframe-and-media",
                &[
                    "frames/inner.css",
                    "frames/inner.html",
                    "img/button.png",
                    "img/frame.png",
                    "index.html",
                    "media/clip.mp4",
                    "media/clip.vtt",
                    "media/movie.swf",
                    "media/notes.pdf",
                    "media/song.mp3",
                ],
            ),
            (
                "dup-and-query",
                &["img/a.png", "index.html", "style.css", "two.html"],
            ),
            (
                "css-import",
                &[
                    "css/extra.css",
                    "css/parts/base.css",
                    "css/parts/theme.css",
                    "css/site.css",
                    "img/base.png",
                    "img/extra.png",
                    "img/logo.png",
                    "img/page-bg.png",
                    "index.html",
                ],
            ),
            (
                "not-read",
                &[
                    "img/logo.svg",
                    "img/p.jpg",
                    "img/seen.png",
                    "index.html",
                    "js/app.js",
                    "meta/info.json",
                    "notes.txt",
                ],
            ),
        ] {
            let up = run(case, "page.html");
            assert_folder(&up, files);
            assert!(
                up.links.is_empty() && up.warnings.is_empty(),
                "{case}: {:#?}",
                up.warnings
            );
            assert!(up.errors.is_empty(), "{case}: {:#?}", up.errors);
        }
    }

    #[test]
    fn a_link_back_to_the_start_page_keeps_its_name_too() {
        for (start, files) in [
            ("page.html", &["index.html", "other.html", "page.html"][..]),
            ("solo.html", &["index.html", "solo.html"]),
            ("deep.html", &["deep.html", "index.html", "sub/child.html"]),
            // No real index.html: the link goes to the start page as packed.
            ("home-link.html", &["home.css", "index.html"]),
        ] {
            let up = run("link-back-to-start", start);
            assert_folder(&up, files);
            assert!(
                up.links.is_empty() && up.warnings.is_empty(),
                "{start}: {:#?}",
                up.warnings
            );
            assert!(up.errors.is_empty());
            // Both names hold the start page.
            let page = fs::read(fixture("link-back-to-start").join(start)).unwrap();
            for (name, data) in up.files.iter().zip(&up.data) {
                if name == "index.html" || name == start {
                    assert_eq!(*data, page, "{start}: {name}");
                }
            }
        }
        let up = run("link-back-to-start", "home-only.html");
        assert_eq!(up.kind, Kind::File);
        assert_eq!(up.files, ["home-only.html"]);
        assert_messages(&up.links, &[("home-only.html:1", "index.html", OUTSIDE)]);
    }

    #[test]
    fn a_link_to_a_real_index_html_is_an_error() {
        let up = run("index-rules", "index.html");
        assert_folder(&up, &["about.html", "index.html"]);
        assert!(up.errors.is_empty());

        for (start, at, link) in [
            ("direct.html", "direct.html:1", "index.html"),
            ("indirect.html", "via.html:1", "index.html"),
            ("dot-slash.html", "dot-slash.html:1", "./"),
        ] {
            let up = run("index-rules", start);
            assert_messages(&up.errors, &[(at, link, "index.html")]);
        }

        let up = run("index-rules", "sub-ok.html");
        assert_folder(&up, &["index.html", "sub/index.html"]);
        assert!(up.errors.is_empty());
    }

    #[test]
    fn a_page_with_no_local_files_stays_one_file() {
        let up = run("one-file", "external.html");
        assert_eq!(
            (up.kind, up.files.as_slice()),
            (Kind::File, &["external.html".to_string()][..])
        );
        assert!(up.links.is_empty() && up.warnings.is_empty());

        let up = run("one-file", "missing.html");
        assert_eq!(up.kind, Kind::File);
        assert_messages(
            &up.links,
            &[
                ("missing.html:1", "gone.png", OUTSIDE),
                ("missing.html:2", "../up.png", OUTSIDE),
                ("missing.html:3", "/root.png", "starts with \"/\""),
            ],
        );

        for start in ["notes.txt", "site-only.css"] {
            let up = run("one-file", start);
            assert_eq!(up.kind, Kind::File);
            assert_eq!(up.files, [start]);
        }
    }

    #[test]
    fn odd_names_and_folder_links() {
        let up = run("odd-names", "PAGE.HTM");
        assert_folder(
            &up,
            &[
                "My Notes.html",
                "Other.HTM",
                "STYLE.CSS",
                "fonts/my font.woff2",
                "img/my photo.png",
                "img/photo#1.png",
                "index.html",
            ],
        );
        assert_eq!(up.warnings.len(), 1, "{:#?}", up.warnings);
        assert!(up.warnings[0].starts_with("img/photo#1.png has \"#\""));
        assert_messages(&up.links, &[("PAGE.HTM:7", "img/photo#1.png", MISSING)]);

        let up = run("folder-links", "page.html");
        assert_folder(&up, &["css/sub.css", "index.html", "sub/index.html"]);
        assert_messages(
            &up.links,
            &[
                ("page.html:3", "noindex/", MISSING),
                ("page.html:4", "nodir/", MISSING),
                ("page.html:5", "sub", "Add \"/\""),
                ("page.html:6", "other", "Add \"/\""),
            ],
        );
    }

    #[test]
    fn links_out_of_the_folder_hidden_or_with_the_wrong_case_are_not_sent() {
        let up = run("excluded-links", "site/page.html");
        assert_folder(&up, &["index.html", "ok.png"]);
        let above = "goes above the top of the Site";
        assert_messages(
            &up.links,
            &[
                ("page.html:3", "../outside.png", above),
                ("page.html:4", "img/../../outside.png", above),
                ("page.html:5", "/root-only.png", "starts with \"/\""),
                ("page.html:6", ".hidden/style.css", "not uploaded"),
                ("page.html:7", ".secret.txt", "not uploaded"),
                ("page.html:8", "sub/.draft.html", "not uploaded"),
                ("page.html:9", "node_modules/lib/lib.js", "not uploaded"),
                ("page.html:10", "vendor/node_modules/x.js", "not uploaded"),
                ("page.html:11", "__MACOSX/a.png", "not uploaded"),
                ("page.html:12", "../site/ok.png", above),
            ],
        );

        let up = run("wrong-case", "page.html");
        assert_folder(&up, &["img/photo.png", "index.html"]);
        let case = "the case is different";
        assert_messages(
            &up.links,
            &[
                ("page.html:2", "img/Photo.png", case),
                ("page.html:3", "IMG/photo.png", case),
                ("page.html:4", "About.html", case),
                ("page.html:5", "css/Site.CSS", case),
            ],
        );
    }

    /// A copy of a fixture, to add the parts that are not in git.
    fn copy(case: &str) -> TempDir {
        fn copy_dir(from: &Path, to: &Path) {
            fs::create_dir_all(to).unwrap();
            for e in fs::read_dir(from).unwrap() {
                let e = e.unwrap();
                let dst = to.join(e.file_name());
                if e.file_type().unwrap().is_dir() {
                    copy_dir(&e.path(), &dst);
                } else {
                    fs::copy(e.path(), dst).unwrap();
                }
            }
        }
        let dir = TempDir::new().unwrap();
        copy_dir(&fixture(case), dir.path());
        dir
    }

    #[test]
    fn symlinks_are_not_followed() {
        let dir = copy("symlinks");
        let p = dir.path();
        #[cfg(unix)]
        let made = (|| {
            use std::os::unix::fs::symlink;
            symlink(p.join("ok.png"), p.join("link.png"))?;
            symlink(p.join("real"), p.join("linkdir"))?;
            symlink(p.join("real/page2.html"), p.join("linkpage.html"))
        })();
        #[cfg(windows)]
        let made = (|| {
            use std::os::windows::fs::{symlink_dir, symlink_file};
            symlink_file(p.join("ok.png"), p.join("link.png"))?;
            symlink_dir(p.join("real"), p.join("linkdir"))?;
            symlink_file(p.join("real/page2.html"), p.join("linkpage.html"))
        })();
        if made.is_err() {
            eprintln!("skipped: cannot make a symlink on this computer");
            return;
        }
        let up = check(&p.join("page.html"), false, false).unwrap();
        assert_folder(&up, &["index.html", "ok.png"]);
        assert_messages(
            &up.links,
            &[
                ("page.html:3", "link.png", "link"),
                ("page.html:4", "linkdir/a.png", "link"),
                ("page.html:5", "linkpage.html", "link"),
            ],
        );
    }

    #[test]
    fn secrets_are_found_in_every_linked_file() {
        let dir = copy("secret-in-js");
        let p = dir.path();
        // Built at run time, so that no scanner finds a token in this file.
        let line = format!("let t = \"ghp_{}\";", "a".repeat(36));
        fs::write(p.join("app.js"), format!("\n\n{line}")).unwrap();
        fs::write(p.join("other.js"), format!("\n\n{line}")).unwrap();
        fs::write(p.join("js/deep.js"), &line).unwrap();
        let files = ["app.js", "deep.html", "index.html", "js/deep.js"];

        let up = check(&p.join("page.html"), false, false).unwrap();
        assert_folder(&up, &files);
        assert_messages(
            &up.errors,
            &[
                ("app.js:3", "GitHub token", "--allow-secrets"),
                ("js/deep.js:1", "GitHub token", "--allow-secrets"),
            ],
        );

        let up = check(&p.join("page.html"), true, false).unwrap();
        assert_folder(&up, &files);
        assert!(up.errors.is_empty());
        assert_eq!(up.warnings.len(), 2);
    }

    #[test]
    fn limits_count_the_bundle_only() {
        let dir = fixture("limits");
        let bytes = ["page.html", "css/a.css", "img/p.png"]
            .iter()
            .map(|f| fs::metadata(dir.join(f)).unwrap().len())
            .sum::<u64>();
        let start = dir.join("page.html");
        let at =
            |bytes, entries| check_with(&start, &Limits { bytes, entries }, false, false).unwrap();

        let up = at(bytes, 5);
        assert_folder(&up, &["css/a.css", "img/p.png", "index.html"]);
        assert!(up.errors.is_empty(), "{:#?}", up.errors);
        assert_eq!(up.bytes, bytes);
        assert_eq!(at(bytes, 4).errors.len(), 1);
        assert_eq!(at(bytes - 1, 5).errors.len(), 1);
    }

    #[test]
    fn the_crawl_stops_at_the_limits_before_it_reads() {
        let dir = fixture("limits");
        let page = fs::metadata(dir.join("page.html")).unwrap().len();
        let b = find(
            &dir,
            "page.html",
            &Limits {
                bytes: page,
                entries: 10,
            },
        )
        .unwrap();
        assert_eq!(b.errors.len(), 1, "{:#?}", b.errors);
        // The page is read; the CSS file is over the limit, so it is not.
        assert!(b.read.contains_key("page.html"));
        assert!(!b.read.contains_key("css/a.css"));

        let b = find(
            &dir,
            "page.html",
            &Limits {
                bytes: 1,
                entries: 10,
            },
        )
        .unwrap();
        assert_eq!(b.errors.len(), 1);
        assert!(b.read.is_empty());
    }

    #[test]
    fn cycles_end() {
        let (tx, rx) = std::sync::mpsc::channel();
        std::thread::spawn(move || tx.send(run("cycles", "page.html")).unwrap());
        let up = rx
            .recv_timeout(std::time::Duration::from_secs(10))
            .expect("the crawl did not end");
        assert_folder(
            &up,
            &[
                "a.html",
                "b.html",
                "css/one.css",
                "css/two.css",
                "img/shared.png",
                "img/two.png",
                "index.html",
                "sub/c.html",
            ],
        );
        assert!(up.links.is_empty() && up.warnings.is_empty() && up.errors.is_empty());
    }

    #[test]
    fn a_folder_named_index_html_is_an_error() {
        // The page becomes index.html, so index.html/photo.png cannot be in the Site.
        let dir = TempDir::new().unwrap();
        fs::create_dir(dir.path().join("index.html")).unwrap();
        fs::write(dir.path().join("index.html/photo.png"), "x").unwrap();
        fs::write(
            dir.path().join("page.html"),
            "<img src=\"index.html/photo.png\">",
        )
        .unwrap();
        let up = check(&dir.path().join("page.html"), false, false).unwrap();
        assert_messages(
            &up.errors,
            &[("page.html:1", "index.html/photo.png", "index.html")],
        );
    }
}
