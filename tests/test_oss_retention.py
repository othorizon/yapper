import datetime
import json
import os
import threading
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.parse import urlsplit, unquote

import pytest
from test_oss_sync import (CREDS, _write_oss_config, _run_cli, _ledger, _old_file, _sync, _cleanup, mock_s3, p2, oss_sync)  # noqa: F401
import handoff


def key_for(box, path):
    receipts = _ledger(box)["files"]
    if str(path) in receipts:
        return "test-bucket/" + receipts[str(path)]["key"]
    store = next(parent for parent in path.parents if parent.name == ".blurt")
    pid = json.loads((store / "store.json").read_text())["project"]
    return "test-bucket/" + receipts[f"projects/{pid}/{path.relative_to(store).as_posix()}"]["key"]


def cfg_for(box, endpoint, monkeypatch):
    for name in ("BLURT_HOME", "BLURT_WORKSPACE"):
        monkeypatch.setenv(name, box.env[name])
    _write_oss_config(box, endpoint, ttl=1, cleanup_days=7)
    return oss_sync.load_oss_config(CREDS)


@pytest.mark.parametrize("cleanup_first", [False, True])
def test_cleanup_same_mtime(p2, mock_s3, cleanup_first):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    p = _old_file(p2.home / "dictation/audio/old.wav", b"AAAA")
    _sync(p2)
    key = key_for(p2, p)
    s = p.stat()
    replacement = p2.tmp / "replacement.wav"
    replacement.write_bytes(b"BBBB")
    os.utime(replacement, ns=(s.st_atime_ns, s.st_mtime_ns))
    replacement.replace(p)
    if cleanup_first:
        assert _cleanup(p2)["deleted"] == 0 and p.read_bytes() == b"BBBB"
    assert _sync(p2)["uploaded"] == 1
    current = key_for(p2, p)
    assert current != key and bucket.objects[current] == b"BBBB"
    assert _cleanup(p2)["deleted"] == 1 and bucket.objects[key] == b"AAAA"


