from __future__ import annotations

import sys
from pathlib import Path

TESTS_DIR = Path(__file__).resolve().parent
SCRIPTS = TESTS_DIR.parent / "skills" / "blurt" / "scripts"
for _p in (str(TESTS_DIR), str(SCRIPTS)):
    if _p not in sys.path:
        sys.path.insert(0, _p)

import oss_sync  # noqa: E402
from test_team_client import _MockServer  # noqa: E402


def test_oss_sync_team_presigned_roundtrip(tmp_path: Path, monkeypatch):
    home = tmp_path / "home"
    ws = tmp_path / "ws"
    shots = ws / "inbox" / "sessions" / "20261202-100000-shots"
    shots.mkdir(parents=True)
    img = shots / "001.png"
    img.write_bytes(b"pngbytes")
    home.mkdir(parents=True)

    monkeypatch.setenv("BLURT_HOME", str(home))
    monkeypatch.setenv("BLURT_WORKSPACE", str(ws))
    monkeypatch.setattr(oss_sync, "blurt_home", lambda: home)
    monkeypatch.setattr(oss_sync, "blurt_workspace", lambda: ws)

    srv = _MockServer()
    try:
        res1 = oss_sync.sync_team_files(srv.base_url, "jwt-token-xyz", only_paths=[img])
        assert res1["ok"] is True
        assert res1["mode"] == "team-presigned"
        assert res1["uploaded"] == 1
        assert res1["skipped"] == 0

        # Second incremental sync skips unchanged file
        res2 = oss_sync.sync_team_files(srv.base_url, "jwt-token-xyz", only_paths=[img])
        assert res2["ok"] is True
        assert res2["uploaded"] == 0
        assert res2["skipped"] == 1
    finally:
        srv.close()
