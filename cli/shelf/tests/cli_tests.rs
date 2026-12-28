//! Runs the built shelf binary on the cases in tests/cmd. Each <case>.trycmd
//! holds the commands and the expected output; <case>.in/ is the folder they
//! run in. To update the expected output: TRYCMD=overwrite cargo test --test cli_tests

#[test]
fn cli_tests() {
    // A server that does not answer, so `shelf check` never uses a real key or server.
    trycmd::TestCases::new()
        .env("SHELF_URL", "http://127.0.0.1:9")
        .env("SHELF_KEY", "shelf_test_key")
        .case("tests/cmd/**/*.trycmd");
}
