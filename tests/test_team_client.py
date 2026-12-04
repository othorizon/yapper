from __future__ import annotations

import http.server
import json
import sys
import threading
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).resolve().parents[1] / "skills" / "blurt" / "scripts"
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))

import polish_cloud  # noqa: E402
import team_client  # noqa: E402


class _MockServer:
    def __init__(self):
        self.received: list[dict] = []
        self.puts: list[tuple[str, bytes]] = []
        self.status_override: dict[str, int] = {}
        parent = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, format, *args):  # noqa: A002
                pass

            def do_GET(self):  # noqa: N802
                parent.received.append({"method": "GET", "path": self.path, "headers": dict(self.headers)})
                if self.path.startswith("/api/v1/bootstrap"):
                    self._json(200, {"ok": True, "models": {"defaults": {"asr": "qwen3-asr-flash", "polish": "deepseek-v4.1-flash"}}})
                    return
                if self.path.startswith("/api/v1/storage/presign-download"):
                    self._json(200, {"ok": True, "download_url": f"http://127.0.0.1:{parent.port}/oss-get/file1", "expires_in_seconds": 600})
                    return
                self._json(404, {"ok": False, "code": "not_found", "error": "nope"})

            def do_POST(self):  # noqa: N802
                length = int(self.headers.get("Content-Length") or "0")
                raw = self.rfile.read(length) if length else b"{}"
                body = json.loads(raw.decode("utf-8"))
                parent.received.append({"method": "POST", "path": self.path, "headers": dict(self.headers), "body": body})

                if self.path in parent.status_override:
                    code = parent.status_override[self.path]
                    self._json(code, {"ok": False, "code": "quota_exceeded", "error": "limit reached"})
                    return

                if self.path == "/api/v1/proxy/chat/completions":
                    self._json(200, {
                        "choices": [{"message": {"content": "整理后的文本。"}}],
                        "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
                    })
                    return
                if self.path == "/api/v1/storage/presign-upload":
                    size = int(body.get("size_bytes") or 0)
                    if size > 16:
                        self._json(200, {
                            "ok": True,
                            "file_id": "F_MP_1",
                            "object_key": "users/u1/recording/2026/12/F_MP_1.mp4",
                            "mode": "multipart",
                            "upload_id": "up1",
                            "parts": [
                                {"part_number": 1, "upload_url": f"http://127.0.0.1:{parent.port}/oss-put/part1", "offset": 0, "size": 10},
                                {"part_number": 2, "upload_url": f"http://127.0.0.1:{parent.port}/oss-put/part2", "offset": 10, "size": size - 10},
                            ],
                        })
                    else:
                        self._json(200, {
                            "ok": True,
                            "file_id": "F_SINGLE_1",
                            "object_key": "users/u1/screenshot/2026/12/F_SINGLE_1.png",
                            "mode": "single",
                            "upload_url": f"http://127.0.0.1:{parent.port}/oss-put/single",
                            "headers": {"Content-Type": "image/png"},
                        })
                    return
                if self.path == "/api/v1/storage/commit":
                    self._json(200, {"ok": True, "file": {"id": body["file_id"], "etag": "committed-etag", "status": "committed"}})
                    return
                self._json(404, {"ok": False})

            def do_PUT(self):  # noqa: N802
                length = int(self.headers.get("Content-Length") or "0")
                raw = self.rfile.read(length) if length else b""
                signed_type = "image/png" if self.path == "/oss-put/single" else None
                if self.headers.get("Content-Type") != signed_type:
                    self._json(403, {"code": "SignatureDoesNotMatch"})
                    return
                parent.puts.append((self.path, raw))
                self.send_response(200)
                self.send_header("ETag", f'"etag-{len(parent.puts)}"')
                self.end_headers()

            def _json(self, status: int, obj: dict):
                data = json.dumps(obj).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self._srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self._srv.server_address[1]
        self.base_url = f"http://127.0.0.1:{self.port}"
        self._thread = threading.Thread(target=self._srv.serve_forever, daemon=True)
        self._thread.start()

    def close(self):
        self._srv.shutdown()
        self._srv.server_close()


def test_polish_cloud_team_headers_and_quota_error():
    srv = _MockServer()
    try:
        cfg = polish_cloud.settings({
            "provider": "team",
            "base_url": srv.base_url + "/api/v1/proxy",
            "model": "deepseek-v4.1-flash",
            "key": "jwt-token-xyz",
            "take_id": "d-20261202-120000-aa11",
            "source_type": "dictation",
            "stage": "final",
        })
        res = polish_cloud.complete(cfg, [{"role": "user", "content": "测试"}], timeout=5, max_tokens=64)
        assert res["text"] == "整理后的文本。"
        last = srv.received[-1]
        assert last["headers"].get("X-Blurt-Take-Id") == "d-20261202-120000-aa11"
        assert last["headers"].get("X-Blurt-Stage") == "final"
        assert last["headers"].get("Authorization") == "Bearer jwt-token-xyz"

        srv.status_override["/api/v1/proxy/chat/completions"] = 402
        with pytest.raises(polish_cloud.CloudError) as exc:
            polish_cloud.complete(cfg, [{"role": "user", "content": "测试"}], timeout=5, max_tokens=64)
        assert exc.value.code == "quota_exceeded"
    finally:
        srv.close()


def test_team_client_direct_single_and_multipart_upload(tmp_path: Path):
    srv = _MockServer()
    try:
        client = team_client.TeamClient(srv.base_url, "jwt-token-xyz")
        small = tmp_path / "shot.png"
        small.write_bytes(b"12345678")
        r1 = client.upload_file_direct(small, category="screenshot")
        assert r1["file_id"] == "F_SINGLE_1"
        assert r1["etag"] == "committed-etag"
        assert srv.puts[-1] == ("/oss-put/single", b"12345678")

        big = tmp_path / "rec.mp4"
        big.write_bytes(b"0123456789abcdefgh")
        r2 = client.upload_file_direct(big, category="recording")
        assert r2["file_id"] == "F_MP_1"
        assert srv.puts[-2] == ("/oss-put/part1", b"0123456789")
        assert srv.puts[-1] == ("/oss-put/part2", b"abcdefgh")
    finally:
        srv.close()
