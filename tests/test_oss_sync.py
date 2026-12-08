"""Cloud storage sync, presigned links, cleanup, and OSS handoff tests (local mock S3/OSS HTTP server).

  uv run --with pytest pytest tests/test_oss_sync.py tests/test_handoff.py -q
"""
from __future__ import annotations

import datetime
import hashlib
import hmac
import http.server
import json
import os
import re
import subprocess
import sys
import threading
import time
import urllib.parse
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).resolve().parent.parent / "skills" / "blurt" / "scripts"
sys.path.insert(0, str(SCRIPTS))
sys.path.insert(0, str(Path(__file__).parent))

import oss_sync  # noqa: E402
from p2_env import P2, p2  # noqa: E402,F401


class _MockBucketState:
    def __init__(self) -> None:
        self.objects: dict[str, bytes] = {}
        self.headers: dict[str, dict[str, str]] = {}
        self.multipart: dict[str, dict[int, bytes]] = {}
        self.requests: list[tuple[str, str, dict[str, str]]] = []
        self.reject_auth: bool = False
        self._upload_seq = 0
        self.reject_get = False
        self.reject_delete = False
        self.complete_error = False
        self.no_etag = False
        self.multipart_etag = None
        self.block_put = None


def _make_handler(state: _MockBucketState):
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, fmt, *args):
            pass

        def _check_auth(self) -> bool:
            if state.reject_auth:
                body = b"<Error><Code>InvalidAccessKeyId</Code><Message>bad key</Message></Error>"
                self.send_response(403)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
                return False
            parsed = urllib.parse.urlsplit(self.path)
            qs = urllib.parse.parse_qs(parsed.query)
            has_header_auth = "Authorization" in self.headers
            has_presign = "X-Amz-Signature" in qs or "x-oss-signature" in qs
            if not (has_header_auth or has_presign):
                self.send_response(401)
                self.end_headers()
                return False
            return True

        def do_HEAD(self):
            state.requests.append(("HEAD", self.path, dict(self.headers)))
            if not self._check_auth():
                return
            key = urllib.parse.unquote(urllib.parse.urlsplit(self.path).path.lstrip("/"))
            if key not in state.objects:
                self.send_error(404)
                return
            data = state.objects[key]
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.send_header("ETag", hashlib.sha256(data).hexdigest())
            for name, value in state.headers.get(key, {}).items():
                if "-meta-blurt-upload" in name.lower():
                    self.send_header(name, value)
            self.end_headers()

        def do_GET(self):
            state.requests.append(("GET", self.path, dict(self.headers)))
            if not self._check_auth():
                return
            key = urllib.parse.unquote(urllib.parse.urlsplit(self.path).path.lstrip("/"))
            if state.reject_get:
                self.send_error(403)
                return
            if key not in state.objects:
                self.send_response(404)
                self.end_headers()
                return
            body = state.objects[key]
            etag = hashlib.sha256(body).hexdigest()
            if self.headers.get("If-Match", etag).strip('"') != etag:
                self.send_error(412)
                return
            self.send_response(200)
            self.send_header("ETag", etag)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_PUT(self):
            state.requests.append(("PUT", self.path, dict(self.headers)))
            if not self._check_auth():
                return
            length = int(self.headers.get("Content-Length") or 0)
            body = self.rfile.read(length) if length else b""
            parsed = urllib.parse.urlsplit(self.path)
            qs = urllib.parse.parse_qs(parsed.query)
            key = urllib.parse.unquote(parsed.path.lstrip("/"))
            if "uploadId" in qs and "partNumber" in qs:
                uid = qs["uploadId"][0]
                pno = int(qs["partNumber"][0])
                state.multipart.setdefault(uid, {})[pno] = body
                self.send_response(200)
                self.send_header("ETag", f'"part-{pno}"')
                self.end_headers()
                return
            if state.block_put:
                state.block_put(key)
            state.objects[key] = body
            state.headers[key] = dict(self.headers)
            self.send_response(200)
            if not state.no_etag:
                self.send_header("ETag", hashlib.sha256(body).hexdigest())
            self.end_headers()

        def do_POST(self):
            state.requests.append(("POST", self.path, dict(self.headers)))
            if not self._check_auth():
                return
            length = int(self.headers.get("Content-Length") or 0)
            _ = self.rfile.read(length) if length else b""
            parsed = urllib.parse.urlsplit(self.path)
            qs = urllib.parse.parse_qs(parsed.query, keep_blank_values=True)
            key = urllib.parse.unquote(parsed.path.lstrip("/"))
            if "uploads" in qs:
                state._upload_seq += 1
                uid = f"u-{state._upload_seq}"
                state.multipart[uid] = {}
                resp = f"<InitiateMultipartUploadResult><UploadId>{uid}</UploadId></InitiateMultipartUploadResult>".encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(resp)))
                self.end_headers()
                self.wfile.write(resp)
                return
            if "uploadId" in qs:
                uid = qs["uploadId"][0]
                parts = state.multipart.pop(uid, {})
                assembled = b"".join(parts[k] for k in sorted(parts))
                if state.complete_error:
                    resp = b"<Error><Code>InternalError</Code></Error>"
                else:
                    state.objects[key] = assembled
                    etag = state.multipart_etag or hashlib.sha256(assembled).hexdigest()
                    resp = f"<CompleteMultipartUploadResult><ETag>{etag}</ETag></CompleteMultipartUploadResult>".encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(resp)))
                self.end_headers()
                self.wfile.write(resp)
                return
            self.send_response(400)
            self.end_headers()

        def do_DELETE(self):
            state.requests.append(("DELETE", self.path, dict(self.headers)))
            if state.reject_delete:
                self.send_error(403)
                return
            if not self._check_auth():
                return
            key = urllib.parse.unquote(urllib.parse.urlsplit(self.path).path.lstrip("/"))
            state.objects.pop(key, None)
            self.send_response(204)
            self.end_headers()

    return Handler


