"""Unit tests for Team Cloud Python sync & handoff bridges:
- projects.py sync-cloud (cloud-backed projects under $BLURT_HOME/cloud/projects)
- items.py cloud-mirror (mirroring remote & read-only shared items, pruning removed items)
- handoff.py create --team-stdin (calling Team Server POST /api/v1/handoff)
- oss_sync.py status reading team-presigned ledger
"""
from __future__ import annotations

import http.server
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1] / "skills" / "blurt" / "scripts"


def run_script(name: str, *args: str, env: dict[str, str], stdin_obj: dict | None = None) -> tuple[int, dict]:
    p = subprocess.run(
        [sys.executable, str(SCRIPTS / name), *args],
        input=json.dumps(stdin_obj, ensure_ascii=False) if stdin_obj is not None else None,
        capture_output=True,
        text=True,
        encoding="utf-8",
        env=env,
        timeout=30,
    )
    line = next((ln for ln in reversed(p.stdout.splitlines()) if ln.startswith("{")), "{}")
    return p.returncode, json.loads(line)


class TeamSyncBridgeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        self.home = root / "home"
        self.ws = root / "ws"
        self.home.mkdir()
        self.ws.mkdir()
        self.env = {
            **os.environ,
            "BLURT_HOME": str(self.home),
            "BLURT_WORKSPACE": str(self.ws),
            "YAPPER_HOME": str(self.home),
            "YAPPER_WORKSPACE": str(self.ws),
        }

    def tearDown(self):
        self.tmp.cleanup()

    def test_projects_sync_cloud_drops_legacy_local_projects_even_without_prune(self):
        local_dir = Path(self.tmp.name) / "legacy-local"
        local_dir.mkdir()
        rc, added = run_script("projects.py", "add", str(local_dir), env=self.env)
        self.assertEqual(rc, 0, added)
        legacy_id = added["project"]["id"]
        cloud_id = "01JPRJ00000000000000000099"
        rc, out = run_script(
            "projects.py", "sync-cloud", "--stdin",
            env=self.env,
            stdin_obj={
                "prune": False,
                "projects": [
                    {"id": cloud_id, "name": "CloudOnly", "key": "CLD", "permission": "owner", "visibility": "private"},
                ],
            },
        )
        self.assertEqual(rc, 0, out)
        ids = [p["id"] for p in out["projects"]]
        self.assertEqual(ids, [cloud_id])
        self.assertNotIn(legacy_id, ids)
        # Local folder on disk is never deleted
        self.assertTrue((local_dir / ".blurt").is_dir())

    def test_projects_sync_cloud_keeps_the_daily_report_switch(self):
        on_id = "01JPRJ00000000000000000011"
        off_id = "01JPRJ00000000000000000012"
        rc, out = run_script(
            "projects.py", "sync-cloud", "--stdin",
            env=self.env,
            stdin_obj={
                "prune": True,
                "projects": [
                    {"id": on_id, "name": "Checkout", "key": "CHK", "permission": "owner",
                     "visibility": "private", "daily_report_enabled": True, "overview_enabled": True},
                    {"id": off_id, "name": "Mobile", "key": "MOB", "permission": "owner", "visibility": "public"},
                ],
            },
        )
        self.assertEqual(rc, 0, out)
        by_id = {p["id"]: p for p in out["projects"]}
        self.assertIs(by_id[on_id]["daily_report_enabled"], True)
        self.assertIs(by_id[off_id]["daily_report_enabled"], False)
        self.assertIs(by_id[on_id]["overview_enabled"], True)
        self.assertIs(by_id[off_id]["overview_enabled"], False)

        rc, listed = run_script("projects.py", "list", env=self.env)
        self.assertEqual(rc, 0, listed)
        self.assertIs({p["id"]: p for p in listed["projects"]}[on_id]["daily_report_enabled"], True)
        self.assertIs({p["id"]: p for p in listed["projects"]}[on_id]["overview_enabled"], True)

    def test_projects_sync_cloud_and_items_cloud_mirror_with_readonly_guard(self):
        proj_id = "01JPRJ00000000000000000001"
        shared_proj_id = "01JPRJ00000000000000000002"
        rc, out = run_script(
            "projects.py", "sync-cloud", "--stdin",
            env=self.env,
            stdin_obj={
                "prune": True,
                "projects": [
                    {"id": proj_id, "name": "Checkout", "key": "CHK", "permission": "owner", "visibility": "private"},
                    {"id": shared_proj_id, "name": "Mobile", "key": "MOB", "permission": "read", "visibility": "shared", "owner_name": "Alice"},
                ],
            },
        )
        self.assertEqual(rc, 0, out)
        self.assertTrue(out["ok"])
        self.assertEqual(len(out["projects"]), 2)
        self.assertTrue((self.home / "cloud" / "projects" / proj_id / ".blurt").is_dir())

        frame_file = Path(self.tmp.name) / "shot.png"
        frame_file.write_bytes(b"\x89PNG\r\n\x1a\nfake")

        item_uid = "01JTEM00000000000000000001"
        ro_uid = "01JTEM00000000000000000002"
        rc, m_out = run_script(
            "items.py", "cloud-mirror", "--stdin",
            env=self.env,
            stdin_obj={
                "items": [
                    {
                        "uid": item_uid,
                        "item_code": "CHK-00001",
                        "project_id": proj_id,
                        "kind": "issue",
                        "state": "new",
                        "title": "Checkout fails",
                        "quote": "pay button broken",
                        "body_md": "Repro details",
                        "permission": "owner",
                        "visibility": "private",
                        "version": 2,
                        "local_frames": [{"path": str(frame_file), "caption": "500"}],
                    },
                    {
                        "uid": ro_uid,
                        "item_code": "MOB-00002",
                        "project_id": shared_proj_id,
                        "kind": "note",
                        "state": "todo",
                        "title": "Shared readonly note",
                        "owner_name": "Alice",
                        "permission": "read",
                        "visibility": "shared",
                        "version": 1,
                    },
                ],
            },
        )
        self.assertEqual(rc, 0, m_out)
        self.assertEqual(m_out["mirrored"], 2)

        # Read-only shared item must expose _readonly=True in doc and reject user-ops
        rc, doc_out = run_script("items.py", "doc", "--project", shared_proj_id, env=self.env)
        self.assertEqual(rc, 0, doc_out)
        ro_item = next(i for i in doc_out["doc"]["items"] if i["uid"] == ro_uid)
        self.assertTrue(ro_item.get("_readonly"))

        rc, ops_out = run_script(
            "items.py", "user-ops", "--project", shared_proj_id, "--stdin",
            env=self.env,
            stdin_obj={"ops": [{"op": "set", "id": ro_uid, "set": {"title": "hacked"}, "unset": []}]},
        )
        self.assertNotEqual(rc, 0)
        self.assertEqual(ops_out["code"], "forbidden")

        # Prune unshared item
        rc, p_out = run_script("items.py", "cloud-mirror", "--stdin", env=self.env, stdin_obj={"items": [], "prune_uids": [ro_uid]})
        self.assertEqual(rc, 0, p_out)
        self.assertEqual(p_out["pruned"], 1)

    def test_handoff_team_stdin(self):
        captured: dict = {}

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                length = int(self.headers.get("Content-Length") or 0)
                captured["path"] = self.path
                captured["auth"] = self.headers.get("Authorization")
                captured["body"] = json.loads(self.rfile.read(length).decode("utf-8"))
                resp = {
                    "ok": True,
                    "id": "H-01JHANDOFF0000000000000001",
                    "url": "https://oss.example.com/handoff/H-1.md?sig=abc",
                    "instruction": "请处理 CHK-1，详情和截图见 https://oss.example.com/handoff/H-1.md?sig=abc",
                    "full": "# Checkout · CHK-1\n![截图 1](https://oss.example.com/get/f1)",
                    "items": captured["body"]["item_ids"],
                    "ttl_minutes": 10,
                    "expires_at": "2026-12-03T12:00:00Z",
                }
                raw = json.dumps(resp, ensure_ascii=False).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def log_message(self, *args):
                pass

        srv = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        try:
            uid = "01JTEM00000000000000000099"
            rc, out = run_script(
                "handoff.py", "create", "--items", uid, "--lang", "zh", "--mark", "--team-stdin",
                env=self.env,
                stdin_obj={"server_url": f"http://127.0.0.1:{srv.server_address[1]}", "access_token": "tok-123"},
            )
            self.assertEqual(rc, 0, out)
            self.assertTrue(out["ok"])
            self.assertEqual(captured["path"], "/api/v1/handoff")
            self.assertEqual(captured["auth"], "Bearer tok-123")
            self.assertEqual(captured["body"]["item_ids"], [uid])
            self.assertEqual(captured["body"]["lang"], "zh")
            self.assertTrue(captured["body"]["mark"])
            self.assertIn("https://oss.example.com/handoff/H-1.md", out["instruction"])
            self.assertNotIn("/Users/", out["full"])
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
