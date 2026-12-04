#!/usr/bin/env python3
"""Unit and local git integration tests for tests/e2e/publish_snapshots.py."""

from __future__ import annotations

import json
import struct
import subprocess
import tempfile
import unittest
import zlib
from pathlib import Path

import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import publish_snapshots as ps


def make_png_bytes(width: int, height: int, rgb: tuple[int, int, int] = (40, 120, 220)) -> bytes:
    """Generate a valid minimal PNG image with the requested dimensions."""
    raw = b"".join(b"\x00" + bytes(rgb) * width for _ in range(height))

    def chunk(chunk_type: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(chunk_type + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + chunk_type + data + struct.pack(">I", crc)

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(raw))
        + chunk(b"IEND", b"")
    )


def git(cwd: Path, *args: str) -> str:
    res = subprocess.run(["git", *args], cwd=str(cwd), text=True, capture_output=True, check=True)
    return res.stdout.strip()


def init_bare_and_clone(root: Path) -> tuple[Path, Path]:
    bare = root / "remote.git"
    bare.mkdir()
    git(bare, "init", "--bare", "-b", "main")

    seed = root / "seed"
    git(root, "clone", str(bare), str(seed))
    git(seed, "config", "user.name", "Seed Bot")
    git(seed, "config", "user.email", "seed@example.com")
    (seed / "README.md").write_text("# Initial\n", encoding="utf-8")
    (seed / "admin").mkdir()
    (seed / "admin" / "stale-old-shot.png").write_bytes(make_png_bytes(10, 10))
    git(seed, "add", "-A")
    git(seed, "commit", "-m", "initial seed")
    git(seed, "push", "origin", "HEAD:main")

    checkout = root / "checkout"
    git(root, "clone", "--depth=1", str(bare), str(checkout))
    return bare, checkout


