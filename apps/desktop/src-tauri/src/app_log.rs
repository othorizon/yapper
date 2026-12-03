//! Persistent file logger for Yapper desktop (`~/.yapper/logs/yapper.log`), mirroring macOS `AppLogFile`.
//! Rotates once the active log exceeds 5 MiB so diagnostics remain bounded on disk.

use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::PathBuf;
use std::sync::Mutex;

use chrono::Utc;

use crate::paths;

const MAX_BYTES: u64 = 5 * 1024 * 1024;
static LOCK: Mutex<()> = Mutex::new(());

pub fn log_path() -> PathBuf {
    paths::blurt_home().join("logs").join("yapper.log")
}

pub fn info(tag: &str, message: &str) {
    write("INFO", tag, message);
}

pub fn error(tag: &str, message: &str) {
    write("ERROR", tag, message);
}

fn write(level: &str, tag: &str, message: &str) {
    let _g = LOCK.lock().unwrap_or_else(|e| e.into_inner());
    let path = log_path();
    if let Some(dir) = path.parent() {
        let _ = fs::create_dir_all(dir);
    }
    if let Ok(meta) = fs::metadata(&path) {
        if meta.len() >= MAX_BYTES {
            let backup = path.with_extension("log.1");
            let _ = fs::remove_file(&backup);
            let _ = fs::rename(&path, &backup);
        }
    }
    let ts = Utc::now().format("%Y-%m-%dT%H:%M:%SZ");
    let clean = message.replace('\r', " ").replace('\n', " ");
    let line = format!("[{ts}] [{level}] [{tag}] {clean}\n");
    if let Ok(mut f) = OpenOptions::new().create(true).append(true).open(&path) {
        let _ = f.write_all(line.as_bytes());
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn writes_structured_line() {
        let dir = tempfile::tempdir().unwrap();
        let prev = std::env::var_os("BLURT_HOME");
        std::env::set_var("BLURT_HOME", dir.path());
        error("team-sync", "push 01TEST failed: unreadable\nattachment");
        let text = fs::read_to_string(log_path()).unwrap();
        match prev {
            Some(v) => std::env::set_var("BLURT_HOME", v),
            None => std::env::remove_var("BLURT_HOME"),
        }
        assert!(text.contains("[ERROR] [team-sync] push 01TEST failed: unreadable attachment"));
    }
}