@pytest.fixture()
def mock_s3():
    state = _MockBucketState()
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _make_handler(state))
    port = server.server_address[1]
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    try:
        yield f"http://127.0.0.1:{port}", state
    finally:
        server.shutdown()
        server.server_close()


def _write_oss_config(p2, endpoint: str, *, enabled: bool = True, ttl: int = 10, cleanup_days: int = 0):
    cfg_path = p2.home / "config.json"
    cfg = json.loads(cfg_path.read_text()) if cfg_path.exists() else {}
    cfg["storage"] = {
        "oss": {
            "enabled": enabled,
            "preset": "s3",
            "region": "us-east-1",
            "endpoint": endpoint,
            "bucket": "test-bucket",
            "prefix": "blurt",
            "path_style": True,
            "link_ttl_minutes": ttl,
            "cleanup_days": cleanup_days,
        }
    }
    cfg_path.write_text(json.dumps(cfg, indent=2), encoding="utf-8")


def _run_cli(p2, script: str, *args: str, stdin_obj: dict | None = None, ok: bool = True) -> dict:
    env = {**p2.env, 'BLURT_TEST_COMMANDS': '1'}
    proc = subprocess.run(
        [sys.executable, str(SCRIPTS / script), *args],
        input=json.dumps(stdin_obj) if stdin_obj is not None else None,
        capture_output=True,
        text=True,
        encoding="utf-8",
        env=env,
        timeout=60,
    )
    line = next((ln for ln in reversed(proc.stdout.splitlines()) if ln.startswith("{")), "{}")
    out = json.loads(line)
    out["_exit"] = proc.returncode
    if ok:
        assert proc.returncode == 0 and out.get("ok") is not False, f"{script} failed: {proc.stdout}\n{proc.stderr}"
    return out


def test_aliyun_and_s3_presign_formats():
    fixed_now = datetime.datetime(2026, 12, 2, 10, 0, 0, tzinfo=datetime.timezone.utc)

    # Aliyun OSS native V4 presign
    ali_cfg = oss_sync.OSSConfig(
        enabled=True,
        preset="aliyun",
        region="cn-hangzhou",
        endpoint="https://oss-cn-hangzhou.aliyuncs.com",
        bucket="my-blurt",
        prefix="blurt",
        path_style=False,
        link_ttl_minutes=10,
        cleanup_days=0,
        access_key_id="LTAI5tTestKey",
        access_key_secret="TestSecret123456",
    )
    ali_url = oss_sync.ObjectStorageClient(ali_cfg).presign_get("blurt/handoff/H-0001.md", expires_seconds=600, now=fixed_now)
    parsed = urllib.parse.urlsplit(ali_url)
    assert parsed.scheme == "https"
    assert parsed.netloc == "my-blurt.oss-cn-hangzhou.aliyuncs.com"
    assert parsed.path == "/blurt/handoff/H-0001.md"
    qs = urllib.parse.parse_qs(parsed.query)
    assert qs["x-oss-signature-version"] == ["OSS4-HMAC-SHA256"]
    assert qs["x-oss-expires"] == ["600"]
    assert qs["x-oss-credential"] == ["LTAI5tTestKey/20261202/cn-hangzhou/oss/aliyun_v4_request"]
    assert len(qs["x-oss-signature"][0]) == 64

    # Generic S3 SigV4 path-style presign
    s3_cfg = oss_sync.OSSConfig(
        enabled=True,
        preset="s3",
        region="us-east-1",
        endpoint="https://s3.example.com",
        bucket="my-blurt",
        prefix="blurt",
        path_style=True,
        link_ttl_minutes=15,
        cleanup_days=0,
        access_key_id="AKIA_TEST",
        access_key_secret="SECRET_TEST",
    )
    s3_url = oss_sync.ObjectStorageClient(s3_cfg).presign_get("blurt/handoff/H-0001.md", expires_seconds=900, now=fixed_now)
    p2_u = urllib.parse.urlsplit(s3_url)
    assert p2_u.netloc == "s3.example.com"
    assert p2_u.path == "/my-blurt/blurt/handoff/H-0001.md"
    qs2 = urllib.parse.parse_qs(p2_u.query)
    assert qs2["X-Amz-Algorithm"] == ["AWS4-HMAC-SHA256"]
    assert qs2["X-Amz-Expires"] == ["900"]
    assert qs2["X-Amz-Credential"] == ["AKIA_TEST/20261202/us-east-1/s3/aws4_request"]
    assert len(qs2["X-Amz-Signature"][0]) == 64


def test_connection_test_and_auth_error(p2, mock_s3):
    endpoint, state = mock_s3
    _write_oss_config(p2, endpoint)
    creds = {"access_key_id": "ak1", "access_key_secret": "sk1"}
    r = _run_cli(p2, "oss_sync.py", "test", "--stdin", stdin_obj=creds)
    assert r["ok"] is True and r["bucket"] == "test-bucket" and isinstance(r["ms"], int)
    # Probe object was cleaned up
    assert not state.objects
    state.reject_get = True
    bad = _run_cli(p2, "oss_sync.py", "test", "--stdin", stdin_obj=creds, ok=False)
    assert bad["code"] == "oss_read_failed" and not state.objects
    probes = [path for method, path, _ in state.requests if method == "GET"]
    assert len({path.split("?")[0] for path in probes}) == 2
    assert all("X-Amz-Signature=" in path for path in probes)

    state.reject_get = False
    state.reject_delete = True
    warning = _run_cli(p2, "oss_sync.py", "test", "--stdin", stdin_obj=creds)
    assert warning["ok"] and not warning["probe_removed"]
    state.reject_auth = True
    bad = _run_cli(p2, "oss_sync.py", "test", "--stdin", stdin_obj=creds, ok=False)
    assert bad["ok"] is False and bad["code"] == "oss_auth"