def test_attach_after_cleanup(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    uid = p2.item(p2.project(p2.repo())["id"])["uid"]
    first = _old_file(p2.tmp / "first.png", b"first")
    second = _old_file(p2.tmp / "second.png", b"second")
    p2.run("items.py", "attach", uid, "--frame", first)
    _sync(p2)
    item = p2.get(uid)
    frame = Path(item["store"]) / item["frames"][0]["path"]
    os.utime(frame, ns=(first.stat().st_mtime_ns, first.stat().st_mtime_ns))
    args = ("handoff.py", "create", "--items", uid, "--oss-stdin")
    share = _run_cli(p2, *args, stdin_obj=CREDS)
    key = key_for(p2, frame)
    note = unquote(urlsplit(share["url"]).path.lstrip("/"))
    old_note = bucket.objects[note]
    assert key.encode() in old_note and bucket.objects[key] == b"first"
    assert str(frame) in _cleanup(p2)["paths"]
    result = p2.run("items.py", "attach", uid, "--frame", second)
    _sync(p2)
    assert len(result["added"]["frames"]) == 1 and len(p2.get(uid)["frames"]) == 2
    assert bucket.objects[note] == old_note and bucket.objects[key] == b"first"
    latest = _run_cli(p2, *args, stdin_obj=CREDS)
    assert key in latest["full"] and key_for(p2, frame.parent / Path(result["added"]["frames"][0]).name) in latest["full"]


def test_full_overlaps_cleanup(p2, mock_s3, monkeypatch):
    endpoint, bucket = mock_s3
    cfg = cfg_for(p2, endpoint, monkeypatch)
    p = _old_file(p2.home / "dictation/audio/old.wav", b"archived")
    _sync(p2)
    key = key_for(p2, p)
    picked, cleaned = threading.Event(), threading.Event()
    original = oss_sync.collect_sync_files
    def after_discovery(*a, **kw):
        result = original(*a, **kw)
        picked.set()
        assert cleaned.wait(8)
        return result
    monkeypatch.setattr(oss_sync, "collect_sync_files", after_discovery)
    with ThreadPoolExecutor(1) as pool:
        full = pool.submit(oss_sync.sync_files, cfg, full=True)
        try:
            assert picked.wait(5)
            assert _cleanup(p2)["deleted"] == 1
        finally:
            cleaned.set()
        assert full.result()["failed"] == 0
    assert bucket.objects[key] == b"archived" and not p.exists() and str(p) in _ledger(p2)["files"]
    assert key in _run_cli(p2, "oss_sync.py", "presign", "--file", str(p), "--stdin", stdin_obj=CREDS)["url"]


def test_native_active_session(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint)
    directory = p2.ws / "inbox/sessions/20261202-010101"
    p = _old_file(directory / "recording.mp4", b"partial")
    frame = _old_file(directory / "shots/1.png", b"frame")
    assert not (p2.home / "recording.json").exists()
    assert _sync(p2)["uploaded"] == 0
    pending = directory / ".recording-pending"
    pending.touch()
    (directory / "meta.json").write_text('{"project":"inbox"}')
    assert _sync(p2)["uploaded"] == 0
    (directory / "meta.json").write_text('{"engine":"native-app","video":"recording.mp4"}')
    assert _sync(p2)["uploaded"] == 0
    pending.unlink()
    assert _sync(p2)["uploaded"] == 3
    assert all(bucket.objects[key_for(p2, file)] == file.read_bytes() for file in (p, frame))


def test_failed_update_stale_fallback(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint)
    uid = p2.item(p2.project(p2.repo())["id"])["uid"]
    p = _old_file(p2.tmp / "current.pdf", b"old")
    p2.run("items.py", "attach", uid, "--file", p)
    args = ("handoff.py", "create", "--items", uid, "--oss-stdin")
    _run_cli(p2, *args, stdin_obj=CREDS)
    old = key_for(p2, p)
    p.write_bytes(b"updated")
    bucket.reject_auth = True
    assert not _run_cli(p2, *args, "--mark", stdin_obj=CREDS, ok=False)["ok"]
    bucket.reject_auth = False
    p.rename(p.with_name("moved.pdf"))
    res = _run_cli(p2, *args, "--mark", stdin_obj=CREDS, ok=False)
    assert res["code"] == "oss_missing_files" and bucket.objects[old] == b"old"
    assert p2.get(uid)["state"] != "handed_off"


def test_slow_state_change_after_expiry_check(p2, mock_s3, monkeypatch):
    endpoint, bucket = mock_s3
    cfg_for(p2, endpoint, monkeypatch)
    uid = p2.item(p2.project(p2.repo())["id"])["uid"]
    clock = datetime.datetime(2026, 12, 2, tzinfo=datetime.timezone.utc)
    class Clock(datetime.datetime):
        @classmethod
        def now(cls, tz=None):
            return clock.astimezone(tz)
    monkeypatch.setattr(datetime, "datetime", Clock)
    def slow_note(key):
        nonlocal clock
        clock += datetime.timedelta(seconds=55)
    bucket.block_put = slow_note
    original = handoff.item_storage.st.write_item
    def delayed_mark(*args, **kw):
        nonlocal clock
        clock += datetime.timedelta(seconds=67)
        return original(*args, **kw)
    monkeypatch.setattr(handoff.item_storage.st, "write_item", delayed_mark)
    share = handoff.create([uid], mark=True, oss_override=CREDS)
    assert share["ok"] and datetime.datetime.fromisoformat(share["expires_at"]) > clock
    assert p2.get(uid)["state"] == "handed_off"


def test_late_put_after_retry_and_cleanup(p2, mock_s3):
    import subprocess
    import sys
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    p = _old_file(p2.home / "dictation/audio/old.wav", b"AAAA")
    arrived, release = threading.Event(), threading.Event()
    def defer_first(key):
        if not arrived.is_set():
            arrived.set()
            assert release.wait(12)
    bucket.block_put = defer_first
    worker = subprocess.Popen([sys.executable, str(p2.scripts / "oss_sync.py"), "sync", "--stdin"],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=p2.env)
    try:
        worker.stdin.write(json.dumps(CREDS).encode())
        worker.stdin.close()
        assert arrived.wait(5)
        worker.terminate()
        worker.wait(timeout=4)
        p.write_bytes(b"BBBB")
        _old_file(p, b"BBBB")
        assert _sync(p2)["uploaded"] == 1
        key = key_for(p2, p)
        assert bucket.objects[key] == b"BBBB" and _cleanup(p2)["deleted"] == 1
    finally:
        release.set()
        if worker.poll() is None:
            worker.kill()
            worker.wait()
    p2.wait(lambda: b"AAAA" in bucket.objects.values(), timeout=3)
    assert bucket.objects[key] == b"BBBB"
    assert not p.exists()
    assert _sync(p2)["uploaded"] == 0
    assert key in _run_cli(p2, "oss_sync.py", "presign", "--file", str(p), "--stdin", stdin_obj=CREDS)["url"]


@pytest.mark.parametrize("legacy", [False, True])
def test_move_project_with_cloud_only_frame(p2, mock_s3, legacy):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    origin = p2.repo("original")
    proj = p2.project(origin)
    folder = origin.rename(p2.tmp / "archive")
    assert p2.project(folder)["id"] == proj["id"]
    uid = p2.item(proj["id"])["uid"]
    drop = _old_file(p2.tmp / "first.png", b"frame")
    p2.run("items.py", "attach", uid, "--frame", drop)
    _sync(p2)
    item = p2.get(uid)
    frame = Path(item["store"]) / item["frames"][0]["path"]
    os.utime(frame, ns=(drop.stat().st_mtime_ns, drop.stat().st_mtime_ns))
    _sync(p2)
    key = key_for(p2, frame)
    assert str(frame) in _cleanup(p2)["paths"]
    if legacy:
        ledger = _ledger(p2)
        ledger.pop("receipt_schema")
        ident = f"projects/{proj['id']}/{frame.relative_to(folder / '.blurt').as_posix()}"
        receipt = ledger["files"][str(frame)] = ledger["files"].pop(ident)
        legacy_key = receipt.pop("logical").split("/sources/")[0] + "/projects/" + proj["id"] + "/" + frame.relative_to(folder / ".blurt").as_posix()
        receipt.pop("sha256")
        receipt["key"] = legacy_key
        bucket.objects["test-bucket/" + legacy_key] = bucket.objects.pop(key)
        key = "test-bucket/" + legacy_key
        (p2.home / "oss-state.json").write_text(json.dumps(ledger))
    dest = folder.rename(p2.tmp / "renamed-project")
    moved = p2.run("projects.py", "add", dest)
    assert moved["project"]["id"] == proj["id"] and moved["relocated"] == str(folder)
    # A different project can now occupy the old absolute path, even down to the asset filename.
    replacement = p2.project(p2.repo(folder.name))
    assert replacement["id"] != proj["id"]
    _old_file(frame, b"different project")
    _sync(p2)
    result = _run_cli(p2, "handoff.py", "create", "--items", uid, "--oss-stdin", "--mark", stdin_obj=CREDS)
    pinned = key_for(p2, dest / frame.relative_to(folder))
    assert pinned in result["full"] and bucket.objects[pinned] == b"frame"
    if legacy:
        assert key != pinned and bucket.objects[key] == b"frame"


def test_status_after_repaired_archive(p2, mock_s3):
    endpoint, bucket = mock_s3
    _write_oss_config(p2, endpoint, cleanup_days=7)
    p = _old_file(p2.home / "dictation/audio/old.wav", b"AAAA")
    _sync(p2)
    other = _old_file(p2.home / "dictation/audio/other.wav", b"CCCC")
    _sync(p2)
    key = key_for(p2, p)
    bucket.objects[key] = b"BBBB"
    bucket.objects[key_for(p2, other)] = b"DDDD"
    assert _cleanup(p2, ok=False)["code"] == "oss_archive_changed"
    assert _run_cli(p2, "oss_sync.py", "status")["last_error"] == "oss_archive_changed"
    assert _sync(p2, "--path", str(p))["uploaded"] == 1 and bucket.objects[key_for(p2, p)] == p.read_bytes()
    assert _run_cli(p2, "oss_sync.py", "status")["last_error"] == "oss_archive_changed"
    assert _sync(p2)["uploaded"] == 1
    assert _run_cli(p2, "oss_sync.py", "status")["last_error"] is None

@pytest.mark.parametrize("prior_state", [{}, {"has_archives": False}])
def test_legacy_cleanup_history_after_removing_configuration(p2, mock_s3, prior_state):
    endpoint, _ = mock_s3
    _write_oss_config(p2, endpoint, enabled=False)
    # Shape left by the first ledger after sync and cleanup removed its last receipt.
    old = {**prior_state, "target": f"s3|{endpoint}|test-bucket|blurt", "files": {},
           "last_sync": "2026-12-01T09:00:00+00:00", "last_cleanup": "2026-12-01T10:00:00+00:00"}
    (p2.home / "oss-state.json").write_text(json.dumps(old))
    (p2.home / "config.json").write_text("{}")
    assert _run_cli(p2, "oss_sync.py", "status")["has_archives"]


def test_cancelled_recorder_leaves_no_uploadable_media(p2, mock_s3, monkeypatch):
    import sys
    import record

    endpoint, bucket = mock_s3
    cfg_for(p2, endpoint, monkeypatch)
    directory = p2.ws / "inbox/sessions/named-take"
    state_path = p2.home / "recording.json"
    monkeypatch.setattr(record, "STATE_FILE", state_path)
    monkeypatch.setattr(sys, "argv", ["record.py", "start", "--session", str(directory), "--engine", "ffmpeg"])

    def cancelled(session, *_):
        (session / "recording.mp4").write_bytes(b"partial")
        assert (session / ".recording-pending").is_file()
        assert _sync(p2)["uploaded"] == 0
        return {"event": "cancelled"}

    monkeypatch.setattr(record, "run_headless", cancelled)
    with pytest.raises(SystemExit) as result:
        record.main()
    assert result.value.code == 2 and not state_path.exists()
    assert _sync(p2)["uploaded"] == 0 and not bucket.objects


def test_review_http_lists_each_missing_path(p2, mock_s3, monkeypatch):
    import http.server
    import urllib.error
    import urllib.request
    import review

    endpoint, _ = mock_s3
    cfg_for(p2, endpoint, monkeypatch)
    monkeypatch.setenv("BLURT_OSS_ACCESS_KEY_ID", CREDS["access_key_id"])
    monkeypatch.setenv("BLURT_OSS_ACCESS_KEY_SECRET", CREDS["access_key_secret"])
    proj = p2.project(p2.repo())
    uid = p2.item(proj["id"])["uid"]
    paths = [p2.tmp / "missing A.pdf", p2.tmp / "missing B.pdf"]
    for path in paths:
        path.touch()
        p2.run("items.py", "attach", uid, "--file", path)
        path.unlink()
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), review.make_handler({"project": proj["id"]}, threading.Event()))
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        req = urllib.request.Request(f"http://127.0.0.1:{server.server_port}/api/handoff",
                                     data=json.dumps({"uids": [uid]}).encode())
        with pytest.raises(urllib.error.HTTPError) as exc:
            urllib.request.urlopen(req, timeout=5)
        error = json.load(exc.value)
        assert exc.value.code == 400 and error["code"] == "oss_missing_files"
        assert error["missing_files"] == [str(p) for p in paths]
    finally:
        server.shutdown()
        server.server_close()
        thread.join()
    assert p2.get(uid)["state"] != "handed_off"


