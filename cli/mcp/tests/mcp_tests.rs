use std::process::Command;

#[test]
fn mcp_reads_dotenv() {
    let dir = tempfile::tempdir().unwrap();
    // A bad address makes the command stop before it listens.
    std::fs::write(
        dir.path().join(".env"),
        "OWNER_GITHUB_ID=1\nSHELF_MCP_BIND=bad\n",
    )
    .unwrap();
    let out = Command::new(env!("CARGO_BIN_EXE_shelf-mcp"))
        .current_dir(dir.path())
        .env_remove("OWNER_GITHUB_ID")
        .env_remove("SHELF_MCP_BIND")
        .output()
        .unwrap();
    let err = String::from_utf8_lossy(&out.stderr);
    assert!(err.contains("SHELF_MCP_BIND"), "{err}");
}

#[test]
fn arguments_never_start_the_server() {
    for (args, code, stdout, stderr) in [
        (&["--help"][..], 0, "Usage: shelf-mcp", ""),
        (&["-h"], 0, "Usage: shelf-mcp", ""),
        (&["--bogus"], 2, "", "unexpected argument '--bogus'"),
        (&["mcp", "--help"], 2, "", "unexpected argument 'mcp'"),
    ] {
        // A bad address: if the arguments are ignored, the command still stops.
        let out = Command::new(env!("CARGO_BIN_EXE_shelf-mcp"))
            .args(args)
            .env("SHELF_MCP_BIND", "bad")
            .output()
            .unwrap();
        let text = |bytes: &[u8]| String::from_utf8_lossy(bytes).into_owned();
        let (out_text, err_text) = (text(&out.stdout), text(&out.stderr));
        assert_eq!(out.status.code(), Some(code), "{args:?}: {err_text}");
        assert!(out_text.contains(stdout), "{args:?}: {out_text}");
        assert!(err_text.contains(stderr), "{args:?}: {err_text}");
        assert_eq!(out_text.is_empty(), code != 0, "{args:?}: {out_text}");
        assert_eq!(err_text.is_empty(), code == 0, "{args:?}: {err_text}");
    }
}
