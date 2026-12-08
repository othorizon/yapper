#!/usr/bin/env python3
"""End-to-end verification & screenshot suite for macOS native Yapper.app.

Runs on macOS against a local blurt-server (PostgreSQL + ci-mock-services for OSS V4,
Mock OIDC RS256, and Mock DashScope):
  1. Verifies Desktop OIDC PKCE loopback exchange end-to-end against Mock OIDC.
  2. Seeds a real OSS V4 attachment + Cloud Project + Cloud Item on the Team Server.
  3. Launches Yapper.app with BLURT_TEST_COMMANDS=1 (no Keychain or TCC prompts).
  4. Captures in-process Retina PNG snapshots of:
       - 01-macos-login-gate.png (signed-out gate window)
       - 02-macos-main-workspace.png (signed-in Team Cloud workspace after sync)
       - 03-macos-settings-account.png (Settings -> Account with quota & MCP)
       - 04-macos-after-snap.png (after snapregion with fixture PNG)
"""
from __future__ import annotations

import base64
import hashlib
import http.cookiejar
import io
import json
import math
import os
import secrets
import shutil
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import wave
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent.parent
SERVER_URL = os.environ.get("SERVER_URL", "http://127.0.0.1:8080").rstrip("/")
MOCK_OSS_URL = os.environ.get("MOCK_OSS_URL", "http://127.0.0.1:9009").rstrip("/")
APP_EXE = Path(os.environ.get("YAPPER_EXE", ""))
SCREENSHOT_DIR = Path(os.environ.get("SCREENSHOT_DIR", "e2e-macos-screenshots")).resolve()
SCREENSHOT_DIR.mkdir(parents=True, exist_ok=True)

SAMPLE_PNG = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
)


def http_json(url: str, method: str = "GET", body: dict | None = None, headers: dict | None = None):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    hdrs = {"Content-Type": "application/json"}
    if headers:
        hdrs.update(headers)
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            raw = resp.read().decode("utf-8")
            return resp.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as e:
        err_body = e.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"HTTP {e.code} {method} {url}: {err_body}") from e


def verify_desktop_oidc_pkce_flow():
    """Verify full Desktop PKCE S256 OIDC flow: /auth/login -> Mock OIDC -> /auth/callback -> /desktop/exchange."""
    verifier = secrets.token_urlsafe(32)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode("ascii")).digest()).rstrip(b"=").decode("ascii")
    desktop_state = secrets.token_hex(12)
    desktop_cb = "http://127.0.0.1:49152/callback"

    class StopAtLoopback(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, req, fp, code, msg, headers, newurl):
            if newurl.startswith(desktop_cb):
                raise StopIteration(newurl)
            return super().redirect_request(req, fp, code, msg, headers, newurl)

    cj = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cj), StopAtLoopback())
    start_url = (
        f"{SERVER_URL}/auth/login?"
        + urllib.parse.urlencode(
            {
                "desktop_callback": desktop_cb,
                "desktop_challenge": challenge,
                "desktop_state": desktop_state,
            }
        )
    )
    redirected = ""
    try:
        opener.open(start_url, timeout=15)
    except StopIteration as stop:
        redirected = str(stop)
    assert redirected.startswith(desktop_cb), f"Expected redirect to loopback callback, got: {redirected!r}"
    qs = urllib.parse.parse_qs(urllib.parse.urlparse(redirected).query)
    assert qs.get("state", [""])[0] == desktop_state, f"State mismatch: {qs}"
    desktop_code = qs.get("code", [""])[0]
    assert desktop_code, f"Missing desktop code in callback: {redirected}"

    status, payload = http_json(
        f"{SERVER_URL}/api/v1/auth/desktop/exchange",
        method="POST",
        body={"code": desktop_code, "code_verifier": verifier, "device_name": "macOS CI"},
    )
    assert status == 200 and payload.get("ok"), f"desktop/exchange failed: {payload}"
    assert payload["tokens"]["access_token"], "missing access_token"
    print("[ok] Verified Desktop OIDC PKCE loopback handshake against Mock OIDC")
    return payload["tokens"]["access_token"]


