//! Device flow: poll until the Owner approves or denies. RFC 8628, section 3.5.

use std::time::{Duration, Instant};

use anyhow::{Result, bail};

use crate::client::{Poll, SavedKey};

const SLOW_DOWN_STEP: Duration = Duration::from_secs(5);
const MIN_INTERVAL: Duration = Duration::from_secs(1);

#[allow(dead_code)]
pub fn wait_for_key(
    interval: Duration,
    mut poll: impl FnMut() -> Result<Poll>,
    mut sleep: impl FnMut(Duration),
) -> Result<SavedKey> {
    let mut interval = interval.max(MIN_INTERVAL);
    loop {
        sleep(interval);
        match poll()? {
            Poll::Wait => {}
            Poll::SlowDown => interval += SLOW_DOWN_STEP,
            Poll::Approved(key) => return Ok(key),
            Poll::Denied => bail!("You denied the login."),
            Poll::Expired => bail!("The login code expired. Run: shelf login"),
        }
    }
}

/// Polls using adaptive pacing for long-polling servers: sends the first poll
/// right away, sleeps only the unused remainder of `interval` after `Poll::Wait`,
/// and still backs off by `SLOW_DOWN_STEP` on `Poll::SlowDown`.
pub fn wait_for_key_adaptive(
    interval: Duration,
    mut poll: impl FnMut() -> Result<Poll>,
    sleep: impl FnMut(Duration),
) -> Result<SavedKey> {
    wait_for_key_with_elapsed(
        interval,
        || {
            let started = Instant::now();
            let answer = poll()?;
            Ok((answer, started.elapsed()))
        },
        sleep,
    )
}

