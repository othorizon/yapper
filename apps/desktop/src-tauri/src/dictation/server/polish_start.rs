//! Keep the uv child for each polish launch. Callers waiting on a failed launch can
//! return the transcript while the worker rebuilds that script's environment.
use super::{reusable, server_log, wait_until_ready, POLISH};
use crate::{
    paths,
    scripts::{self, Runner},
};
use std::fs::File;
use std::io::{Read, Seek, SeekFrom};
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::{
    atomic::{AtomicBool, Ordering},
    Arc, Mutex,
};
use std::time::{Duration, Instant};

#[derive(Clone, Default)]
pub struct PolishStart {
    exited: Arc<AtomicBool>,
}

impl PolishStart {
    pub fn ready(&self, timeout: Duration) -> bool {
        wait_until_ready(POLISH, timeout, || self.exited.load(Ordering::Acquire))
    }
}

struct Launches {
    current: Option<PolishStart>,
    last_repair: Option<Instant>,
}

static LAUNCHES: Mutex<Launches> = Mutex::new(Launches {
    current: None,
    last_repair: None,
});

fn command(
    runner: &Runner,
    args: &[String],
    environment: Option<&Path>,
) -> Result<Command, String> {
    let mut argv = runner.argv("polish.py", args).map_err(|e| e.message)?;
    if environment.is_some() {
        // uv run --active --script ... creates and syncs VIRTUAL_ENV using the normal wheel cache.
        argv.insert(2, "--active".into());
    }
    let mut cmd = scripts::command(&argv);
    if let Some(dir) = environment {
        cmd.env("VIRTUAL_ENV", dir);
    }
    cmd.env("BLURT_NO_DOWNLOAD", "1")
        .stdin(Stdio::null())
        .stdout(Stdio::null());
    Ok(cmd)
}

pub fn start_polish(runner: &Runner) -> Result<PolishStart, String> {
    let mut launches = LAUNCHES.lock().unwrap();
    if let Some(start) = &launches.current {
        // No run file yet: join the existing launch. Already exited: fail fast during repair.
        if start.exited.load(Ordering::Acquire) || !super::running(POLISH) {
            return Ok(start.clone());
        }
    }
    if reusable(POLISH) {
        return Ok(launches.current.clone().unwrap_or_default());
    }

    let home = paths::blurt_home();
    let environment = home.join("run").join("polish-venv");
    let args = [
        "serve".into(),
        "--parent".into(),
        std::process::id().to_string(),
    ];
    let mut cmd = command(
        runner,
        &args,
        environment
            .join(".verified")
            .is_file()
            .then_some(environment.as_path()),
    )?;
    let log = server_log(POLISH).ok();
    let log_offset = log
        .as_ref()
        .and_then(|f| f.metadata().ok())
        .map(|m| m.len());
    cmd.stderr(log.map(Stdio::from).unwrap_or_else(Stdio::null));
    let mut child = cmd.spawn().map_err(|e| e.to_string())?;
    let launch = PolishStart::default();
    launches.current = Some(launch.clone());
    let watched = launch.clone();
    let runner = runner.clone();
    std::thread::spawn(move || {
        let failed = child.wait().is_ok_and(|status| !status.success());
        watched.exited.store(true, Ordering::Release);

        let owns_launch = |state: &Launches| {
            state
                .current
                .as_ref()
                .is_some_and(|s| Arc::ptr_eq(&s.exited, &watched.exited))
        };
        let should_repair = failed
            && log_offset
                .is_some_and(|offset| missing_pyvenv(&home.join("logs/polish-serve.log"), offset));
        if should_repair {
            let mut state = LAUNCHES.lock().unwrap();
            if owns_launch(&state)
                && state
                    .last_repair
                    .is_none_or(|t| t.elapsed() >= Duration::from_secs(60))
            {
                state.last_repair = Some(Instant::now());
                drop(state);
                if let Err(error) = rebuild(&runner, &environment) {
                    use std::io::Write;
                    if let Ok(mut log) = server_log(POLISH) {
                        let _ = writeln!(log, "polish environment repair failed: {error}");
                    }
                }
            }
        }
        let mut state = LAUNCHES.lock().unwrap();
        if owns_launch(&state) {
            state.current = None;
        }
    });
    Ok(launch)
}

/// Only inspect bytes written since this launch. The OS suffix can use a non-UTF-8 code page.
fn missing_pyvenv(path: &Path, offset: u64) -> bool {
    let read = || -> std::io::Result<Vec<u8>> {
        let mut file = File::open(path)?;
        let start = offset.max(file.metadata()?.len().saturating_sub(8192));
        file.seek(SeekFrom::Start(start))?;
        let mut tail = Vec::new();
        file.take(8192).read_to_end(&mut tail)?;
        Ok(tail)
    };
    let message = b"failed to locate pyvenv.cfg";
    read().is_ok_and(|tail| {
        tail.windows(message.len())
            .any(|s| s.eq_ignore_ascii_case(message))
    })
}

fn rebuild(runner: &Runner, environment: &Path) -> Result<(), String> {
    // This directory belongs exclusively to Yapper's polish launcher. Never remove a path
    // discovered from uv, the user's active environment, or another script's shared cache.
    if environment.exists() {
        std::fs::remove_dir_all(environment).map_err(|e| e.to_string())?;
    }
    let mut cmd = command(runner, &["--help".into()], Some(environment))?;
    cmd.stderr(Stdio::piped());
    let child = cmd.spawn().map_err(|e| e.to_string())?;
    let (status, _, stderr) = scripts::wait(child, Duration::from_secs(120))?;
    if status == Some(0) && environment.join("pyvenv.cfg").is_file() {
        std::fs::write(environment.join(".verified"), b"").map_err(|e| e.to_string())
    } else {
        Err(format!("uv exited {status:?}. {}", stderr.trim()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;

    #[test]
    fn only_a_new_launcher_diagnostic_requests_repair() {
        let mut log = tempfile::NamedTempFile::new().unwrap();
        writeln!(log, "failed to locate pyvenv.cfg: old failure").unwrap();
        let offset = log.as_file().metadata().unwrap().len();
        writeln!(log, "a different failure").unwrap();
        assert!(!missing_pyvenv(log.path(), offset));
        log.write_all(b"failed to locate pyvenv.cfg: \xff\r\n")
            .unwrap();
        assert!(missing_pyvenv(log.path(), offset));
    }
}
