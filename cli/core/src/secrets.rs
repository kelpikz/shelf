//! Secret check: well-known key and token formats in the files of an upload,
//! from the Gitleaks default rules. A match gives the rule, the file, and the
//! line, never the secret.

use std::sync::LazyLock;

use regex::bytes::Regex;

/// (rule name, pattern). Patterns follow gitleaks.toml (ids in the comments),
/// without its end-of-token checks. Stripe test keys are left out.
const RULES: [(&str, &str); 9] = [
    // private-key
    (
        "a private key",
        r"(?i)-----BEGIN[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----[\s\S-]{64,}?KEY(?: BLOCK)?-----",
    ),
    // aws-access-token
    (
        "an AWS access key",
        r"\b(?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[A-Z2-7]{16}\b",
    ),
    // github-pat, github-oauth, github-app-token, github-refresh-token,
    // github-fine-grained-pat
    (
        "a GitHub token",
        r"(?:ghp|gho|ghu|ghs|ghr)_[0-9a-zA-Z]{36}|github_pat_\w{82}",
    ),
    // stripe-access-token
    (
        "a Stripe key",
        r"\b(?:sk|rk)_(?:live|prod)_[a-zA-Z0-9]{10,99}",
    ),
    // slack-bot-token, slack-user-token, slack-app-token
    (
        "a Slack token",
        r"xoxb-[0-9]{10,13}-[0-9]{10,13}[a-zA-Z0-9-]*|xox[pe](?:-[0-9]{10,13}){3}-[a-zA-Z0-9-]{28,34}|(?i:xapp-\d-[A-Z0-9]+-\d+-[a-z0-9]+)",
    ),
    // slack-webhook-url
    (
        "a Slack webhook",
        r"hooks\.slack\.com/(?:services|workflows|triggers)/[A-Za-z0-9+/]{43,56}",
    ),
    // openai-api-key. T3BlbkFJ is "OpenAI" in base64.
    (
        "an OpenAI key",
        r"sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{58,74}T3BlbkFJ[A-Za-z0-9_-]{58,74}|sk-[a-zA-Z0-9]{20}T3BlbkFJ[a-zA-Z0-9]{20}",
    ),
    // anthropic-api-key, anthropic-admin-api-key
    (
        "an Anthropic key",
        r"sk-ant-(?:api03|admin01)-[a-zA-Z0-9_-]{93}AA",
    ),
    // Not from gitleaks.toml: shelf's own CLI key, "shelf_" and 32 random
    // bytes in base64url (server/internal/auth).
    ("a shelf CLI key", r"\bshelf_[A-Za-z0-9_-]{43}"),
];

static COMPILED: LazyLock<Vec<(&str, Regex)>> = LazyLock::new(|| {
    RULES
        .iter()
        .map(|&(name, re)| (name, Regex::new(re).unwrap()))
        .collect()
});

/// The limits of one report, for all the files together.
const MAX_MATCHES: usize = 20;
const MAX_REPORT_BYTES: usize = 8 * 1024;

/// "file:line: ..." for each match in the files. data[i] is the content of
/// files[i]. Stops at the first match over a limit and adds one last line.
pub fn check(files: &[String], data: &[impl AsRef<[u8]>]) -> Vec<String> {
    let mut found = Vec::new();
    let mut bytes = 0;
    for (f, data) in files.iter().zip(data) {
        for (line, rule) in find(data.as_ref()) {
            let text = format!("{f}:{line}: this looks like {rule}.");
            bytes += text.len();
            if found.len() == MAX_MATCHES || bytes > MAX_REPORT_BYTES {
                found.push("More secret matches were omitted.".into());
                return found;
            }
            found.push(text);
        }
    }
    found
}

