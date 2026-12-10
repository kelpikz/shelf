//! Link warnings are grouped by file: a header with the count, the first 5,
//! then "and N more". --verbose shows all.

use std::path::Path;
use std::process::Command;

fn check(path: &str, verbose: bool) -> String {
    let path = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures/warnings")
        .join(path);
    let mut cmd = Command::new(env!("CARGO_BIN_EXE_shelf"));
    cmd.arg("check").arg(path).env("NO_COLOR", "1");
    if verbose {
        cmd.arg("--verbose");
    }
    let out = cmd.output().unwrap();
    assert!(out.status.success(), "{out:?}");
    String::from_utf8_lossy(&out.stderr).into_owned() + &String::from_utf8_lossy(&out.stdout)
}

/// The text shows each item, in this order.
fn assert_order(text: &str, items: &[&str]) {
    let mut from = 0;
    for item in items {
        let at = text[from..]
            .find(item)
            .unwrap_or_else(|| panic!("{item:?} not in order in:\n{text}"));
        from += at + item.len();
    }
}

#[test]
fn a_file_shows_its_count_and_the_first_five() {
    let out = check("many-in-one-file", false);
    assert_order(
        &out,
        &[
            "index.html: 32 link warnings",
            "index.html:2: missing/m01.png",
            "index.html:6: missing/m05.png",
            "and 27 more",
        ],
    );
    assert!(!out.contains("index.html:7:"), "{out}");

    let out = check("many-in-one-file", true);
    assert_order(
        &out,
        &["index.html:31:", "index.html:34:", "index.html:35:"],
    );
    assert!(!out.contains("more"), "{out}");
}

#[test]
fn five_show_with_no_more_line_and_six_show_five() {
    let out = check("boundary", false);
    assert_order(
        &out,
        &[
            "five.html: 5 link warnings",
            "five.html:6:",
            "six.html: 6 link warnings",
            "six.html:6:",
            "and 1 more",
        ],
    );
    assert_eq!(out.matches("more").count(), 1, "{out}");
    assert!(!out.contains("six.html:7:"), "{out}");
    assert!(check("boundary", true).contains("six.html:7:"));
}

#[test]
fn each_file_has_its_own_group_in_name_order() {
    let out = check("several-files", false);
    assert_order(
        &out,
        &[
            "a.html: 2 link warnings",
            "css/site.css: 3 link warnings",
            "index.html: 3 link warnings",
            "sub/b.html: 4 link warnings",
            "sub/b.html:5: ../about",
        ],
    );
    assert!(!out.contains("more"), "{out}");

    let out = check("per-file-limit", false);
    assert_order(
        &out,
        &[
            "css/site.css: 7 link warnings",
            "and 2 more",
            "index.html: 6 link warnings",
            "and 1 more",
            "other.html: 5 link warnings",
            "other.html:6:",
        ],
    );
    assert_eq!(out.matches("more").count(), 2, "{out}");
}

#[test]
fn one_file_and_bundle_warnings_are_grouped_too() {
    let out = check("one-file-many/page.html", false);
    assert_order(&out, &["page.html: 8 link warnings", "and 3 more"]);

    // The start page keeps its own name in the warnings, not index.html.
    let out = check("bundle-grouping/page.html", false);
    assert_order(
        &out,
        &[
            "css/site.css: 1 link warning\n",
            "page.html: 2 link warnings",
            "page.html:5: /root.png",
            "pages/long.html: 7 link warnings",
            "and 2 more",
        ],
    );
}
