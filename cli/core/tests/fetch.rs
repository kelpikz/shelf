#[path = "../../tests/support.rs"]
mod support;

use shelf_core::checks::{DEFAULT_LIMITS, Limits, validate_relative_name};
use shelf_core::client::{ApiError, Client, SiteKind};
use shelf_core::unpack;
use std::io::{copy, sink};
use std::time::Duration;
use support::*;
use tar::{Builder, Header};

const TIMEOUT: Duration = Duration::from_secs(5);

#[test]
fn reads_pages_and_streams_and_preserves_folder_errors() {
    let base = server(vec![
        ("limits", limits()),
        (
            "sites/news/files?folder=a%2Fb&cursor=a%2Fb%2Fa&limit=1",
            page("a/b/c", ""),
        ),
        ("sites/news/files/a/b%20%23%3F%25", file(b"ok")),
        (
            "sites/news/files/a",
            reply(
                404,
                "application/json",
                br#"{"error":{"code":"is_a_folder","message":"folder"}}"#,
                "",
            ),
        ),
        ("sites/news/archive?folder=a", archive("folder", b"bytes")),
    ]);
    let client = Client::new(&base.url).unwrap();
    client.limits("test").unwrap();
    let list = client
        .list_files("test", "news", Some("a/b"), Some("a/b/a"), Some(1))
        .unwrap();
    assert!(list.site.archived);
    assert_eq!(list.etag, "\"v1\"");
    assert_eq!(list.files[0].name, "a/b/c");
    assert!(list.next_cursor.is_none());
    let mut f = client
        .fetch_file("test", "news", "a/b #?%", TIMEOUT)
        .unwrap();
    assert_eq!(
        (f.kind, f.size, f.etag.as_str()),
        (SiteKind::Folder, 2, "\"v1\"")
    );
    assert_eq!(std::io::read_to_string(&mut f.reader).unwrap(), "ok");
    let err = client
        .fetch_file("test", "news", "a", TIMEOUT)
        .err()
        .unwrap();
    let api = err.downcast_ref::<ApiError>().unwrap();
    assert_eq!((api.status, api.code.as_str()), (404, "is_a_folder"));
    let a = client
        .fetch_archive("test", "news", Some("a"), TIMEOUT)
        .unwrap();
    assert_eq!((a.kind, a.etag.as_str()), (SiteKind::Folder, "\"v1\""));
    assert_eq!(std::io::read_to_string(a.reader).unwrap(), "bytes");
}

#[test]
fn refuses_bad_responses() {
    let base = server(vec![
        ("sites/news/files", page("../x", "")),
        ("sites/news/files", page("a", "wrong")),
        ("sites/news/files", page_with_etag("a", "", "")),
        ("sites/news/archive", file(b"x")),
        (
            "sites/news/archive",
            reply(
                200,
                "application/gzip",
                b"",
                "ETag: \"v1\"\r\nX-Shelf-Site-Kind: folder\r\nContent-Encoding: gzip\r\n",
            ),
        ),
        ("sites/news/files/x", archive("folder", b"")),
    ]);
    let client = Client::new(&base.url).unwrap();
    for _ in 0..3 {
        assert!(client.list_files("test", "news", None, None, None).is_err());
    }
    for _ in 0..2 {
        assert!(client.fetch_archive("test", "news", None, TIMEOUT).is_err());
    }
    assert!(client.fetch_file("test", "news", "x", TIMEOUT).is_err());
}

fn visit(data: &[u8], limits: Limits, folder: Option<&str>) -> anyhow::Result<Vec<String>> {
    let mut names = vec![];
    unpack::visit(
        data,
        limits,
        SiteKind::Folder,
        folder,
        unpack::Destination::Disk,
        |entry, read| {
            names.push(entry.local.to_owned());
            copy(read, &mut sink())?;
            Ok(())
        },
    )?;
    Ok(names)
}

fn raw(name: &str, kind: u8) -> Vec<u8> {
    let mut tar = Builder::new(flate2::write::GzEncoder::new(
        vec![],
        flate2::Compression::fast(),
    ));
    let mut h = Header::new_gnu();
    h.as_mut_bytes()[..name.len()].copy_from_slice(name.as_bytes());
    h.set_entry_type(tar::EntryType::new(kind));
    h.set_size(0);
    h.set_cksum();
    tar.append(&h, &[][..]).unwrap();
    tar.into_inner().unwrap().finish().unwrap()
}

