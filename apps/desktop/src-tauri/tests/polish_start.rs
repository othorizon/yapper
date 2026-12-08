//! Run with cargo test --test polish_start. Requires uv and a local Python >= 3.10.
//! This integration test has its own process so its app home and uv cache are private.
#![cfg(any(windows, target_os = "linux"))]

use blurt_desktop_lib::{dictation::server, paths, scripts::Runner};
use serde_json::json;
use std::{
    fs,
    path::{Path, PathBuf},
    process::Command,
    time::{Duration, Instant},
};

#[test]
fn failed_polish_returns_before_repair_then_uses_the_rebuilt_environment() {
    let Some(uv) = paths::uv() else {
        eprintln!("Skipping polish environment test: uv is not installed");
        return;
    };
    let temp = tempfile::tempdir().unwrap();
    let home = temp.path();
    let script = home.join("polish.py");
    let production = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../skills/blurt/scripts/polish.py")
        .canonicalize()
        .unwrap();
    std::env::set_var("YAPPER_HOME", home);
    std::env::set_var("UV_CACHE_DIR", home.join("uv-cache"));
    std::env::set_var("UV_OFFLINE", "1");
    std::env::set_var("UV_PYTHON_DOWNLOADS", "never");
    std::env::set_var("TEST_POLISH_SCRIPT", production);
    std::env::set_var("PYTHONDONTWRITEBYTECODE", "1");
    std::env::set_var("PYTHONIOENCODING", "utf-8");
    // Only the PEP 723 metadata and the startup fault are fixtures. After recovery
    // the real polish.py handles the IPC requests. No model or wheels are needed.
    fs::write(
        &script,
        r#"# /// script
# requires-python = ">=3.10"
# dependencies = []
# ///
import os, runpy, sys, time
from pathlib import Path
home = Path(os.environ["YAPPER_HOME"])
if sys.argv[1] == "locate":
    print(sys.prefix)
    sys.exit()
if (Path(sys.prefix) / "test-fault").exists() or (Path(sys.executable).parent.parent / "test-fault").exists():
    # Reproduces the reported Windows launcher diagnostic without deleting
    # pyvenv.cfg, because newer uv versions (0.13+) probe the Windows venv
    # launcher and silently recreate a cached script environment when
    # pyvenv.cfg is missing.
    sys.stderr.buffer.write(b"failed to locate pyvenv.cfg: \xff\n")
    sys.exit(1)
if sys.argv[1] == "--help":
    with (home / "repairs").open("a") as log:
        log.write("repair\n")
    for _ in range(200):
        if (home / "resume").exists():
            break
        time.sleep(0.05)
production = Path(os.environ["TEST_POLISH_SCRIPT"])
if sys.argv[1] == "serve":
    sys.path.insert(0, str(production.parent))
    import polish_cloud
    def reply(url, body, headers, timeout):
        # Team polish goes to the server's semantic endpoint (since bf6b0bb7), which returns the text directly.
        assert url == "https://fixture.invalid/api/v1/dictation/polish", url
        return {"ok": True, "text": "现在测试自动修复。"}
    polish_cloud._send = reply
runpy.run_path(str(production), run_name="__main__")
"#,
    )
    .unwrap();

    let locate = Command::new(&uv)
        .args(["run", "--script"])
        .arg(&script)
        .arg("locate")
        .output()
        .unwrap();
    assert!(
        locate.status.success(),
        "{}",
        String::from_utf8_lossy(&locate.stderr)
    );
    let broken = PathBuf::from(String::from_utf8(locate.stdout).unwrap().trim());
    assert!(broken.starts_with(home.join("uv-cache")));
    fs::write(broken.join("test-fault"), "").unwrap();

    let runner = Runner {
        scripts: Some(home.to_owned()),
        uv: Some(uv),
    };
    let before = Instant::now();
    assert!(!server::start_polish(&runner)
        .unwrap()
        .ready(Duration::from_secs(20)));
    eprintln!("polish fell back after {:?}", before.elapsed());
    assert!(
        before.elapsed() < Duration::from_secs(5),
        "failure took {:?}",
        before.elapsed()
    );
    let wait = Instant::now();
    while !home.join("repairs").is_file() && wait.elapsed() < Duration::from_secs(10) {
        std::thread::sleep(Duration::from_millis(50));
    }
    assert!(
        home.join("repairs").is_file(),
        "repair should run in the background"
    );
    assert!(!server::start_polish(&runner)
        .unwrap()
        .ready(Duration::from_secs(1)));
    fs::write(home.join("resume"), "").unwrap();

    let deadline = Instant::now() + Duration::from_secs(15);
    while !server::start_polish(&runner)
        .unwrap()
        .ready(Duration::from_millis(500))
    {
        assert!(
            Instant::now() < deadline,
            "{}",
            String::from_utf8_lossy(&fs::read(home.join("logs/polish-serve.log")).unwrap())
        );
        std::thread::sleep(Duration::from_millis(50));
    }
    let req = json!({"cmd":"polish", "text":"现在测试自动修复", "local_fallback":false,
        "cloud":{"provider":"team", "base_url":"https://fixture.invalid", "model":"fixture", "key":"test"}
    });
    let answer = server::call(server::POLISH, &req, Duration::from_secs(2), None).unwrap();
    assert_eq!(answer["text"], "现在测试自动修复。", "{answer}");
    assert_eq!(answer["fell_back"], false);
    assert_eq!(
        fs::read_to_string(home.join("repairs"))
            .unwrap()
            .lines()
            .count(),
        1
    );
    assert!(broken.join("test-fault").is_file());
    assert!(broken.join("pyvenv.cfg").is_file());
    assert!(home.join("run/polish-venv/pyvenv.cfg").is_file());
    server::call(
        server::POLISH,
        &json!({"cmd":"exit"}),
        Duration::from_secs(2),
        None,
    );
}