def test_sync_all_user_data_and_skip_runtime_and_cleanup(p2, mock_s3):
    endpoint, state = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    creds = {"access_key_id": "ak1", "access_key_secret": "sk1"}

    # 1. Project item + frame
    repo = p2.repo("demo")
    proj = p2.project(repo)
    it = p2.item(proj["id"], title="Sync me")
    shot = p2.tmp / "snap.png"
    shot.write_bytes(b"\x89PNG\r\n\x1a\nsnap")
    p2.run("items.py", "set-frames", it["uid"], f"{shot}@2.0#button")

    # 2. Cards (shots session in inbox)
    card_dir = p2.ws / "inbox" / "sessions" / "20261101-120000-shots" / "shots"
    card_dir.mkdir(parents=True)
    card_img = card_dir / "001.png"
    card_img.write_bytes(b"\x89PNG\r\n\x1a\ncard")
    (card_dir.parent / "shots.jsonl").write_text('{"n":1,"kind":"issue"}\n', encoding="utf-8")

    # 3. Dictation history + audio
    dict_audio = p2.home / "dictation" / "audio" / "d-1.wav"
    dict_audio.parent.mkdir(parents=True)
    dict_audio.write_bytes(b"RIFFdemo")
    (p2.home / "dictation" / "history.jsonl").write_text('{"id":"d-1","text":"hello"}\n', encoding="utf-8")

    # 4. Screen text history
    st_file = p2.home / "screen-text" / "history.jsonl"
    st_file.parent.mkdir(parents=True)
    st_file.write_text('{"id":"s-1","text":"copied"}\n', encoding="utf-8")

    # 5. Runtime / local-only files that MUST NOT sync
    (p2.home / "models" / "asr").mkdir(parents=True)
    (p2.home / "models" / "asr" / "huge.bin").write_bytes(b"modeldata")
    (p2.home / "index.db").write_bytes(b"sqlite")
    (p2.home / "tmp").mkdir(exist_ok=True)
    (p2.home / "tmp" / "scratch.tmp").write_bytes(b"tmp")

    res = _run_cli(p2, "oss_sync.py", "sync", "--stdin", stdin_obj=creds)
    assert res["ok"] is True and res["uploaded"] >= 6

    uploaded_keys = set(state.objects.keys())
    assert any(k.endswith("dictation/history.jsonl") for k in uploaded_keys)
    assert any(k.endswith("dictation/audio/d-1.wav") for k in uploaded_keys)
    assert any(k.endswith("screen-text/history.jsonl") for k in uploaded_keys)
    assert any(k.endswith("shots/001.png") for k in uploaded_keys)
    assert any(f"projects/{proj['id']}/items/" in k for k in uploaded_keys)
    assert not any("models/" in k or "index.db" in k or "scratch.tmp" in k for k in uploaded_keys)

    # Second incremental sync skips everything unchanged
    res2 = _run_cli(p2, "oss_sync.py", "sync", "--stdin", stdin_obj=creds)
    assert res2["uploaded"] == 0 and res2["skipped"] == res["uploaded"]

    # Periodic cleanup: age dictation audio & card image past 7 days, keep a fresh unsynced file untouched
    old_ts = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=10)).timestamp()
    os.utime(dict_audio, (old_ts, old_ts))
    # Confirm the exact on-disk version via the targeted sync entry point.
    assert _sync(p2, "--path", str(dict_audio))["uploaded"] == 1

    # Also create an old UNSYNCED audio file that must NOT be deleted
    unsynced = p2.home / "dictation" / "audio" / "unsynced.wav"
    unsynced.write_bytes(b"RIFFunsynced")
    os.utime(unsynced, (old_ts, old_ts))

    dry = _run_cli(p2, "oss_sync.py", "cleanup", "--dry-run", "--stdin", stdin_obj=creds)
    assert dry["deleted"] == 1 and str(dict_audio.resolve()) in dry["paths"]
    assert dict_audio.exists()

    clean = _run_cli(p2, "oss_sync.py", "cleanup", "--stdin", stdin_obj=creds)
    assert clean["deleted"] == 1
    assert not dict_audio.exists()
    assert unsynced.exists()  # never deletes unsynced files!
    assert (p2.home / "dictation" / "history.jsonl").exists()  # keeps structural metadata!