class PublishSnapshotsTests(unittest.TestCase):
    def test_heading_anchors_match_github_slug_rules(self) -> None:
        self.assertEqual(ps.github_heading_anchor("Admin & Cloud API (Ubuntu)"), "admin--cloud-api-ubuntu")
        self.assertEqual(ps.github_heading_anchor("Desktop (Windows)"), "desktop-windows")
        self.assertEqual(ps.github_heading_anchor("Desktop (macOS)"), "desktop-macos")

    def test_nested_artifacts_and_partial_capture_without_manifest(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            artifacts = Path(tmp) / "artifacts"

            # Admin: nested path like GitHub upload-artifact@v4, missing manifest.json (mid-run failure)
            admin_dir = artifacts / "e2e-admin-screenshots" / "yapper" / "yapper" / "e2e-admin-screenshots"
            admin_dir.mkdir(parents=True)
            (admin_dir / "01-admin-login.png").write_bytes(make_png_bytes(1280, 720))
            (admin_dir / "02-admin-overview.png").write_bytes(make_png_bytes(1280, 800))

            # macOS: nested path with manifest.json + an extra unlisted failure screenshot
            mac_dir = artifacts / "e2e-macos-screenshots" / "yapper" / "yapper" / "e2e-macos-screenshots"
            mac_dir.mkdir(parents=True)
            (mac_dir / "01-macos-login-gate.png").write_bytes(make_png_bytes(800, 600))
            (mac_dir / "99-failure-state.png").write_bytes(make_png_bytes(800, 600))
            (mac_dir / "manifest.json").write_text(
                json.dumps(
                    {
                        "ok": True,
                        "platform": "macos",
                        "screenshots": [
                            {"file": "01-macos-login-gate.png", "description": "macOS Login Gate"},
                        ],
                    }
                ),
                encoding="utf-8",
            )

            # Windows: artifact dir exists with logs only (no images, no manifest)
            win_logs = artifacts / "e2e-windows-screenshots" / "_temp"
            win_logs.mkdir(parents=True)
            (win_logs / "blurt-server.log").write_text("server log\n", encoding="utf-8")

            admin_rep = ps.collect_platform_report(artifacts, ps.PLATFORMS[0], "failure")
            win_rep = ps.collect_platform_report(artifacts, ps.PLATFORMS[1], "failure")
            mac_rep = ps.collect_platform_report(artifacts, ps.PLATFORMS[2], "success")

            self.assertFalse(admin_rep.manifest_found)
            self.assertEqual([s.file for s in admin_rep.screenshots], ["01-admin-login.png", "02-admin-overview.png"])
            self.assertEqual((admin_rep.screenshots[0].width, admin_rep.screenshots[0].height), (1280, 720))
            self.assertFalse(admin_rep.screenshots[0].from_manifest)

            self.assertEqual(len(win_rep.screenshots), 0)

            self.assertTrue(mac_rep.manifest_found)
            self.assertEqual([s.file for s in mac_rep.screenshots], ["01-macos-login-gate.png", "99-failure-state.png"])
            self.assertEqual(mac_rep.screenshots[0].description, "macOS Login Gate")
            self.assertTrue(mac_rep.screenshots[0].from_manifest)
            self.assertFalse(mac_rep.screenshots[1].from_manifest)

    def test_end_to_end_push_stale_cleanup_and_concurrent_retry(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            bare, checkout = init_bare_and_clone(root)

            artifacts = root / "artifacts"
            admin_dir = artifacts / "e2e-admin-screenshots" / "nested"
            admin_dir.mkdir(parents=True)
            (admin_dir / "01-admin-login.png").write_bytes(make_png_bytes(640, 480, (10, 20, 30)))
            (admin_dir / "manifest.json").write_text(
                json.dumps(
                    {
                        "ok": True,
                        "screenshots": [{"file": "01-admin-login.png", "description": "Admin Login"}],
                    }
                ),
                encoding="utf-8",
            )

            # Simulate another concurrent CI run pushing to remote before our checkout pushes
            rival = root / "rival"
            git(root, "clone", str(bare), str(rival))
            git(rival, "config", "user.name", "Rival CI")
            git(rival, "config", "user.email", "rival@example.com")
            (rival / "README.md").write_text("# Concurrent rival update\n", encoding="utf-8")
            (rival / "admin").mkdir(exist_ok=True)
            (rival / "admin" / "01-admin-login.png").write_bytes(make_png_bytes(640, 480, (250, 10, 10)))
            git(rival, "add", "-A")
            git(rival, "commit", "-m", "concurrent rival push")
            git(rival, "push", "origin", "HEAD:main")

            summary_path = root / "summary.md"
            rc = ps.main(
                [
                    "--artifacts-dir",
                    str(artifacts),
                    "--target-repo-dir",
                    str(checkout),
                    "--summary-file",
                    str(summary_path),
                    "--push",
                    "--source-repo",
                    "othorizon/yapper",
                    "--snapshot-repo",
                    "othorizon/yapper-e2e-snapshots",
                    "--run-id",
                    "999001",
                    "--run-number",
                    "42",
                    "--run-attempt",
                    "1",
                    "--sha",
                    "ecd4d4543d0880b6facee6c5ea38bcccb9f2e326",
                    "--ref-name",
                    "feat/test-branch",
                    "--event-name",
                    "pull_request",
                    "--pr-number",
                    "17",
                    "--actor",
                    "othorizon",
                    "--admin-result",
                    "success",
                    "--windows-result",
                    "failure",
                    "--macos-result",
                    "success",
                    "--generated-at",
                    "2026-12-04 05:00:00 UTC",
                ]
            )
            self.assertEqual(rc, 0)

            pushed_sha = git(bare, "rev-parse", "refs/heads/main")
            local_sha = git(checkout, "rev-parse", "HEAD")
            self.assertEqual(pushed_sha, local_sha)

            # Stale screenshot from seed must be removed
            self.assertFalse((checkout / "admin" / "stale-old-shot.png").exists())
            self.assertTrue((checkout / "admin" / "01-admin-login.png").is_file())
            self.assertTrue((checkout / "admin" / "manifest.json").is_file())
            self.assertTrue((checkout / "metadata.json").is_file())

            readme = (checkout / "README.md").read_text(encoding="utf-8")
            self.assertIn("PR #17", readme)
            self.assertIn("./admin/01-admin-login.png", readme)
            self.assertIn("640×480", readme)
            self.assertIn("#admin--cloud-api-ubuntu", readme)

            summary = summary_path.read_text(encoding="utf-8")
            self.assertIn(f"https://github.com/othorizon/yapper-e2e-snapshots/tree/{pushed_sha}", summary)
            self.assertIn(f"https://github.com/othorizon/yapper-e2e-snapshots/commit/{pushed_sha}", summary)
            self.assertIn(
                f"https://raw.githubusercontent.com/othorizon/yapper-e2e-snapshots/{pushed_sha}/admin/01-admin-login.png",
                summary,
            )

            log_subject = git(bare, "log", "-1", "--pretty=%s", "refs/heads/main")
            self.assertIn("e2e: run #42 (PR #17 @ ecd4d45)", log_subject)
            self.assertIn("[admin:ok win:fail mac:ok]", log_subject)

    def test_skip_mode_writes_fallback_summary(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            artifacts = root / "artifacts"
            mac_dir = artifacts / "e2e-macos-screenshots"
            mac_dir.mkdir(parents=True)
            (mac_dir / "01-mac.png").write_bytes(make_png_bytes(320, 200))

            summary_path = root / "summary.md"
            rc = ps.main(
                [
                    "--artifacts-dir",
                    str(artifacts),
                    "--summary-file",
                    str(summary_path),
                    "--skip-reason",
                    "Deploy key missing on fork PR.",
                    "--admin-result",
                    "skipped",
                    "--windows-result",
                    "skipped",
                    "--macos-result",
                    "success",
                ]
            )
            self.assertEqual(rc, 0)
            summary = summary_path.read_text(encoding="utf-8")
            self.assertIn("Deploy key missing on fork PR.", summary)
            self.assertIn("`01-mac.png` (320×200)", summary)


if __name__ == "__main__":
    unittest.main()