def test_expiry_while_waiting_for_item_lock(p2, mock_s3, monkeypatch):
    endpoint, bucket = mock_s3
    cfg_for(p2, endpoint, monkeypatch)
    folder = p2.repo()
    uid = p2.item(p2.project(folder)["id"])["uid"]
    clock = datetime.datetime(2026, 12, 2, tzinfo=datetime.timezone.utc)
    waiting = threading.Event()
    original = handoff.item_storage.st.Store.lock

    class Clock(datetime.datetime):
        @classmethod
        def now(cls, tz=None):
            return clock.astimezone(tz)

    def about_to_lock(store):
        waiting.set()
        return original(store)

    monkeypatch.setattr(datetime, "datetime", Clock)
    monkeypatch.setattr(handoff.item_storage.st.Store, "lock", about_to_lock)
    with ThreadPoolExecutor(1) as pool:
        with oss_sync.file_lock(folder / ".blurt/.lock"):
            result = pool.submit(handoff.create, [uid], mark=True, oss_override=CREDS)
            assert waiting.wait(8)
            assert not result.done()
            clock += datetime.timedelta(minutes=3)
        share = result.result(timeout=8)
    assert datetime.datetime.fromisoformat(share["expires_at"]) > clock
    assert len([key for key in bucket.objects if "/shares/" in key]) == 2
    assert p2.get(uid)["work"]["handoff"] == share["id"]