def test_handoff_uses_oss_presigned_links_and_expiry_guidance(p2, mock_s3):
    endpoint, state = mock_s3
    _write_oss_config(p2, endpoint, enabled=True, ttl=15)
    creds = {"access_key_id": "ak1", "access_key_secret": "sk1"}

    repo = p2.repo("webapp")
    proj = p2.project(repo)
    it = p2.item(proj["id"], title="Broken checkout", severity="high", actual="500 error", expected="200 OK")

    shot = p2.tmp / "checkout.png"
    shot.write_bytes(b"\x89PNG\r\n\x1a\ncheckout-img")
    p2.run("items.py", "set-frames", it["uid"], f"{shot}@5.0#error toast")

    pdf = p2.tmp / "trace.pdf"
    pdf.write_bytes(b"%PDF-1.4 trace")
    p2.run("items.py", "attach", it["uid"], "--file", str(pdf))

    # Chinese instruction
    out_zh = _run_cli(
        p2,
        "handoff.py",
        "create",
        "--items",
        it["uid"],
        "--lang",
        "zh",
        "--mark",
        "--oss-stdin",
        stdin_obj=creds,
    )
    assert out_zh["ok"] is True
    assert out_zh["ttl_minutes"] == 15
    assert "/shares/" in out_zh["url"] and "/sources/" in out_zh["url"]
    assert "X-Amz-Expires=900" in out_zh["url"]
    assert f'curl -sS "{out_zh["url"]}"' in out_zh["instruction"]
    assert out_zh["expires_at"] in out_zh["instruction"]
    assert "不要推送" not in out_zh["instruction"]
    assert "-o " not in out_zh["instruction"]
    assert str(p2.home) not in out_zh["instruction"]

    # Fetch the uploaded handoff markdown via its presigned URL and verify embedded screenshot & attachment URLs work!
    import urllib.request

    with urllib.request.urlopen(out_zh["url"], timeout=10) as resp:
        md_text = resp.read().decode("utf-8")
    assert f"> 链接有效期至 {out_zh['expires_at']}。" in md_text
    assert "项目文件夹" not in md_text and "items.py" not in md_text
    img_urls = re.findall(r"!\[[^\]]*\]\((https?://[^)]+)\)", md_text)
    assert len(img_urls) == 1 and "X-Amz-Expires=900" in img_urls[0]
    with urllib.request.urlopen(img_urls[0], timeout=10) as resp:
        assert resp.read() == b"\x89PNG\r\n\x1a\ncheckout-img"

    att_urls = re.findall(r"`trace\.pdf`: (https?://\S+)", md_text)
    assert len(att_urls) == 1 and "X-Amz-Expires=900" in att_urls[0]
    with urllib.request.urlopen(att_urls[0], timeout=10) as resp:
        assert resp.read() == b"%PDF-1.4 trace"

    # Full copy text also uses OSS URLs and expiry notice
    assert img_urls[0] in out_zh["full"]
    assert att_urls[0] in out_zh["full"]

    # English instruction
    out_en = _run_cli(
        p2,
        "handoff.py",
        "create",
        "--items",
        it["uid"],
        "--lang",
        "en",
        "--oss-stdin",
        stdin_obj=creds,
    )
    assert f'curl -sS "{out_en["url"]}"' in out_en["instruction"]
    assert out_en["expires_at"] in out_en["instruction"]
    assert "don't push" not in out_en["instruction"].lower()
    assert "-o " not in out_en["instruction"]

    # Missing credentials fails cleanly with oss_no_credentials
    no_cred = _run_cli(p2, "handoff.py", "create", "--items", it["uid"], "--lang", "zh", ok=False)
    assert no_cred["ok"] is False and no_cred["code"] == "oss_no_credentials"


def test_multipart_upload(p2, mock_s3, monkeypatch):
    endpoint, state = mock_s3
    monkeypatch.setattr(oss_sync, "MULTIPART_THRESHOLD", 1024)
    monkeypatch.setattr(oss_sync, "MULTIPART_CHUNK", 512)
    cfg = oss_sync.OSSConfig(
        enabled=True,
        preset="s3",
        region="us-east-1",
        endpoint=endpoint,
        bucket="test-bucket",
        prefix="blurt",
        path_style=True,
        link_ttl_minutes=10,
        cleanup_days=0,
        access_key_id="ak1",
        access_key_secret="sk1",
    )
    big = p2.tmp / "recording.mp4"
    payload = b"0123456789ABCDEF" * 200  # 3200 bytes > 1024 threshold
    big.write_bytes(payload)
    state.multipart_etag = "opaque-multipart-receipt-7"
    etag, digest = oss_sync.ObjectStorageClient(cfg).put_file("blurt/big.mp4", big)
    assert digest == hashlib.sha256(payload).hexdigest()
    assert etag == state.multipart_etag
    assert state.objects["test-bucket/blurt/big.mp4"] == payload

CREDS = {"access_key_id": "test-id", "access_key_secret": "test-secret"}


def _sync(box, *flags, ok=True):
    return _run_cli(box, "oss_sync.py", "sync", "--stdin", *flags, stdin_obj=CREDS, ok=ok)


def _cleanup(box, *flags, ok=True):
    return _run_cli(box, "oss_sync.py", "cleanup", "--stdin", *flags, stdin_obj=CREDS, ok=ok)


def _old_file(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)
    old = time.time() - 10 * 86400
    os.utime(path, (old, old))
    return path


def _ledger(box):
    return json.loads((box.home / "oss-state.json").read_text())