#[test]
fn names_and_types_cannot_escape_or_alias_files() {
    for name in [
        "",
        "/x",
        "a/",
        "a//b",
        "a/./b",
        "../x",
        "a/.x",
        "a/node_modules/x",
        "a\\b",
        "x:y",
        "a\x1f",
        "a\x7f",
        "a\u{0085}",
        &"x".repeat(256),
        &("d/".repeat(16) + "x"),
        &("data/".repeat(210)),
    ] {
        assert!(validate_relative_name(name).is_err(), "{name}");
        if name.len() < 100 {
            assert!(
                visit(&raw(name, b'0'), DEFAULT_LIMITS, None).is_err(),
                "{name}"
            );
        }
    }
    for name in [
        "CON",
        "a/nUl.txt",
        "aux",
        "PRN",
        "COM0",
        "data/lpt0.txt",
        "Com9.tar.gz",
        "Lpt1",
        "x./y",
        "a ",
    ] {
        assert!(
            visit(&raw(name, b'0'), DEFAULT_LIMITS, None).is_err(),
            "{name}"
        );
    }
    for kind in b"1234567SZ" {
        assert!(visit(&raw("x", *kind), DEFAULT_LIMITS, None).is_err());
    }
    for (a, b) in [
        ("a", "a"),
        ("a", "A"),
        ("A/x", "a/y"),
        ("a", "a/b"),
        ("a/b", "a"),
    ] {
        assert!(visit(&gzip(&[(a, b""), (b, b"")]), DEFAULT_LIMITS, None).is_err());
    }
}

#[test]
fn extended_names_follow_the_same_path_rules() {
    let pax = |key: &str, name: &str| {
        let mut tar = Builder::new(flate2::write::GzEncoder::new(
            vec![],
            flate2::Compression::fast(),
        ));
        tar.append_pax_extensions([(key, name.as_bytes())]).unwrap();
        let mut h = Header::new_ustar();
        h.set_size(0);
        tar.append_data(&mut h, "placeholder", &[][..]).unwrap();
        tar.into_inner().unwrap().finish().unwrap()
    };
    let name = format!("data/{}.txt", "é".repeat(100));
    for data in [pax("path", &name), gzip(&[(&name, b"")])] {
        assert_eq!(visit(&data, DEFAULT_LIMITS, None).unwrap(), [name.as_str()]);
    }
    assert!(visit(&pax("path", "../escape"), DEFAULT_LIMITS, None).is_err());
    assert!(visit(&pax("GNU.sparse.size", "10"), DEFAULT_LIMITS, None).is_err());
}

#[test]
fn in_memory_archives_still_reject_unsafe_and_conflicting_names() {
    for (a, b) in [("x", "x"), ("x", "x/y"), ("x/y", "x"), ("x", "a/.hidden")] {
        let data = gzip(&[(a, b""), (b, b"")]);
        assert!(
            unpack::visit(
                &data[..],
                DEFAULT_LIMITS,
                SiteKind::Folder,
                None,
                unpack::Destination::Memory,
                |_, _| Ok(())
            )
            .is_err()
        );
    }
}

#[test]
fn only_a_requested_folder_can_have_an_empty_archive() {
    let data = gzip(&[]);
    assert!(
        visit(&data, DEFAULT_LIMITS, Some("empty"))
            .unwrap()
            .is_empty()
    );
    assert!(visit(&data, DEFAULT_LIMITS, None).is_err());
    assert!(
        unpack::visit(
            &data[..],
            DEFAULT_LIMITS,
            SiteKind::File,
            None,
            unpack::Destination::Disk,
            |_, _| Ok(())
        )
        .is_err()
    );
    assert!(visit(&data[..data.len() - 8], DEFAULT_LIMITS, Some("empty")).is_err());
}

#[test]
fn checks_prefix_counts_expansion_and_the_gzip_trailer() {
    let mut data = gzip(&[("a/b/x", b"ok"), ("a/b/y", b"ok")]);
    let limits = Limits {
        bytes: 4,
        entries: 4,
        ..DEFAULT_LIMITS
    };
    assert_eq!(visit(&data, limits, Some("a/b")).unwrap(), ["x", "y"]);
    assert!(visit(&data, limits, Some("a/c")).is_err());
    assert!(
        visit(
            &data,
            Limits {
                entries: 3,
                ..limits
            },
            None
        )
        .is_err()
    );
    assert!(visit(&data, Limits { bytes: 3, ..limits }, None).is_err());
    assert!(visit(&gzip(&[("x", &vec![0; 1 << 20])]), limits, None).is_err());
    let end = data.len() - 8;
    assert!(visit(&data[..end], limits, None).is_err());
    data[end] ^= 1;
    assert!(visit(&data, limits, None).is_err());
}
