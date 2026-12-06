"""Locking tests for projects.json read-modify-write operations (use vs sync-cloud)."""
from __future__ import annotations

import errno
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

SCRIPTS = Path(__file__).resolve().parents[1] / "skills" / "blurt" / "scripts"
sys.path.insert(0, str(SCRIPTS))
import _common  # noqa: E402


def _run_projects(*args: str, env: dict[str, str], stdin_obj: dict | None = None) -> tuple[int, dict]:
    p = subprocess.run(
        [sys.executable, str(SCRIPTS / "projects.py"), *args],
        input=json.dumps(stdin_obj, ensure_ascii=False) if stdin_obj is not None else None,
        capture_output=True,
        text=True,
        encoding="utf-8",
        env=env,
        timeout=30,
    )
    line = next((ln for ln in reversed(p.stdout.splitlines()) if ln.startswith("{")), "{}")
    return p.returncode, json.loads(line)


class ProjectsLockTests(unittest.TestCase):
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
            "BLURT_NO_INDEX": "1",
        }
        self.p1 = "01JPRJLOCK0000000000000001"
        self.p2 = "01JPRJLOCK0000000000000002"
        self.p3 = "01JPRJLOCK0000000000000003"
        rc, out = _run_projects(
            "sync-cloud", "--stdin",
            env=self.env,
            stdin_obj={
                "prune": True,
                "projects": [
                    {"id": self.p1, "name": "Alpha", "key": "ALP", "permission": "owner", "visibility": "public"},
                    {"id": self.p2, "name": "Beta", "key": "BET", "permission": "write", "visibility": "private"},
                ],
            },
        )
        self.assertEqual(rc, 0, out)

    def tearDown(self):
        self.tmp.cleanup()

    def test_concurrent_use_and_sync_cloud_preserve_both_updates(self):
        """Running `projects.py use` and `projects.py sync-cloud` concurrently across processes never loses
        either the updated `current` project or the newly synced project list."""
        for i in range(6):
            target = self.p1 if i % 2 == 0 else self.p2
            extra_id = f"01JPRJEXTRA0000000000000{i:02d}"
            payload = {
                "prune": True,
                "projects": [
                    {"id": self.p1, "name": "Alpha", "key": "ALP", "permission": "owner", "visibility": "public"},
                    {"id": self.p2, "name": "Beta", "key": "BET", "permission": "write", "visibility": "private"},
                    {"id": extra_id, "name": f"Extra {i}", "key": f"EX{i}", "permission": "owner", "visibility": "private"},
                ],
            }
            # Hold .projects.lock briefly so both child processes launch and contend at the exact same instant.
            lock_path = self.home / ".projects.lock"
            results: dict[str, tuple[int, dict]] = {}

            def run_use(t=target):
                results["use"] = _run_projects("use", t, env=self.env)

            def run_sync(pl=payload):
                results["sync"] = _run_projects("sync-cloud", "--stdin", env=self.env, stdin_obj=pl)

            with _common.file_lock(lock_path):
                t_use = threading.Thread(target=run_use)
                t_sync = threading.Thread(target=run_sync)
                t_use.start()
                t_sync.start()
                time.sleep(0.15)
            t_use.join(timeout=30)
            t_sync.join(timeout=30)

            self.assertEqual(results["use"][0], 0, results["use"])
            self.assertEqual(results["sync"][0], 0, results["sync"])
            reg = json.loads((self.home / "projects.json").read_text(encoding="utf-8"))
            self.assertEqual(reg["current"], target, f"iter {i}: current lost during concurrent sync-cloud")
            ids = {p["id"] for p in reg["projects"]}
            self.assertIn(extra_id, ids, f"iter {i}: sync-cloud update lost during concurrent use")

    def test_held_lock_blocks_and_times_out_with_locked_code(self):
        lock_path = self.home / ".projects.lock"
        short_env = {**self.env, "BLURT_LOCK_TIMEOUT": "0.2"}
        with _common.file_lock(lock_path):
            rc_use, out_use = _run_projects("use", self.p1, env=short_env)
            rc_sync, out_sync = _run_projects(
                "sync-cloud", "--stdin",
                env=short_env,
                stdin_obj={"prune": False, "projects": []},
            )
        self.assertEqual((rc_use, out_use.get("code")), (3, "locked"))
        self.assertEqual((rc_sync, out_sync.get("code")), (3, "locked"))

    def test_file_lock_falls_back_cleanly_when_os_lock_unsupported(self):
        if _common.IS_WIN:
            self.skipTest("POSIX flock fallback test")
        import fcntl

        lock_path = self.home / ".fallback.lock"
        with mock.patch.object(fcntl, "flock", side_effect=OSError(errno.ENOSYS, "not implemented")):
            entered = False
            with _common.file_lock(lock_path, timeout=0.5):
                entered = True
            self.assertTrue(entered)


if __name__ == "__main__":
    unittest.main()
