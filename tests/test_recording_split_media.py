"""End-to-end tests for recording split-items mode, auto-clip generation, layered cloud mirror,
owner-only session context, handoff clip rendering, and OSS original-video archival policy."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

_NEED_FFMPEG = pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="requires ffmpeg")

SCRIPTS = Path(__file__).resolve().parents[1] / "skills" / "blurt" / "scripts"
sys.path.insert(0, str(SCRIPTS))


def _make_sample_video(out: Path, seconds: float = 4.0) -> None:
    out.parent.mkdir(parents=True, exist_ok=True)
    r = subprocess.run(
        [
            "ffmpeg", "-nostdin", "-loglevel", "error", "-y",
            "-f", "lavfi", "-i", f"color=c=blue:s=320x240:d={seconds}",
            "-f", "lavfi", "-i", f"anullsrc=r=16000:cl=mono:d={seconds}",
            "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
            str(out),
        ],
        capture_output=True,
    )
    assert r.returncode == 0, r.stderr.decode(errors="replace")


@pytest.fixture
def env_home(tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
    home = tmp_path / "home"
    ws = tmp_path / "workspace"
    home.mkdir()
    ws.mkdir()
    monkeypatch.setenv("BLURT_HOME", str(home))
    monkeypatch.setenv("BLURT_WORKSPACE", str(ws))
    monkeypatch.setenv("BLURT_NO_INDEX", "1")
    return home, ws


@_NEED_FFMPEG
def test_auto_clip_single_item_and_split_modes(env_home):
    import _common
    import items

    _, ws = env_home
    # 1. Single-item mode (organize.split = false): auto-cuts full recording into assets/<uid>/clip.mp4
    s1 = ws / "inbox" / "sessions" / "20261204-100000"
    _make_sample_video(s1 / "recording.mp4", seconds=3.0)
    (s1 / "meta.json").write_text(json.dumps({
        "video": "recording.mp4",
        "duration": 3.0,
        "organize": {"split": False},
    }), encoding="utf-8")
    (s1 / "items.json").write_text(json.dumps({
        "source_video": "recording.mp4",
        "items": [{"id": "I-001", "kind": "issue", "title": "Single item bug", "actual": "Broken"}],
    }), encoding="utf-8")

    res1 = items.ingest(s1)
    assert res1["ok"] and len(res1["items"]) == 1
    uid1 = res1["items"][0]["uid"]
    got1 = items.get(None, uid1)["item"]
    assert got1["source"]["split"] is False
    assert got1.get("clip") and Path(got1["clip"]).is_file()
    assert got1.get("time") == {"start": 0.0, "end": 3.0}

    # 2. Split-items mode (organize.split = true): auto-cuts per-item trimmed clip
    s2 = ws / "inbox" / "sessions" / "20261204-101500"
    _make_sample_video(s2 / "recording.mp4", seconds=5.0)
    (s2 / "meta.json").write_text(json.dumps({
        "video": "recording.mp4",
        "duration": 5.0,
        "organize": {"split": True},
    }), encoding="utf-8")
    (s2 / "items.json").write_text(json.dumps({
        "source_video": "recording.mp4",
        "items": [
            {"id": "I-001", "kind": "issue", "title": "First bug", "time": {"start": 0.5, "end": 2.0}},
            {"id": "I-002", "kind": "idea", "title": "Second idea", "time": {"start": 3.0, "end": 4.5}},
        ],
    }), encoding="utf-8")

    res2 = items.ingest(s2)
    assert res2["ok"] and len(res2["items"]) == 2
    for entry in res2["items"]:
        it = items.get(None, entry["uid"])["item"]
        assert it["source"]["split"] is True
        assert it.get("clip") and Path(it["clip"]).is_file()

    # 3. Direct _common.cut_clip atomic write check (no stray tmp files)
    out_clip = s2 / "clips" / "manual.mp4"
    info = _common.cut_clip(s2 / "recording.mp4", 0.5, 2.5, out_clip, max_mb=5.0)
    assert Path(info["clip"]).is_file()
    assert not list((s2 / "clips").glob("*.tmp.mp4"))


def test_cloud_mirror_clip_and_owner_only_session_context(env_home, tmp_path: Path):
    import items

    _, ws = env_home
    clip_src = tmp_path / "downloaded-clip.mp4"
    clip_src.write_bytes(b"fake-mp4-bytes")

    # Mirror one owner item and one read-only shared item from the same session
    owner_uid = items.new_ulid()
    shared_uid = items.new_ulid()
    payload = {
        "items": [
            {
                "uid": owner_uid,
                "item_code": "IN-00001",
                "project_id": "inbox",
                "kind": "issue",
                "state": "todo",
                "title": "Owner item",
                "permission": "owner",
                "visibility": "shared",
                "version": 1,
                "local_clip": str(clip_src),
                "source_meta": {
                    "source_type": "recording",
                    "session_id": "20261204-110000",
                    "source_video_file_id": "uf_private_video_1",
                    "time": {"start": 10.0, "end": 25.0},
                },
            },
            {
                "uid": shared_uid,
                "item_code": "IN-00002",
                "project_id": "inbox",
                "kind": "issue",
                "state": "todo",
                "title": "Shared item",
                "permission": "read",
                "visibility": "shared",
                "version": 1,
                "owner_name": "Alice",
                "local_clip": str(clip_src),
                "source_meta": {
                    "source_type": "recording",
                    "session_id": "20261204-110000",
                    "source_video_file_id": "uf_private_video_1",
                    "time": {"start": 30.0, "end": 45.0},
                },
            },
        ],
        "prune_uids": [],
    }
    res = items.cloud_mirror(payload)
    assert res["ok"]

    doc = items.make_doc({"project": "inbox"})
    by_uid = {i["uid"]: i for i in doc["items"]}

    owner_doc = by_uid[owner_uid]
    assert owner_doc.get("clip") and Path(owner_doc["clip"]).is_file()
    assert owner_doc.get("time") == {"start": 10.0, "end": 25.0}
    assert owner_doc.get("_session_context") is not None
    assert owner_doc["_session_context"]["video_file_id"] == "uf_private_video_1"

    shared_doc = by_uid[shared_uid]
    assert shared_doc.get("clip") and Path(shared_doc["clip"]).is_file()
    assert shared_doc.get("_readonly") is True
    assert "_session_context" not in shared_doc
    assert "cloud_source_video_file_id" not in shared_doc


@_NEED_FFMPEG
def test_handoff_renders_clip_and_time(env_home):
    import handoff
    import items

    _, ws = env_home
    s = ws / "inbox" / "sessions" / "20261204-120000"
    _make_sample_video(s / "recording.mp4", seconds=2.0)
    (s / "meta.json").write_text(json.dumps({"video": "recording.mp4", "duration": 2.0, "organize": {"split": False}}), encoding="utf-8")
    (s / "items.json").write_text(json.dumps({
        "source_video": "recording.mp4",
        "items": [{"id": "I-001", "kind": "issue", "title": "Clip handoff test", "time": {"start": 0.0, "end": 2.0}}],
    }), encoding="utf-8")
    uid = items.ingest(s)["items"][0]["uid"]
    it = items.get(None, uid)["item"]

    refs = handoff._referenced_files([it])
    assert any(p.name.startswith("clip") for p in refs)

    zh = handoff.render_item(1, it, "zh")
    assert "录屏区间 0:00–0:02" in zh
    assert "**视频片段**" in zh

    en = handoff.render_item(1, it, "en")
    assert "Recording span 0:00–0:02" in en
    assert "**Video clip**" in en


@pytest.mark.parametrize("in_project", [False, True], ids=["inbox", "project"])
def test_oss_sync_skips_original_video_when_disabled_or_all_discarded(env_home, in_project):
    import items
    import oss_sync
    import projects

    home, ws = env_home
    store_root = ws / "inbox"
    if in_project:
        project_dir = ws / "demo"
        project_dir.mkdir()
        projects.cmd_add(str(project_dir))
        store_root = project_dir / ".blurt"
    s = store_root / "sessions" / "20261204-130000"
    s.mkdir(parents=True)
    rec = s / "recording.mp4"
    rec.write_bytes(b"raw-video-bytes")
    (s / "meta.json").write_text(json.dumps({"video": "recording.mp4", "duration": 10.0}), encoding="utf-8")
    (s / "items.json").write_text(json.dumps({
        "source_video": "recording.mp4",
        "items": [{"id": "I-001", "kind": "note", "title": "Disposable note"}],
    }), encoding="utf-8")
    os.environ["BLURT_SKIP_AUTO_CLIP"] = "1"
    try:
        uid = items.ingest(s)["items"][0]["uid"]
    finally:
        os.environ.pop("BLURT_SKIP_AUTO_CLIP", None)

    # Default: archive_original_video = true, item is active -> recording.mp4 IS collected
    files_default = {p for p, _ in oss_sync.collect_sync_files()}
    assert rec.resolve() in files_default

    # Config toggle off: archive_original_video = false -> recording.mp4 is SKIPPED
    (home / "config.json").write_text(json.dumps({"storage": {"oss": {"archive_original_video": False}}}), encoding="utf-8")
    files_off = {p for p, _ in oss_sync.collect_sync_files()}
    assert rec.resolve() not in files_off

    # Turn back on, discard all items in session -> recording.mp4 is SKIPPED
    (home / "config.json").write_text(json.dumps({"storage": {"oss": {"archive_original_video": True}}}), encoding="utf-8")
    items.change_state(None, [uid], None, "discard", {}, by="user")
    files_discarded = {p for p, _ in oss_sync.collect_sync_files()}
    assert rec.resolve() not in files_discarded

    # Restore item -> recording.mp4 is INCLUDED again
    items.change_state(None, [uid], None, "restore", {}, by="user")
    files_restored = {p for p, _ in oss_sync.collect_sync_files()}
    assert rec.resolve() in files_restored

    # video_only session is NOT skipped by all-discarded check
    vo = ws / "inbox" / "sessions" / "20261204-131500"
    vo.mkdir(parents=True)
    vo_rec = vo / "recording.mp4"
    vo_rec.write_bytes(b"video-only-bytes")
    (vo / "meta.json").write_text(json.dumps({"video": "recording.mp4", "video_only": True}), encoding="utf-8")
    files_vo = {p for p, _ in oss_sync.collect_sync_files()}
    assert vo_rec.resolve() in files_vo