def test_upgrade_scopes_cleanup_and_checks_remote_version(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    audio = _old_file(p2.home / "dictation/audio/old.wav", b"sound")
    vocab = _old_file(p2.home / "dictation/vocabulary.json", b"[]")
    tmp = _old_file(p2.home / "dictation/lab/tmp/input.wav", b"private")
    original = _old_file(p2.tmp / "original.pdf", b"PDF")
    index = _old_file(p2.ws / "inbox/index.db-wal", b"index")
    legacy = {"target": f"s3|{endpoint}|test-bucket|blurt", "files": {}, "last_error": "name.pdf: HTTP 403"}
    for path, key in [(audio, "dictation/audio/old.wav"), (original, "attachments/original.pdf"), (vocab, "dictation/vocabulary.json")]:
        bucket.objects["test-bucket/blurt/" + key] = path.read_bytes()
        legacy["files"][str(path)] = {"key": "blurt/" + key, "etag": "", "size": path.stat().st_size,
                                      "mtime_ns": path.stat().st_mtime_ns}
    (p2.home / "oss-state.json").write_text(json.dumps(legacy))
    assert _run_cli(p2, "oss_sync.py", "status")["last_error"] == "oss_upload_failed"
    assert _cleanup(p2, "--dry-run")["paths"] == []
    assert _sync(p2, "--path", str(tmp.parent), str(tmp), str(index))["uploaded"] == 0
    assert _sync(p2)["uploaded"] == 2
    entry = _ledger(p2)["files"][str(audio)]
    assert "/sources/" in entry["key"]
    assert _cleanup(p2, "--dry-run")["paths"] == [str(audio)]
    bucket.objects["test-bucket/" + entry["key"]] = b"other"  # identical length, different ETag
    assert _cleanup(p2, ok=False)["code"] == "oss_archive_changed"
    assert audio.exists() and _sync(p2)["uploaded"] == 1
    del bucket.objects["test-bucket/" + _ledger(p2)["files"][str(audio)]["key"]]
    assert _cleanup(p2, ok=False)["code"] == "oss_archive_changed"
    assert audio.exists() and _sync(p2)["uploaded"] == 1
    if sys.platform != "darwin":
        assert _cleanup(p2, "--trash", ok=False)["code"] == "oss_trash_unsupported"
        assert audio.exists()
    assert _cleanup(p2)["paths"] == [str(audio)]
    assert str(audio) in _ledger(p2)["files"] and not audio.exists()
    assert all(p.exists() for p in (vocab, original, tmp, index))
    assert not any("/tmp/" in k or "index.db" in k for k in bucket.objects)


def test_independent_sources_full_retry_and_target_switch(p2, mock_s3):
    endpoint, state = mock_s3
    other = P2(p2.tmp / "second")
    for box in (p2, other):
        _write_oss_config(box, endpoint, cleanup_days=7)
        _old_file(box.home / "dictation/audio/take.wav", box.home.as_posix().encode())
        assert _sync(box)["uploaded"] == 1
    assert len(state.objects) == 2 and len(set(state.objects.values())) == 2
    assert _sync(p2)["skipped"] == 1
    state.reject_auth = True
    assert _sync(p2, "--full", ok=False)["failed"] == 1
    assert _cleanup(p2, "--dry-run")["deleted"] == 0
    state.reject_auth = False
    assert _sync(p2)["uploaded"] == 1
    audio = p2.home / "dictation/audio/take.wav"
    assert _cleanup(p2)["deleted"] == 1
    # Cloud-only entries survive a target switch, but cannot be used at the new target.
    config_path = p2.home / "config.json"
    config = json.loads(config_path.read_text())
    for prefix in ("elsewhere", "blurt"):
        config["storage"]["oss"]["prefix"] = prefix
        config_path.write_text(json.dumps(config))
        _sync(p2)
        result = _run_cli(p2, "oss_sync.py", "presign", "--file", str(audio), "--stdin", stdin_obj=CREDS, ok=False)
        assert result["ok"] == (prefix == "blurt")


def test_incomplete_receipts_and_multipart_embedded_error(p2, mock_s3, monkeypatch):
    endpoint, state = mock_s3
    for key in ("BLURT_HOME", "BLURT_WORKSPACE"):
        monkeypatch.setenv(key, p2.env[key])
    _write_oss_config(p2, endpoint, cleanup_days=7)
    cfg = oss_sync.load_oss_config(CREDS)
    path = _old_file(p2.home / "dictation/audio/sample.wav", b"12345678")
    monkeypatch.setattr(oss_sync, "MULTIPART_THRESHOLD", 6)
    monkeypatch.setattr(oss_sync, "MULTIPART_CHUNK", 4)
    state.complete_error = True
    assert not oss_sync.sync_files(cfg)["ok"]
    assert not _ledger(p2)["files"] and _cleanup(p2, "--dry-run")["deleted"] == 0
    state.complete_error = False
    assert oss_sync.sync_files(cfg)["uploaded"] == 1
    client = oss_sync.ObjectStorageClient(cfg)
    state.no_etag = True
    assert client.put_bytes("missing-tag", b"new") == hashlib.sha256(b"new").hexdigest()
    # A stale HEAD for a previous write with identical length cannot confirm a new PUT.
    with pytest.raises(oss_sync.OSSError, match="receipt"):
        client._receipt("missing-tag", "", 3, "other-transfer")
    assert path.exists()


def test_aliyun_part_signature_on_final_urllib_headers(p2, monkeypatch):
    cfg = oss_sync.OSSConfig(True, "aliyun", "cn-hangzhou", "https://oss-cn-hangzhou.aliyuncs.com",
                             "bucket", "blurt", False, 10, 0, "id", "secret")
    monkeypatch.setattr(oss_sync, "MULTIPART_THRESHOLD", 1)
    checked = []
    def receive(request, timeout):
        # Apply the actual stdlib transport's automatic header handling before checking the signature.
        from urllib.request import AbstractHTTPHandler
        handler = AbstractHTTPHandler()
        handler.parent = urllib.request.build_opener()
        handler.do_request_(request)
        hdr = {k.lower(): v for k, v in request.header_items()}
        if request.method == "PUT":
            path = urllib.parse.urlsplit(request.full_url)
            stamp = hdr["x-oss-date"]
            scope = f"{stamp[:8]}/cn-hangzhou/oss/aliyun_v4_request"
            canonical_headers = "".join(f"{k}:{hdr[k]}\n" for k in sorted(("content-type", "host", "x-oss-content-sha256", "x-oss-date")))
            canonical = "\n".join(["PUT", "/bucket" + path.path, path.query, canonical_headers, "host", "UNSIGNED-PAYLOAD"])
            signing = b"aliyun_v4secret"
            for part in scope.split("/"):
                signing = hmac.digest(signing, part.encode(), "sha256")
            sign = "\n".join(["OSS4-HMAC-SHA256", stamp, scope, hashlib.sha256(canonical.encode()).hexdigest()])
            assert hdr["authorization"].endswith("Signature=" + hmac.digest(signing, sign.encode(), "sha256").hex())
            checked.append(hdr["content-type"])
        from io import BytesIO
        data = b"<Init><UploadId>id</UploadId></Init>" if "uploads" in request.full_url else b"<CompleteMultipartUploadResult><ETag>x</ETag></CompleteMultipartUploadResult>"
        response = BytesIO(data)
        response.headers = {"ETag": '"part"'}
        response.status = 200
        return response
    monkeypatch.setattr(urllib.request, "urlopen", receive)
    f = _old_file(p2.tmp / "sample.mp4", b"part")
    assert oss_sync.ObjectStorageClient(cfg).put_file("video.mp4", f) == ("x", hashlib.sha256(f.read_bytes()).hexdigest())
    assert checked == ["application/octet-stream"]


@pytest.mark.parametrize("pause", [False, True], ids=["interrupt", "pause"])
def test_batches_checkpoint_before_exit_and_stop_on_pause(p2, mock_s3, pause):
    endpoint, state = mock_s3
    _write_oss_config(p2, endpoint)
    for i in range(12):
        _old_file(p2.home / f"dictation/audio/{i}.wav", bytes([i]))
    gate = threading.Event()
    entered = threading.Event()
    first = []
    lock = threading.Lock()
    def block_after_first(key):
        with lock:
            if not first:
                first.append(key)
                return
        entered.set()
        gate.wait(15)
    state.block_put = block_after_first
    proc = subprocess.Popen([sys.executable, str(SCRIPTS / "oss_sync.py"), "sync", "--stdin"],
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=p2.env)
    try:
        proc.stdin.write(json.dumps(CREDS).encode())
        proc.stdin.close()
        assert entered.wait(5)
        p2.wait(lambda: (p2.home / "oss-state.json").exists() and len(_ledger(p2)["files"]) == 1)
        if pause:
            _write_oss_config(p2, endpoint, enabled=False)
            gate.set()
            assert proc.wait(timeout=5) != 0
            assert json.loads(proc.stdout.read())["code"] == "oss_paused"
            assert len([r for r in state.requests if r[0] == "PUT"]) <= oss_sync.MAX_SYNC_WORKERS + 1
        else:
            proc.terminate()
            proc.wait(timeout=5)
    finally:
        gate.set()
        if proc.poll() is None:
            proc.kill()
            proc.wait()
    state.block_put = None
    _write_oss_config(p2, endpoint)
    result = _sync(p2)
    assert result["uploaded"] == 11 and result["skipped"] == 1


def test_shares_keep_working_after_sync_cleanup_and_new_handoff(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    project = p2.project(p2.repo("archive"))
    uid = p2.item(project["id"])["uid"]
    original = _old_file(p2.tmp / "trace.pdf", b"PDF")
    image = _old_file(p2.tmp / "shot.png", b"image")
    p2.run("items.py", "attach", uid, "--file", original, "--frame", image)
    args = ("handoff.py", "create", "--items", uid, "--oss-stdin")
    first = _run_cli(p2, *args, stdin_obj=CREDS)
    share = urllib.parse.urlsplit(first["url"]).path.lstrip("/")
    before = bucket.objects[share]
    item = p2.get(uid)
    frame = Path(item["store"]) / item["frames"][0]["path"]
    os.utime(frame, (original.stat().st_mtime, original.stat().st_mtime))
    _sync(p2)
    assert _cleanup(p2)["paths"] == [str(frame)] and original.exists()
    assert bucket.objects[share] == before and not frame.exists()
    original.unlink()  # the user moved the original PDF
    _sync(p2, "--full")
    again = _run_cli(p2, *args, stdin_obj=CREDS)
    assert again["url"] != first["url"] and again["full"].count("X-Amz-Signature=") == 2
    assert str(original) not in again["full"] and str(frame) not in again["full"]
    for receipt_id in [f"projects/{project['id']}/{frame.relative_to(item['store']).as_posix()}", str(original)]:
        del bucket.objects["test-bucket/" + _ledger(p2)["files"][receipt_id]["key"]]
    old_state = p2.get(uid)["work"]
    failed = _run_cli(p2, *args, "--mark", stdin_obj=CREDS, ok=False)
    assert failed["code"] == "oss_missing_files"
    assert all(str(path) in failed["error"] for path in (frame, original))
    assert old_state == p2.get(uid)["work"] and bucket.objects[share] == before


def test_browser_keychain_internal_note_and_slow_handoff(p2, monkeypatch, mock_s3):
    import agents
    import handoff
    import review

    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, ttl=1)
    for k in ("BLURT_HOME", "BLURT_WORKSPACE"):
        monkeypatch.setenv(k, p2.env[k])
    monkeypatch.delenv("BLURT_TEST_COMMANDS", raising=False)
    for k in ("BLURT_OSS_ACCESS_KEY_ID", "BLURT_OSS_ACCESS_KEY_SECRET"):
        monkeypatch.delenv(k, raising=False)
    project = p2.project(p2.repo())
    uid = p2.item(project["id"])["uid"]
    original = _old_file(p2.tmp / "attachment.pdf", b"text")
    p2.run("items.py", "attach", uid, "--file", original)
    clock = datetime.datetime(2026, 12, 1, tzinfo=datetime.timezone.utc)
    class Clock(datetime.datetime):
        @classmethod
        def now(cls, tz=None):
            return clock.astimezone(tz)
    monkeypatch.setattr(datetime, "datetime", Clock)
    def advance(key):
        nonlocal clock
        clock += datetime.timedelta(seconds=25 if "/shares/" in key else 65)
    bucket.block_put = advance
    # Populate owner-only Mac secret files under a fake HOME, so the real review handler, secret reader, HMAC signer and HTTP uploads run.
    fake_home = p2.tmp / "fakehome"
    secrets_dir = fake_home / "Library/Application Support/dev.easyagentteam.yapper/secrets"
    secrets_dir.mkdir(parents=True)
    os.chmod(secrets_dir, 0o700)
    for account in ("access_key_id", "access_key_secret"):
        sf = secrets_dir / handoff._secret_file_name("Yapper Cloud Storage", account)
        sf.write_text(CREDS[account] + "\n", encoding="utf-8")
        os.chmod(sf, 0o600)
    monkeypatch.setenv("HOME", str(fake_home))
    calls = []
    real_read_secret = handoff._read_secret_file
    def spy_read_secret(service, account):
        calls.append((service, account))
        return real_read_secret(service, account)
    monkeypatch.setattr(handoff, "_read_secret_file", spy_read_secret)
    monkeypatch.setattr(sys, "platform", "darwin")
    # The clock, HOME & platform are only patched in the server process. Do not touch real user secrets or launch an agent.
    handler = review.make_handler({"project": project["id"]}, threading.Event())
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        req = urllib.request.Request(f"http://127.0.0.1:{server.server_port}/api/handoff",
                                     data=json.dumps({"uids": [uid], "what": "instruction"}).encode())
        with urllib.request.urlopen(req, timeout=8) as response:
            out = json.load(response)
    finally:
        server.shutdown()
        server.server_close()
        thread.join()
    assert calls == [("Yapper Cloud Storage", "access_key_id"), ("Yapper Cloud Storage", "access_key_secret")]
    assert CREDS["access_key_secret"] not in str(out)
    qs = urllib.parse.parse_qs(urllib.parse.urlsplit(re.search(r"https?://\S+", out["text"])[0]).query)
    signed_at = datetime.datetime.strptime(qs["X-Amz-Date"][0], "%Y%m%dT%H%M%SZ").replace(tzinfo=datetime.timezone.utc)
    expires = signed_at + datetime.timedelta(seconds=int(qs["X-Amz-Expires"][0]))
    assert (expires - clock).total_seconds() == 35
    assert expires.astimezone().isoformat(timespec="seconds") in out["text"]
    before = list(bucket.requests)
    agents.prompt_work([uid], lang="en")
    assert bucket.requests == before and len(calls) == 2
    # A very slow note PUT must not mark the next item handed off with expired links.
    fresh = p2.item(project["id"])["uid"]
    old_work = p2.get(fresh)["work"]
    def expire_during_note(key):
        nonlocal clock
        clock += datetime.timedelta(minutes=2)
    bucket.block_put = expire_during_note
    with pytest.raises(handoff.CliError) as expired:
        handoff.create([fresh], mark=True)
    assert expired.value.code == "oss_timeout" and p2.get(fresh)["work"] == old_work


def test_handoff_secret_file_name_and_security(tmp_path, monkeypatch):
    import handoff

    # Name escaping matches BlurtCore's SecretFile.fileName, including the >200-byte SHA-256 fallback.
    assert handoff._secret_file_name("Yapper Cloud Storage", "access_key_id") == "Yapper_20Cloud_20Storage.access_5Fkey_5Fid"
    long_account = "x" * 400
    expected_hash = "h-" + hashlib.sha256(f"S\x00{long_account}".encode("utf-8")).hexdigest()
    assert handoff._secret_file_name("S", long_account) == expected_hash

    fake_home = tmp_path / "home"
    secrets_dir = fake_home / "Library/Application Support/dev.easyagentteam.yapper/secrets"
    secrets_dir.mkdir(parents=True)
    os.chmod(secrets_dir, 0o700)
    monkeypatch.setenv("HOME", str(fake_home))

    # Valid owner-only regular file inside 0700 directory.
    good = secrets_dir / handoff._secret_file_name("Yapper Cloud Storage", "good")
    good.write_text("secret-val\n", encoding="utf-8")
    os.chmod(good, 0o600)
    assert handoff._read_secret_file("Yapper Cloud Storage", "good") == "secret-val"

    # Loose file permissions (0644) are refused.
    loose = secrets_dir / handoff._secret_file_name("Yapper Cloud Storage", "loose")
    loose.write_text("bad", encoding="utf-8")
    os.chmod(loose, 0o644)
    assert handoff._read_secret_file("Yapper Cloud Storage", "loose") == ""

    # Symlink file is refused.
    target = tmp_path / "target"
    target.write_text("stolen", encoding="utf-8")
    os.chmod(target, 0o600)
    link = secrets_dir / handoff._secret_file_name("Yapper Cloud Storage", "link")
    link.symlink_to(target)
    assert handoff._read_secret_file("Yapper Cloud Storage", "link") == ""

    # Non-regular file (FIFO) is refused without blocking.
    fifo = secrets_dir / handoff._secret_file_name("Yapper Cloud Storage", "fifo")
    os.mkfifo(fifo, 0o600)
    assert handoff._read_secret_file("Yapper Cloud Storage", "fifo") == ""

    # Loose directory permissions (0755) are refused.
    os.chmod(secrets_dir, 0o755)
    assert handoff._read_secret_file("Yapper Cloud Storage", "good") == ""
    os.chmod(secrets_dir, 0o700)

    # Symlinked secrets directory is refused.
    real_dir = tmp_path / "real-secrets"
    real_dir.mkdir()
    os.chmod(real_dir, 0o700)
    real_good = real_dir / handoff._secret_file_name("Yapper Cloud Storage", "good")
    real_good.write_text("via-symlink", encoding="utf-8")
    os.chmod(real_good, 0o600)
    fake_home2 = tmp_path / "home2"
    parent2 = fake_home2 / "Library/Application Support/dev.easyagentteam.yapper"
    parent2.mkdir(parents=True)
    (parent2 / "secrets").symlink_to(real_dir)
    monkeypatch.setenv("HOME", str(fake_home2))
    assert handoff._read_secret_file("Yapper Cloud Storage", "good") == ""


def test_cleanup_failure_retry_and_legacy_cloud_only_receipt(p2, mock_s3, monkeypatch):
    endpoint, state = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    for key in ("BLURT_HOME", "BLURT_WORKSPACE"):
        monkeypatch.setenv(key, p2.env[key])
    cfg = oss_sync.load_oss_config(CREDS)
    lost = p2.tmp / "already-archived.pdf"
    key = "blurt/attachments/hash/already-archived.pdf"
    state.objects["test-bucket/" + key] = b"PDF"
    old = {"target": cfg.legacy_target,
           "files": {str(lost): {"key": key, "etag": hashlib.sha256(b"PDF").hexdigest(), "size": 3, "mtime_ns": 1}}}
    (p2.home / "oss-state.json").write_text(json.dumps(old))
    audio = _old_file(p2.home / "dictation/audio/old.wav", b"voice")
    _sync(p2)
    def denied(path):
        raise PermissionError(path)
    monkeypatch.setattr(oss_sync, "_move_to_trash", denied)
    monkeypatch.setattr(sys, "platform", "darwin")
    res = oss_sync.cleanup_synced(cfg, trash=True)
    assert not res["ok"] and res["code"] == "oss_cleanup_failed" and audio.is_file()
    assert oss_sync.status_summary()["last_error"] == res["code"]
    recycled = p2.tmp / "mock-trash"
    monkeypatch.setattr(oss_sync, "_move_to_trash", lambda p: p.rename(recycled))
    assert oss_sync.cleanup_synced(cfg, trash=True)["paths"] == [str(audio)]
    assert recycled.read_bytes() == b"voice" and oss_sync.status_summary()["last_error"] is None
    url = _run_cli(p2, "oss_sync.py", "presign", "--stdin", "--file", str(lost), stdin_obj=CREDS)["url"]
    pinned = urllib.parse.urlsplit(url).path.lstrip("/")
    assert "/versions/" in pinned and state.objects[pinned] == b"PDF"
    state.objects["test-bucket/" + key] = b"old writer"
    assert state.objects[pinned] == b"PDF"


def test_handoff_keeps_confirmed_attachments_when_later_one_is_missing(p2, mock_s3):
    endpoint, state = mock_s3
    _write_oss_config(p2, endpoint)
    proj = p2.project(p2.repo())
    uid = p2.item(proj["id"])["uid"]
    paths = [_old_file(p2.tmp / name, name.encode()) for name in ("first.pdf", "second.pdf")]
    p2.run("items.py", "attach", uid, "--file", paths[0], "--file", paths[1])
    paths[1].unlink()
    args = ("handoff.py", "create", "--items", uid, "--oss-stdin", "--mark")
    failed = _run_cli(p2, *args, stdin_obj=CREDS, ok=False)
    assert failed["code"] == "oss_missing_files" and str(paths[0]) in _ledger(p2)["files"]
    paths[1].write_bytes(b"restored")
    assert _run_cli(p2, *args, stdin_obj=CREDS)["ok"]
    assert len([r for r in state.requests if r[0] == "PUT" and r[1].endswith("/first.pdf")]) == 1


def test_capture_voice_note_waits_until_its_capture_keeps_it(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint)
    batch = p2.ws / "inbox" / "sessions" / "20261207-142456-shots"
    shots = batch / "shots"
    jsonl = batch / "shots.jsonl"
    _old_file(shots / "001.png", b"\x89PNGshot")
    jsonl.write_text('{"n":1,"type":"shot","file":"shots/001.png","voice":null}\n', encoding="utf-8")
    # still recording: the wav grows at its final name, the capture doesn't name it yet
    recording = _old_file(shots / "001.wav", b"RIFFhalf")
    retake = _old_file(shots / "002.retake.wav", b"RIFFretake")
    res = _sync(p2)
    assert res["failed"] == 0
    assert not any(k.endswith(".wav") for k in bucket.objects)
    assert _sync(p2, "--path", str(recording))["uploaded"] == 0
    # kept: the capture names it (later lines win), and only then is it archived
    with jsonl.open("a", encoding="utf-8") as f:
        f.write('{"n":1,"voice":"shots/001.wav","said":"hello"}\n')
    assert _sync(p2)["uploaded"] == 2                 # the wav and the shots.jsonl that names it
    def wav_puts():
        return len([r for r in bucket.requests if r[0] == "PUT" and r[1].endswith("shots/001.wav")])
    assert wav_puts() == 1
    assert not any(k.endswith(retake.name) for k in bucket.objects)
    # a voice dropped later (no speech, typed over) is not archived again
    with jsonl.open("a", encoding="utf-8") as f:
        f.write('{"n":1,"voice":null}\n')
    recording.write_bytes(b"RIFFchanged")
    assert _sync(p2)["uploaded"] == 1                 # shots.jsonl only
    assert wav_puts() == 1


def test_live_dictation_waits_until_audio_is_kept(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint)
    take = "d-20261023-020301-4f2a"
    directory = p2.home / "dictation"
    audio = _old_file(directory / "audio" / f"{take}.wav", b"take")
    piece = _old_file(directory / "audio" / f"{take}-p1.wav", b"window")
    assert _sync(p2)["uploaded"] == 0
    assert _sync(p2, "--path", str(audio), str(piece))["uploaded"] == 0
    (directory / "history.jsonl").write_text(json.dumps({"id": take, "raw": "kept", "audio": "audio/" + audio.name}) + "\n")
    assert _sync(p2)["uploaded"] == 2
    assert not any(key.endswith(piece.name) for key in bucket.objects)