def make_sample_wav(seconds: float = 0.25, sr: int = 16000) -> bytes:
    buf = io.BytesIO()
    n = int(seconds * sr)
    samples = [int(math.sin(2.0 * math.pi * 440.0 * i / sr) * 6000) for i in range(n)]
    with wave.open(buf, "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(sr)
        wf.writeframes(struct.pack("<" + "h" * n, *samples))
    return buf.getvalue()


SAMPLE_WAV = make_sample_wav()


def make_note_wav(path: Path) -> Path:
    """A spoken sentence (macOS `say`, 16 kHz mono) for the note bubble's injected microphone."""
    subprocess.run(["say", "-o", str(path), "--data-format=LEI16@16000",
                    "Please fix the login button alignment in the team header."], check=True, timeout=60)
    return path


def kill_polish_server(yapper_home: Path) -> None:
    subprocess.run(["pkill", "-f", "polish.py serve"], check=False)
    time.sleep(0.5)
    (yapper_home / "run" / "polish-serve.json").unlink(missing_ok=True)


def verify_note_tab_polish(yapper_home: Path, cmd_channel: str, fixture_png: Path, events: list, ev_lock, wait_event,
                           budget_s: float = 8.0) -> None:
    kill_polish_server(yapper_home)
    with ev_lock:
        start = len(events)

    def since(pred):
        return lambda e: events.index(e) >= start and pred(e)

    post_distributed_notification(cmd_channel, f"snapregion 120,120,480,320 {fixture_png}")
    # the injected speech plays in real time (~3.5 s); Tab once it has been said, while the note still listens
    time.sleep(5.0)
    post_distributed_notification(cmd_channel, "notekey tab")
    took = wait_event(since(lambda e: e.get("event") == "note_take_words"), "note_take_words", timeout=15)
    try:
        words = wait_event(since(lambda e: e.get("event") == "note_words_in"), "note_words_in", timeout=60)
        done = wait_event(since(lambda e: e.get("event") == "voice_stream_done"), "voice_stream_done", timeout=10)
    finally:
        with ev_lock:
            tail = [e for e in events[start:] if str(e.get("event", "")).startswith(
                ("note_", "voice_", "polish_", "dictation_", "test_command"))]
        print("[note-tab] events:\n  " + "\n  ".join(json.dumps({k: v for k, v in e.items() if k != "_rx"},
                                                                 ensure_ascii=False) for e in tail))
    waited = words["_rx"] - took["_rx"]
    with ev_lock:
        gave_up = [e for e in events[start:] if e.get("event") == "polish_wait"]
    print(f"[note-tab] Tab → words {waited:.2f}s; stream {done}")
    assert done.get("ok"), f"voice note recognition failed: {done}"
    assert not gave_up, f"polish waited for a server: {gave_up}"
    assert done.get("polished") and not done.get("fell_back"), f"note words went in unpolished: {done}"
    assert waited < budget_s, f"Tab took {waited:.1f}s to put the words in (budget {budget_s}s): {done}"
    print(f"[ok] Screenshot note Tab put polished words in after {waited:.2f}s with a cold polish server")


def seed_cloud_workspace(token: str) -> dict:
    headers = {"Authorization": f"Bearer {token}"}

    def upload_seed(category: str, filename: str, content_type: str, data: bytes) -> str:
        sha = hashlib.sha256(data).hexdigest()
        _, pre = http_json(
            f"{SERVER_URL}/api/v1/storage/presign-upload",
            method="POST",
            headers=headers,
            body={
                "category": category,
                "filename": filename,
                "content_type": content_type,
                "size_bytes": len(data),
                "sha256": sha,
            },
        )
        put_req = urllib.request.Request(
            pre["upload_url"],
            data=data,
            headers=pre.get("headers") or {"Content-Type": content_type},
            method="PUT",
        )
        with urllib.request.urlopen(put_req, timeout=20) as resp:
            assert resp.status == 200
            etag = (resp.headers.get("ETag") or "").strip('"')

        http_json(
            f"{SERVER_URL}/api/v1/storage/commit",
            method="POST",
            headers=headers,
            body={"file_id": pre["file_id"], "etag": etag, "size_bytes": len(data)},
        )
        return pre["file_id"]

    frame_fid = upload_seed("screenshot", "macos-seed.png", "image/png", SAMPLE_PNG)
    voice_fid = upload_seed("voice_memo", "macos-seed-voice.wav", "audio/wav", SAMPLE_WAV)

    _, proj = http_json(
        f"{SERVER_URL}/api/v1/projects",
        method="POST",
        headers=headers,
        body={"name": "macOS Team Project", "description": "Seeded for macOS CI E2E"},
    )
    _, item = http_json(
        f"{SERVER_URL}/api/v1/items",
        method="POST",
        headers=headers,
        body={
            "project_id": proj["project"]["id"],
            "title": "macOS E2E Synced Cloud Item",
            "kind": "issue",
            "body_md": "Verified on macOS native Yapper.app against local Team Server + Mock OSS.",
            "attachments": [
                {
                    "file_id": frame_fid,
                    "kind": "frame",
                    "filename": "macos-seed.png",
                    "t": 14,
                    "text": "Modal stays open",
                    "note": "Save button contrast is too low in dark mode.",
                    "voice_file_id": voice_fid,
                }
            ],
        },
    )
    print(f"[ok] Seeded project {proj['project']['id']} and item {item['item']['id']} with OSS frame + voice memo")
    return {"project_id": proj["project"]["id"], "item_id": item["item"]["id"]}


def post_distributed_notification(name: str, cmd: str):
    swift_code = (
        "import Foundation\n"
        f'DistributedNotificationCenter.default().postNotificationName(.init("{name}"), object: nil, '
        f'userInfo: ["cmd": CommandLine.arguments[1]], deliverImmediately: true)\n'
    )
    subprocess.run(["swift", "-e", swift_code, cmd], check=True, timeout=30)


def dev_login_token(email: str = "admin@yapper.local", display_name: str = "Yapper_Mac_CI") -> str:
    """Sign in via dev-login so seeded cloud resources belong to the exact same user row
    (`dev://local`, email) that `teamlogin` signs Yapper.app into."""
    status, payload = http_json(
        f"{SERVER_URL}/api/v1/auth/dev-login",
        method="POST",
        body={"email": email, "display_name": display_name, "device_name": "macOS CI Seed"},
    )
    assert status == 200 and payload.get("ok"), f"dev-login failed: {payload}"
    tok = (payload.get("tokens") or {}).get("access_token")
    assert tok, f"dev-login missing access_token: {payload}"
    return tok


def main():
    assert APP_EXE.is_file(), f"YAPPER_EXE not found: {APP_EXE}"
    verify_desktop_oidc_pkce_flow()
    token = dev_login_token("admin@yapper.local", "Yapper_Mac_CI")
    seeded = seed_cloud_workspace(token)

    scratch = Path(tempfile.mkdtemp(prefix="yapper-macos-e2e-"))
    yapper_home = scratch / ".yapper"
    workspace = scratch / "Yapper"
    yapper_home.mkdir()
    workspace.mkdir()
    # Point local dev Yapper.app at this checkout's scripts/ and make `uv` discoverable without a login-shell PATH
    (yapper_home / "config.json").write_text(
        json.dumps({"skill_dir": str(ROOT / "skills" / "blurt")}, indent=2),
        encoding="utf-8",
    )
    uv_bin = shutil.which("uv")
    if uv_bin:
        bin_dir = yapper_home / "bin"
        bin_dir.mkdir(exist_ok=True)
        (bin_dir / "uv").symlink_to(uv_bin)
    fixture_png = scratch / "snap-fixture.png"
    fixture_png.write_bytes(SAMPLE_PNG)
    note_wav = make_note_wav(scratch / "note-voice.wav")
    # polish.py's dependencies in uv's cache, as on a Mac that has polished before: the note test below times the
    # app's own wait for the polish server, not a first download
    subprocess.run(["uv", "run", "--script", str(ROOT / "skills/blurt/scripts/polish.py"), "--help"],
                   capture_output=True, timeout=300, check=False)

    channel_id = f"ci{os.getpid()}"
    wp6_channel = f"dev.easyagentteam.yapper.wp6.{channel_id}"
    cmd_channel = f"dev.easyagentteam.yapper.command.{channel_id}"

    env = os.environ.copy()
    env.update(
        {
            "YAPPER_HOME": str(yapper_home),
            "BLURT_HOME": str(yapper_home),
            "YAPPER_WORKSPACE": str(workspace),
            "BLURT_WORKSPACE": str(workspace),
            "BLURT_TEST_COMMANDS": "1",
            "BLURT_TEST_CHANNEL": channel_id,
            "BLURT_TEAM_SERVER_URL": SERVER_URL,
            "BLURT_LANG": "en",
            # the note bubble's microphone: this speech, then silence for as long as it listens
            "BLURT_NOTE_WAV": str(note_wav),
        }
    )

    events: list[dict] = []
    ev_lock = threading.Lock()
    proc = subprocess.Popen(
        [str(APP_EXE), "--app"],
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        bufsize=1,
    )

    def reader():
        assert proc.stdout is not None
        for line in proc.stdout:
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
                if isinstance(obj, dict):
                    obj["_rx"] = time.time()
                with ev_lock:
                    events.append(obj)
            except json.JSONDecodeError:
                pass

    t = threading.Thread(target=reader, daemon=True)
    t.start()

    def wait_event(pred, label: str, timeout: float = 25.0):
        deadline = time.time() + timeout
        while time.time() < deadline:
            with ev_lock:
                for ev in events:
                    if pred(ev):
                        return ev
            if proc.poll() is not None:
                err = proc.stderr.read() if proc.stderr else ""
                raise RuntimeError(f"Yapper.app exited early ({proc.returncode}) while waiting for {label}:\n{err}")
            time.sleep(0.2)
        raise TimeoutError(f"Timed out waiting for {label}; last events: {events[-8:]}")

    def send_wp6(cmd: str, wait_cmd: str | None = None, timeout: float = 25.0):
        start_idx = len(events)
        post_distributed_notification(wp6_channel, cmd)
        if wait_cmd is None:
            return None
        deadline = time.time() + timeout
        while time.time() < deadline:
            with ev_lock:
                for ev in events[start_idx:]:
                    if ev.get("event") == "wp6" and ev.get("cmd") == wait_cmd:
                        return ev
            time.sleep(0.2)
        raise TimeoutError(f"Timed out waiting for wp6 response to {cmd!r}")

    manifest = []
    try:
        wait_event(lambda e: e.get("event") == "wp6_ready", "wp6_ready")
        time.sleep(1.5)

        # 1. Signed-out login gate window snapshot
        send_wp6("mainshow", "mainshow")
        time.sleep(1.0)
        shot1 = SCREENSHOT_DIR / "01-macos-login-gate.png"
        res1 = send_wp6(f"snapshot main {shot1}", "snapshot")
        assert res1 and res1.get("ok"), f"login gate snapshot failed: {res1}"
        manifest.append({"file": shot1.name, "description": "macOS Yapper.app signed-out Team Cloud Login Gate"})
        print(f"[screenshot] {shot1.name} ({res1.get('width')}x{res1.get('height')})")

        # 2. Sign in to local Team Server and sync cloud workspace
        login_res = send_wp6(f"teamlogin {SERVER_URL} admin@yapper.local Yapper_Mac_CI", "teamlogin")
        assert login_res and login_res.get("ok") and login_res.get("signed_in"), f"teamlogin failed: {login_res}"
        send_wp6("teamsync", "teamsync")
        time.sleep(2.0)

        # Verify TeamSyncStore mirrored the per-frame note + downloaded voice wav into local cloud mirror
        search_roots = [yapper_home / "cloud", workspace]
        mirrored_voices = [p for r in search_roots if r.exists() for p in r.rglob("cloud-voice-01.wav")]
        assert mirrored_voices and mirrored_voices[0].stat().st_size > 100, (
            f"Expected downloaded per-frame voice wav under {search_roots}, "
            f"found cloud files: {[str(p) for r in search_roots if r.exists() for p in r.rglob('*')][:30]}"
        )
        mirrored_mds = [p for r in search_roots if r.exists() for p in r.rglob("*.md")]
        assert any(
            "Save button contrast is too low in dark mode." in p.read_text(encoding="utf-8", errors="ignore")
            and "Modal stays open" in p.read_text(encoding="utf-8", errors="ignore")
            for p in mirrored_mds
        ), f"Expected mirrored item markdown to contain frame text & note; checked {len(mirrored_mds)} files"
        print(f"[ok] Verified macOS TeamSyncStore mirrored frame text/note + {mirrored_voices[0].name}")

        send_wp6("mainshow", "mainshow")
        time.sleep(1.5)
        shot2 = SCREENSHOT_DIR / "02-macos-main-workspace.png"
        res2 = send_wp6(f"snapshot main {shot2}", "snapshot")
        assert res2 and res2.get("ok"), f"main workspace snapshot failed: {res2}"
        manifest.append({"file": shot2.name, "description": "macOS Yapper.app signed-in Team Cloud workspace"})
        print(f"[screenshot] {shot2.name} ({res2.get('width')}x{res2.get('height')})")

        # 2b. Open the synced cloud item directly via yapper://item/<uid> to capture per-frame voice note detail
        send_wp6(f"url yapper://item/{seeded['item_id']}", "url")
        time.sleep(2.5)
        shot2b = SCREENSHOT_DIR / "02b-macos-item-detail.png"
        res2b = send_wp6(f"snapshot main {shot2b}", "snapshot")
        assert res2b and res2b.get("ok"), f"item detail snapshot failed: {res2b}"
        manifest.append(
            {
                "file": shot2b.name,
                "description": "macOS Yapper.app synced item detail showing per-frame screenshot note and voice player",
            }
        )
        print(f"[screenshot] {shot2b.name} ({res2b.get('width')}x{res2b.get('height')})")

        # 3. Settings -> Account pane snapshot
        send_wp6("settings account")
        time.sleep(1.5)
        shot3 = SCREENSHOT_DIR / "03-macos-settings-account.png"
        res3 = send_wp6(f"snapshot settings {shot3}", "snapshot")
        assert res3 and res3.get("ok"), f"settings account snapshot failed: {res3}"
        manifest.append({"file": shot3.name, "description": "macOS Yapper.app Settings -> Account pane"})
        print(f"[screenshot] {shot3.name} ({res3.get('width')}x{res3.get('height')})")

        # 4. Trigger Snap capture using fixture PNG (bypasses macOS Screen Recording TCC)
        post_distributed_notification(cmd_channel, f"snapregion 100,100,480,320 {fixture_png} quiet")
        time.sleep(2.5)
        send_wp6("mainshow", "mainshow")
        time.sleep(1.0)
        shot4 = SCREENSHOT_DIR / "04-macos-after-snap.png"
        res4 = send_wp6(f"snapshot main {shot4}", "snapshot")
        assert res4 and res4.get("ok"), f"after-snap snapshot failed: {res4}"
        manifest.append({"file": shot4.name, "description": "macOS Yapper.app main window after fixture Snap capture"})
        print(f"[screenshot] {shot4.name} ({res4.get('width')}x{res4.get('height')})")

        # 5. Screenshot voice note → Tab with the polish server gone (it exits after 10 idle minutes). The note's
        #    stream starts it, as dictation's key-down does; before 2026-12-07 nothing did, and Tab sat on
        #    "Polishing…" for the whole 12 s load budget, then put the words in unpolished.
        verify_note_tab_polish(yapper_home, cmd_channel, fixture_png, events, ev_lock, wait_event)

        # Verify Mock OSS has objects from the run
        _, oss_list = http_json(f"{MOCK_OSS_URL}/_objects")
        assert oss_list.get("count", 0) >= 1, f"Expected uploaded objects in Mock OSS: {oss_list}"

        (SCREENSHOT_DIR / "manifest.json").write_text(
            json.dumps({"ok": True, "platform": "macos", "screenshots": manifest}, indent=2),
            encoding="utf-8",
        )
        print(f"\n✅ macOS E2E passed! {len(manifest)} screenshots saved to {SCREENSHOT_DIR}")
    finally:
        try:
            post_distributed_notification(cmd_channel, "quit")
            proc.wait(timeout=8)
        except Exception:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except Exception:
                proc.kill()


if __name__ == "__main__":
    main()
