"""End-to-end tests for in-recording screenshot voice memos (Direction A):
- transcribe.py fallback on recording sessions (missing or null "said", skipping deleted shots)
- frames.py marks exposing text, said_note, voice (including shots not in events.jsonl)
- items.py auto-backfill on ingest / set-frames, asset import, relativize, cross-project move, cloud-mirror
- standalone snaps (captures.py) remain unaffected
- store.py Markdown round-trip, handoff.py rendering & OSS refs, export_local.py bundle
"""
from __future__ import annotations

import json
import struct
import sys
import wave
import zipfile
from pathlib import Path
from types import SimpleNamespace

import pytest

SCRIPTS = Path(__file__).resolve().parents[1] / "skills" / "blurt" / "scripts"
sys.path.insert(0, str(SCRIPTS))


def _write_png(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    # 1x1 transparent PNG
    path.write_bytes(
        b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"
        b"\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\nIDATx\x9cc\x00\x01"
        b"\x00\x00\x05\x00\x01\r\n-\xb4\x00\x00\x00\x00IEND\xaeB`\x82"
    )


def _write_wav(path: Path, seconds: float = 0.25, sr: int = 16000) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    n = int(seconds * sr)
    with wave.open(str(path), "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(sr)
        wf.writeframes(struct.pack("<" + "h" * n, *([0] * n)))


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


def test_transcribe_pending_shots_on_recording_session(tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
    import transcribe

    session = tmp_path / "20261204-120000"
    session.mkdir()
    (session / "recording.mp4").write_bytes(b"fake-mp4")
    _write_png(session / "shots" / "001.png")
    _write_wav(session / "shots" / "001.wav")
    _write_png(session / "shots" / "002.png")
    _write_wav(session / "shots" / "002.wav")
    _write_png(session / "shots" / "003.png")
    _write_wav(session / "shots" / "003.wav")
    _write_png(session / "shots" / "004.png")
    _write_wav(session / "shots" / "004.wav")

    lines = [
        {"n": 1, "t": 14.0, "file": "shots/001.png", "voice": "shots/001.wav"},  # missing said
        {"n": 2, "t": 31.0, "file": "shots/002.png", "voice": "shots/002.wav", "said": None},  # null said (snap.rs timeout)
        {"n": 3, "t": 40.0, "file": "shots/003.png", "voice": "shots/003.wav", "said": "already done"},
        {"n": 4, "t": 45.0, "file": "shots/004.png", "voice": "shots/004.wav", "deleted": True},
    ]
    (session / "shots.jsonl").write_text("\n".join(json.dumps(x) for x in lines) + "\n", encoding="utf-8")

    monkeypatch.setattr(transcribe, "resolve_backend", lambda a, role: "dummy")
    monkeypatch.setattr(transcribe, "throttle", lambda *args, **kwargs: None)
    monkeypatch.setattr(transcribe, "make_backend", lambda *args, **kwargs: object())
    monkeypatch.setattr(transcribe, "load_audio", lambda p: [0.0] * 1600)

    seen_calls = []

    def fake_track(samples, backend, name, workers, quiet=False, team_meta=None):
        idx = len(seen_calls) + 1
        seen_calls.append(idx)
        return [(0.0, 1.0, f"transcribed shot {idx}")], 1.0, 0.0

    monkeypatch.setattr(transcribe, "transcribe_track", fake_track)

    args = SimpleNamespace(force=False, threads=1, concurrency=1, backend=None, model=None, prompt=None)
    done = transcribe.transcribe_pending_shots(session, args)
    assert [d["n"] for d in done] == [1, 2]
    latest = transcribe.read_shots(session)
    assert latest[1]["said"] == "transcribed shot 1"
    assert latest[2]["said"] == "transcribed shot 2"
    assert latest[3]["said"] == "already done"
    assert "said" not in latest[4]


def test_frames_marks_includes_voice_and_unindexed_shots(tmp_path: Path):
    import frames

    session = tmp_path / "20261204-120100"
    session.mkdir()
    video = session / "recording.mp4"
    video.write_bytes(b"fake")
    (session / "transcript.json").write_text(json.dumps({"segments": [{"start": 10.0, "end": 18.0, "text": "main track"}]}), encoding="utf-8")
    (session / "events.jsonl").write_text(json.dumps({"type": "snap", "n": 1, "t": 14.2, "file": "shots/001.png"}) + "\n", encoding="utf-8")
    shots = [
        {"n": 1, "t": 14.2, "file": "shots/001.png", "marked": "shots/001.marked.png", "voice": "shots/001.wav", "said": "button too dim"},
        {"n": 2, "t": 31.5, "file": "shots/002.png", "text": "modal stuck", "voice": "shots/002.wav", "said": "close manually"},
    ]
    (session / "shots.jsonl").write_text("\n".join(json.dumps(x) for x in shots) + "\n", encoding="utf-8")

    res = frames.marks(video)
    assert len(res["snaps"]) == 2
    s1, s2 = res["snaps"]
    assert s1["said_note"] == "button too dim"
    assert s1["voice"] == "shots/001.wav"
    assert s1["has_voice"] is True
    assert s2["n"] == 2
    assert s2["text"] == "modal stuck"
    assert s2["said_note"] == "close manually"
    assert s2["voice"] == "shots/002.wav"


def test_ingest_set_frames_backfill_handoff_export_and_cloud_mirror(env_home, tmp_path: Path):
    import captures
    import export_local
    import handoff
    import items
    import projects
    import store as st

    _, ws = env_home
    session = ws / "inbox" / "sessions" / "20261204-121000"
    session.mkdir(parents=True)
    (session / "recording.mp4").write_bytes(b"not-a-real-video")
    _write_png(session / "shots" / "001.marked.png")
    _write_wav(session / "shots" / "001.wav")
    _write_png(session / "shots" / "002.png")
    _write_wav(session / "shots" / "002.wav")
    _write_png(session / "frames" / "I-001-3.png")

    shots = [
        {
            "n": 1,
            "t": 14.2,
            "file": "shots/001.png",
            "marked": "shots/001.marked.png",
            "text": "保存按钮看不清",
            "said": "保存按钮看不清",  # identical to text with voice -> kept in note only
            "voice": "shots/001.wav",
        },
        {
            "n": 2,
            "t": 31.0,
            "file": "shots/002.png",
            "text": "保存后未关闭",
            "said": "点保存后弹窗还挂在页面上，得手动关闭。",
            "voice": "shots/002.wav",
        },
    ]
    (session / "shots.jsonl").write_text("\n".join(json.dumps(x, ensure_ascii=False) for x in shots) + "\n", encoding="utf-8")
    (session / "meta.json").write_text(json.dumps({"video": "recording.mp4", "organize": {"split": False}}), encoding="utf-8")
    # Agent only passes frame paths — items.py must auto-backfill text, note, voice, and t
    (session / "items.json").write_text(
        json.dumps(
            {
                "source_video": "recording.mp4",
                "language": "zh",
                "items": [
                    {
                        "id": "I-001",
                        "kind": "issue",
                        "title": "深色模式保存按钮和弹窗问题",
                        "quote": "主音轨内容",
                        "frames": [
                            {"path": "shots/001.marked.png"},
                            {"path": "shots/002.png"},
                            {"path": "frames/I-001-3.png", "t": 42.0, "caption": "普通抽帧"},
                        ],
                    }
                ],
            },
            ensure_ascii=False,
        ),
        encoding="utf-8",
    )

    res = items.ingest(session)
    assert res["ok"] and len(res["items"]) == 1
    uid = res["items"][0]["uid"]
    got = items.get(None, uid)["item"]
    assert len(got["frames"]) == 3

    f1, f2, f3 = got["frames"]
    # Shot 1: text == said with wav -> deduplicated into note + voice
    assert f1["t"] == 14.2
    assert "text" not in f1
    assert f1["note"] == "保存按钮看不清"
    assert Path(f1["voice"]).is_file() and f"assets/{uid}/voice-" in f1["voice"].replace("\\", "/")

    # Shot 2: distinct typed text + voice note + wav
    assert f2["t"] == 31.0
    assert f2["text"] == "保存后未关闭"
    assert f2["note"] == "点保存后弹窗还挂在页面上，得手动关闭。"
    assert Path(f2["voice"]).is_file() and f2["voice"] != f1["voice"]

    # Frame 3: ordinary extracted frame -> no shot note or voice
    assert f3["caption"] == "普通抽帧"
    assert "text" not in f3 and "note" not in f3 and "voice" not in f3

    # Disk front-matter stores relative paths & Markdown body renders notes
    md_path = Path(got["path"])
    raw_md = md_path.read_text(encoding="utf-8")
    assert "保存后未关闭" in raw_md
    assert "点保存后弹窗还挂在页面上" in raw_md
    parsed = st.read_item(md_path)
    assert parsed["frames"][0]["voice"].startswith(f"assets/{uid}/voice-")
    assert parsed["frames"][1]["voice"].startswith(f"assets/{uid}/voice-")

    # User op removing frame 3 relativizes remaining frame voice paths back to relative store paths
    items.apply_user_ops({"project": "inbox"}, [{"op": "set", "id": uid, "set": {"frames": [f1, f2]}}])
    parsed_after = st.read_item(md_path)
    assert len(parsed_after["frames"]) == 2
    assert parsed_after["frames"][0]["voice"].startswith(f"assets/{uid}/")
    assert parsed_after["frames"][1]["voice"].startswith(f"assets/{uid}/")

    # Cross-project move carries frame voice assets along cleanly
    proj_dir = tmp_path / "proj-a"
    proj_dir.mkdir()
    proj = projects.cmd_add(str(proj_dir), name="ProjA", key="PA")["project"]
    moved = items.move(None, [uid], proj["id"])
    assert moved["ok"]
    moved_item = items.get(None, uid)["item"]
    assert Path(moved_item["frames"][0]["voice"]).is_file()
    assert str(proj_dir) in moved_item["frames"][0]["voice"]

    # Local handoff includes typed note, screenshot note, and voice reference (plus OSS refs)
    refs = handoff._referenced_files([moved_item])
    assert any(p.name.startswith("voice-") for p in refs)
    md_handoff = handoff.render("H-1", "2026-12-04T12:00:00Z", [moved_item], proj, "zh")
    assert "文字备注: 保存后未关闭" in md_handoff
    assert "截图备注: 点保存后弹窗还挂在页面上，得手动关闭。" in md_handoff
    assert "截图语音（上方截图备注的原始录音，已转写）:" in md_handoff

    # Export bundle includes voices/ and notes in summary.md
    bundle_zip = tmp_path / "handoff.zip"
    export_local.bundle([moved_item], bundle_zip, title="Export", lang="zh")
    with zipfile.ZipFile(bundle_zip) as zf:
        names = zf.namelist()
        assert any("/voices/" in n and n.endswith(".wav") for n in names)
        summary = zf.read(next(n for n in names if n.endswith("summary.md"))).decode("utf-8")
        assert "保存后未关闭" in summary
        assert "点保存后弹窗还挂在页面上" in summary

    # Cloud mirror preserves frame text, note, and copies downloaded voice wav into assets/<uid>/
    dl_png = tmp_path / "dl.png"
    dl_wav = tmp_path / "dl.wav"
    _write_png(dl_png)
    _write_wav(dl_wav)
    mirror_uid = items.new_ulid()
    mres = items.cloud_mirror(
        {
            "items": [
                {
                    "uid": mirror_uid,
                    "item_code": "PA-99",
                    "project_id": proj["id"],
                    "kind": "issue",
                    "state": "todo",
                    "title": "Mirrored item",
                    "local_frames": [
                        {
                            "path": str(dl_png),
                            "t": 14.0,
                            "text": "typed cloud",
                            "note": "voice cloud note",
                            "voice": str(dl_wav),
                        }
                    ],
                }
            ]
        }
    )
    assert mres["ok"]
    mirrored = items.get(None, mirror_uid)["item"]
    mf = mirrored["frames"][0]
    assert mf["text"] == "typed cloud"
    assert mf["note"] == "voice cloud note"
    assert Path(mf["voice"]).is_file() and f"assets/{mirror_uid}/cloud-voice-01.wav" in mf["voice"].replace("\\", "/")

    # Standalone snap (captures.py) keeps its original structure (no per-frame note/voice duplication)
    snap_session = ws / "inbox" / "sessions" / "20261204-122000-shots"
    snap_session.mkdir(parents=True)
    _write_png(snap_session / "shots" / "001.png")
    _write_wav(snap_session / "shots" / "001.wav")
    (snap_session / "meta.json").write_text(json.dumps({"mode": "shots"}), encoding="utf-8")
    (snap_session / "shots.jsonl").write_text(
        json.dumps({"n": 1, "file": "shots/001.png", "voice": "shots/001.wav", "said": "standalone snap note"}) + "\n",
        encoding="utf-8",
    )
    filed = captures.file_captures(snap_session, [1], project="inbox", lang="zh")
    snap_uid = filed["items"][0]["uid"]
    snap_item = items.get(None, snap_uid)["item"]
    assert snap_item["quote"] == "standalone snap note"
    assert snap_item["source"]["voice"].endswith("001.wav")
    assert "note" not in snap_item["frames"][0]
    assert "voice" not in snap_item["frames"][0]