/// (line, rule name) for each match, in the order of the rules. Lazy, so the
/// scan stops when the caller does.
fn find(data: &[u8]) -> impl Iterator<Item = (usize, &'static str)> {
    COMPILED.iter().flat_map(move |(name, re)| {
        let (mut last, mut line) = (0, 1);
        re.find_iter(data).map(move |m| {
            // Count from the last match only, so a rule reads the data once.
            line += data[last..m.start()]
                .iter()
                .filter(|&&b| b == b'\n')
                .count();
            last = m.start();
            (line, *name)
        })
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    // Test values are built at run time, so that no scanner (GitHub push
    // protection, for example) finds a token in this file.

    #[test]
    fn find_matches_each_rule() {
        let hits = [
            (
                "a private key",
                format!(
                    "-----BEGIN RSA {0}-----\n{1}\n-----END RSA {0}-----",
                    "PRIVATE KEY",
                    "A".repeat(64)
                ),
            ),
            ("an AWS access key", format!("AKIA{}", "Q".repeat(16))),
            ("a GitHub token", format!("ghp_{}", "a".repeat(36))),
            ("a GitHub token", format!("github_pat_{}", "a".repeat(82))),
            ("a Stripe key", format!("sk_live_{}", "a".repeat(24))),
            (
                "a Slack token",
                format!("xoxb-{}-{}-abc", "1".repeat(12), "2".repeat(12)),
            ),
            (
                "a Slack webhook",
                format!("https://hooks.slack.com/services/{}", "A".repeat(44)),
            ),
            (
                "an OpenAI key",
                format!("sk-proj-{}T3BlbkFJ{}", "a".repeat(58), "b".repeat(58)),
            ),
            (
                "an Anthropic key",
                format!("sk-ant-api03-{}AA", "a".repeat(93)),
            ),
            ("a shelf CLI key", format!("shelf_{}", "a".repeat(43))),
        ];
        for (rule, value) in hits {
            let text = format!("x\nconst k = \"{value}\";\n");
            let found: Vec<_> = find(text.as_bytes()).collect();
            assert_eq!(found, [(2, rule)], "{rule}");
        }
    }

    #[test]
    fn find_ignores_near_misses() {
        let misses = [
            "-----BEGIN PUBLIC KEY-----".to_string(),
            format!("AKIA{}", "Q".repeat(15)),
            format!("ghp_{}", "a".repeat(35)),
            format!("sk_test_{}", "a".repeat(24)), // a Stripe test key
            format!("sk-{}", "a".repeat(48)),      // no OpenAI marker
            "shelf_upload_button".to_string(),
        ];
        for value in misses {
            assert!(find(value.as_bytes()).next().is_none(), "{value}");
        }
    }

    #[test]
    fn check_gives_the_line_of_each_match() {
        let github = format!("ghp_{}", "a".repeat(36));
        let aws = format!("AKIA{}", "Q".repeat(16));
        // Two matches on one line, and a second rule that starts at line 1 again.
        let text = format!("{github} {github}\n{aws}\n\n{github}\n");
        assert_eq!(
            check(&["a".into(), "b".into()], &[text, github]),
            [
                "a:2: this looks like an AWS access key.",
                "a:1: this looks like a GitHub token.",
                "a:1: this looks like a GitHub token.",
                "a:4: this looks like a GitHub token.",
                "b:1: this looks like a GitHub token.",
            ]
        );
    }

    #[test]
    fn check_limits_the_report() {
        const OMITTED: &str = "More secret matches were omitted.";
        let lines = |n| format!("ghp_{}\n", "a".repeat(36)).repeat(n);

        let found = check(&["a".into()], &[lines(20)]);
        assert_eq!(found.len(), 20);
        assert!(found[19].starts_with("a:20: "));

        // The limit is for all the files, not for each file.
        for data in [vec![lines(500)], vec![lines(20), lines(1)]] {
            let names = vec!["a".to_string(); data.len()];
            let found = check(&names, &data);
            assert_eq!(found.len(), 21);
            assert!(found[19].starts_with("a:20: "));
            assert_eq!(found[20], OMITTED);
        }

        // Long file names reach the byte limit first.
        let found = check(&["a".repeat(1024)], &[lines(500)]);
        assert!(found.len() > 1 && found.len() < 21, "{}", found.len());
        assert!(found.concat().len() <= 8 * 1024 + OMITTED.len());
        assert_eq!(found.last().unwrap(), OMITTED);
    }
}
