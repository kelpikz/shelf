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
    let out = Command::new(env!("CARGO_BIN_EXE_shelf"))
        .arg("mcp")
        .current_dir(dir.path())
        .env_remove("OWNER_GITHUB_ID")
        .env_remove("SHELF_MCP_BIND")
        .output()
        .unwrap();
    let err = String::from_utf8_lossy(&out.stderr);
    assert!(err.contains("SHELF_MCP_BIND"), "{err}");
}