fn wait_for_key_with_elapsed(
    interval: Duration,
    mut poll: impl FnMut() -> Result<(Poll, Duration)>,
    mut sleep: impl FnMut(Duration),
) -> Result<SavedKey> {
    let mut interval = interval.max(MIN_INTERVAL);
    loop {
        let (answer, elapsed) = poll()?;
        match answer {
            Poll::Wait => {
                let remaining = interval.saturating_sub(elapsed);
                if !remaining.is_zero() {
                    sleep(remaining);
                }
            }
            Poll::SlowDown => {
                interval += SLOW_DOWN_STEP;
                sleep(interval);
            }
            Poll::Approved(key) => return Ok(key),
            Poll::Denied => bail!("You denied the login."),
            Poll::Expired => bail!("The login code expired. Run: shelf login"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn key() -> SavedKey {
        SavedKey {
            device_name: String::new(),
            key: "shelf_abc".into(),
            expires_at: 1_800_000_000,
        }
    }

    /// Runs wait_for_key with answers from the list. Gives the result and the sleeps.
    fn run(answers: Vec<Poll>) -> (Result<SavedKey>, Vec<u64>) {
        let mut answers = answers.into_iter();
        let mut sleeps = Vec::new();
        let got = wait_for_key(
            Duration::from_secs(5),
            || Ok(answers.next().expect("polled after the last answer")),
            |d| sleeps.push(d.as_secs()),
        );
        (got, sleeps)
    }

    #[test]
    fn waits_until_approved() {
        let (got, sleeps) = run(vec![Poll::Wait, Poll::Wait, Poll::Approved(key())]);
        assert_eq!(got.unwrap().key, "shelf_abc");
        assert_eq!(sleeps, [5, 5, 5]);
    }

    #[test]
    fn slow_down_adds_five_seconds() {
        let (got, sleeps) = run(vec![
            Poll::SlowDown,
            Poll::Wait,
            Poll::SlowDown,
            Poll::Approved(key()),
        ]);
        assert!(got.is_ok());
        assert_eq!(sleeps, [5, 10, 10, 15]);
    }

    #[test]
    fn denied_and_expired_stop_with_an_error() {
        let (got, _) = run(vec![Poll::Wait, Poll::Denied]);
        assert!(got.err().unwrap().to_string().contains("denied"));
        let (got, _) = run(vec![Poll::Expired]);
        assert!(got.err().unwrap().to_string().contains("expired"));
    }

    #[test]
    fn zero_interval_still_waits() {
        let mut sleeps = Vec::new();
        let mut answers = vec![Poll::Wait, Poll::Approved(key())].into_iter();
        wait_for_key(
            Duration::ZERO,
            || Ok(answers.next().unwrap()),
            |d| sleeps.push(d),
        )
        .unwrap();
        assert!(sleeps.iter().all(|d| *d >= Duration::from_secs(1)));
    }

    /// Runs wait_for_key_with_elapsed with (answer, elapsed) pairs.
    fn run_adaptive(answers: Vec<(Poll, Duration)>) -> (Result<SavedKey>, Vec<Duration>) {
        let mut answers = answers.into_iter();
        let mut sleeps = Vec::new();
        let got = wait_for_key_with_elapsed(
            Duration::from_secs(5),
            || Ok(answers.next().expect("polled after the last answer")),
            |d| sleeps.push(d),
        );
        (got, sleeps)
    }

    #[test]
    fn adaptive_long_poll_skips_extra_sleep() {
        let (got, sleeps) = run_adaptive(vec![
            (Poll::Wait, Duration::from_secs(20)),
            (Poll::Approved(key()), Duration::from_secs(3)),
        ]);
        assert_eq!(got.unwrap().key, "shelf_abc");
        assert!(sleeps.is_empty(), "expected 0s extra sleep, got {sleeps:?}");
    }

    #[test]
    fn adaptive_short_wait_sleeps_remaining_interval() {
        let (got, sleeps) = run_adaptive(vec![
            (Poll::Wait, Duration::from_secs(3)),
            (Poll::Approved(key()), Duration::from_secs(1)),
        ]);
        assert_eq!(got.unwrap().key, "shelf_abc");
        assert_eq!(sleeps, [Duration::from_secs(2)]);
    }

    #[test]
    fn adaptive_legacy_server_sleeps_full_interval() {
        let (got, sleeps) = run_adaptive(vec![
            (Poll::Wait, Duration::ZERO),
            (Poll::Wait, Duration::from_millis(5)),
            (Poll::Approved(key()), Duration::ZERO),
        ]);
        assert_eq!(got.unwrap().key, "shelf_abc");
        assert_eq!(
            sleeps,
            [Duration::from_secs(5), Duration::from_millis(4_995)]
        );
    }

    #[test]
    fn adaptive_slow_down_adds_five_seconds() {
        let (got, sleeps) = run_adaptive(vec![
            (Poll::SlowDown, Duration::ZERO),
            (Poll::Wait, Duration::ZERO),
            (Poll::SlowDown, Duration::ZERO),
            (Poll::Approved(key()), Duration::ZERO),
        ]);
        assert!(got.is_ok());
        assert_eq!(
            sleeps,
            [
                Duration::from_secs(10),
                Duration::from_secs(10),
                Duration::from_secs(15),
            ]
        );
    }

    #[test]
    fn adaptive_denied_expired_and_zero_interval() {
        let (got, _) = run_adaptive(vec![(Poll::Denied, Duration::ZERO)]);
        assert!(got.err().unwrap().to_string().contains("denied"));

        let (got, _) = run_adaptive(vec![(Poll::Expired, Duration::ZERO)]);
        assert!(got.err().unwrap().to_string().contains("expired"));

        let mut sleeps = Vec::new();
        let mut answers = vec![
            (Poll::Wait, Duration::ZERO),
            (Poll::Approved(key()), Duration::ZERO),
        ]
        .into_iter();
        wait_for_key_with_elapsed(
            Duration::ZERO,
            || Ok(answers.next().unwrap()),
            |d| sleeps.push(d),
        )
        .unwrap();
        assert_eq!(sleeps, [Duration::from_secs(1)]);
    }

    #[test]
    fn client_poll_sends_prefer_wait_header() {
        use std::io::{BufRead, BufReader, Read, Write};
        use std::net::TcpListener;
        use std::thread;

        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();

        let server = thread::spawn(move || {
            let (stream, _) = listener.accept().unwrap();
            let mut reader = BufReader::new(stream.try_clone().unwrap());
            let mut headers = Vec::new();
            let mut content_len = 0usize;
            loop {
                let mut line = String::new();
                reader.read_line(&mut line).unwrap();
                if line == "\r\n" || line.is_empty() {
                    break;
                }
                if let Some((name, value)) = line.split_once(':')
                    && name.trim().eq_ignore_ascii_case("content-length")
                {
                    content_len = value.trim().parse().unwrap_or(0);
                }
                headers.push(line);
            }
            let mut body = vec![0u8; content_len];
            reader.read_exact(&mut body).unwrap();

            let resp_body =
                r#"{"status":"approved","key":"shelf_xyz","device_name":"laptop","expires_at":1}"#;
            let resp = format!(
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nPreference-Applied: wait=20\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                resp_body.len(),
                resp_body
            );
            let mut writer = stream;
            writer.write_all(resp.as_bytes()).unwrap();
            (headers, String::from_utf8(body).unwrap())
        });

        let client = crate::client::Client::new(&format!("http://{addr}")).unwrap();
        let saved = wait_for_key_adaptive(
            Duration::from_secs(5),
            || client.poll("dev-code-123"),
            |_| {},
        )
        .unwrap();
        assert_eq!(saved.key, "shelf_xyz");

        let (headers, body) = server.join().unwrap();
        assert!(
            headers.iter().any(|h| {
                h.split_once(':').is_some_and(|(k, v)| {
                    k.trim().eq_ignore_ascii_case("prefer") && v.trim() == "wait=20"
                })
            }),
            "missing Prefer: wait=20 header in {headers:?}"
        );
        assert!(body.contains("dev-code-123"), "unexpected body {body}");
    }
}
