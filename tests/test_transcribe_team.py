"""Tests for transcribe.py DashScope unified Team Server ASR (/api/v1/asr/transcribe):
- multipart/form-data raw binary WAV upload + raw UTF-8 fields
- stage=chunk vs stage=final and chunked flag propagation
- >50s multi-chunk splitting: stage=chunk forced, context_before only on chunk 0, concurrent execution
- concurrent cmd_serve note requests in team_mode with per-request isolation
- Team Server HTTP error code mapping (401/402/403/429/408/504/502/503)
"""
from __future__ import annotations

import email
import email.policy
import http.server
import json
import os
import sys
import tempfile
import threading
import time
import unittest
import wave
from pathlib import Path
from unittest import mock

import numpy as np

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "skills" / "blurt" / "scripts"))
import transcribe as T  # noqa: E402


def _parse_multipart(content_type: str, body: bytes) -> tuple[dict[str, str], dict[str, dict]]:
    raw = f"Content-Type: {content_type}\r\nMIME-Version: 1.0\r\n\r\n".encode("utf-8") + body
    msg = email.message_from_bytes(raw, policy=email.policy.default)
    fields: dict[str, str] = {}
    files: dict[str, dict] = {}
    for part in msg.iter_parts():
        name = part.get_param("name", header="content-disposition")
        filename = part.get_filename()
        payload = part.get_payload(decode=True) or b""
        if filename is not None:
            files[name] = {
                "filename": filename,
                "content_type": part.get_content_type(),
                "bytes": payload,
            }
        else:
            fields[name] = payload.decode("utf-8")
    return fields, files


def _write_wav(path: Path, seconds: float = 0.5) -> Path:
    n = int(seconds * T.SR)
    pcm = (np.sin(np.linspace(0, 20 * np.pi, n)) * 8000).astype("<i2").tobytes()
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(T.SR)
        w.writeframes(pcm)
    return path


class _MockTeamASRServer:
    def __init__(self):
        self.requests: list[dict] = []
        self.lock = threading.Lock()
        self.barrier: threading.Barrier | None = None
        self.status_queue: list[tuple[int, dict]] = []
        self.response_fn = None
        parent = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(length)
                ctype = self.headers.get("Content-Type", "")
                fields, files = _parse_multipart(ctype, body) if ctype.startswith("multipart/") else ({}, {})
                rec = {
                    "path": self.path,
                    "auth": self.headers.get("Authorization"),
                    "content_type": ctype,
                    "fields": fields,
                    "files": files,
                }
                with parent.lock:
                    parent.requests.append(rec)
                    queued = parent.status_queue.pop(0) if parent.status_queue else None
                    barrier = parent.barrier
                    fn = parent.response_fn
                if barrier is not None:
                    barrier.wait(timeout=5)
                if queued is not None:
                    status, payload = queued
                elif fn is not None:
                    status, payload = fn(rec)
                else:
                    status, payload = 200, {
                        "ok": True,
                        "text": f"heard:{fields.get('stage')}:{fields.get('take_id', '')}",
                        "model": fields.get("model", "qwen3-asr-flash"),
                        "duration_ms": 120,
                        "asr_seconds": 1,
                        "retried": False,
                        "echo": False,
                        "context_dump": False,
                    }
                data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self._srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self._srv.server_address[1]}"
        self._thread = threading.Thread(target=self._srv.serve_forever, daemon=True)
        self._thread.start()

    def close(self):
        self._srv.shutdown()
        self._srv.server_close()


class TeamUnifiedASRTests(unittest.TestCase):
    def setUp(self):
        self.srv = _MockTeamASRServer()
        self.addCleanup(self.srv.close)
        self.env = mock.patch.dict(os.environ, {
            "YAPPER_TEAM_SERVER_URL": self.srv.url,
            "YAPPER_TEAM_TOKEN": "tok-team-123",
            "DASHSCOPE_ASR_MODEL": "qwen-audio-3.1-asr-flash",
            "DASHSCOPE_BASE_URL": "https://stale.invalid/api/v1/proxy/asr",
            "BLURT_ASR_SPEED": "1",
        })
        self.env.start()
        self.addCleanup(self.env.stop)

    def test_multipart_wav_and_structured_utf8_fields(self):
        args = type("A", (), {"model": None, "language": "auto", "prompt": None})()
        ds = T.DashScope(args)
        self.assertTrue(ds.team_mode)
        self.assertEqual(ds.team_url, self.srv.url)
        self.assertEqual(ds.base, f"{self.srv.url}/api/v1/asr/transcribe")

        self.srv.response_fn = lambda rec: (200, {
            "ok": True,
            "text": "你好世界",
            "model": "qwen-audio-3.1-asr-flash",
            "duration_ms": 230,
            "asr_seconds": 1,
            "retried": True,
            "echo": True,
            "context_dump": False,
        })

        x = np.zeros(int(0.5 * T.SR), dtype=np.float32)
        text, tag = ds.transcribe_team_chunk(
            x,
            stage="final",
            take_id="d-20261206-120000-abcd",
            source_type="dictation",
            app_name="飞书",
            app_bundle="com.electron.lark",
            project_id="proj-42",
            context_before="前面输入的内容",
            context_prior="上一句的结尾",
            context_hint="窗口标题",
            language="auto",
            prompt=None,
        )
        self.assertEqual(text, "你好世界")
        self.assertEqual(tag, {"echo": True, "retried": True})
        self.assertEqual(len(self.srv.requests), 1)
        req = self.srv.requests[0]
        # Never calls /api/v1/proxy/asr or dashscope native URL even for qwen-audio-3.1-asr-flash.
        self.assertEqual(req["path"], "/api/v1/asr/transcribe")
        self.assertEqual(req["auth"], "Bearer tok-team-123")
        self.assertTrue(req["content_type"].startswith("multipart/form-data; boundary="))

        f = req["fields"]
        self.assertNotIn("model", f)  # Team Server owns ASR model selection
        self.assertEqual(ds.model, "qwen-audio-3.1-asr-flash")  # updated from server response
        self.assertNotIn("language", f)  # omitted when "auto"
        self.assertEqual(f["stage"], "final")
        self.assertEqual(f["take_id"], "d-20261206-120000-abcd")
        self.assertEqual(f["source_type"], "dictation")
        self.assertEqual(f["app_name"], "飞书")
        self.assertEqual(f["app_bundle"], "com.electron.lark")
        self.assertEqual(f["project_id"], "proj-42")
        self.assertEqual(f["context_before"], "前面输入的内容")
        self.assertEqual(f["context_prior"], "上一句的结尾")
        self.assertEqual(f["context_hint"], "窗口标题")
        self.assertEqual(f["use_cloud_vocab"], "true")

        audio = req["files"]["audio"]
        self.assertEqual(audio["filename"], "audio.wav")
        self.assertEqual(audio["content_type"], "audio/wav")
        self.assertEqual(audio["bytes"][:4], b"RIFF")
        self.assertEqual(audio["bytes"][8:12], b"WAVE")

        # With explicit prompt + language -> use_cloud_vocab="false" and language included.
        ds.transcribe_team_chunk(x, stage="chunk", language="zh", prompt="custom glossary")
        f2 = self.srv.requests[1]["fields"]
        self.assertEqual(f2["language"], "zh")
        self.assertEqual(f2["prompt"], "custom glossary")
        self.assertEqual(f2["use_cloud_vocab"], "false")
        self.assertEqual(f2["stage"], "chunk")

    def test_over_50s_multi_chunk_forces_chunk_stage_chunk0_before_and_concurrency(self):
        args = type("A", (), {"model": None, "language": None, "prompt": None})()
        ds = T.DashScope(args)
        # 2 chunks of 30s each (total 60s > max_chunk 50s); barrier proves parallel execution!
        self.srv.barrier = threading.Barrier(2)

        def resp(rec):
            has_before = "context_before" in rec["fields"]
            return 200, {
                "ok": True,
                "text": "part0" if has_before else "part1",
                "model": "qwen-audio-3.1-asr-flash",
                "duration_ms": 100,
                "asr_seconds": 30,
                "retried": False,
                "echo": False,
                "context_dump": False,
            }

        self.srv.response_fn = resp
        samples = np.ones(60 * T.SR, dtype=np.float32) * 0.1
        team_meta = {
            "stage": "final",
            "take_id": "d-long-take",
            "source_type": "dictation",
            "context_before": "pre-cursor-context",
            "context_prior": "",
            "context_hint": "",
            "language": None,
            "prompt": None,
        }
        with mock.patch.object(T, "vad_segments", return_value=[(0.0, 28.0), (30.0, 58.0)]):
            results, sp, blank = T.transcribe_track(samples, ds, "dashscope", T.CLOUD_WORKERS, quiet=True, team_meta=team_meta)

        self.assertTrue(team_meta.get("chunked"))
        self.assertEqual([r[2] for r in results], ["part0", "part1"])
        self.assertEqual(len(self.srv.requests), 2)
        # Every chunk has stage="chunk", take_id without -p0/-p1, and ONLY chunk 0 has context_before.
        for req in self.srv.requests:
            self.assertEqual(req["fields"]["stage"], "chunk")
            self.assertEqual(req["fields"]["take_id"], "d-long-take")
        with_before = [r for r in self.srv.requests if r["fields"].get("context_before") == "pre-cursor-context"]
        without_before = [r for r in self.srv.requests if "context_before" not in r["fields"]]
        self.assertEqual(len(with_before), 1)
        self.assertEqual(len(without_before), 1)

    def test_note_engine_returns_chunked_flag_correctly(self):
        with tempfile.TemporaryDirectory() as tmp:
            wav = _write_wav(Path(tmp) / "take.wav", 0.5)
            eng = T.NoteEngine()
            r_final = eng.note(wav, model_id="qwen3-asr-flash", purpose="dictation",
                               before="cursor text", take_id="d-short", source_type="dictation", stage="final")
            self.assertTrue(r_final["ok"])
            self.assertNotIn("chunked", r_final)
            self.assertEqual(self.srv.requests[-1]["fields"]["stage"], "final")
            self.assertEqual(self.srv.requests[-1]["fields"]["context_before"], "cursor text")

            r_chunk = eng.note(wav, model_id="qwen3-asr-flash", purpose="dictation",
                               before="", take_id="d-chunked", source_type="dictation", stage="chunk")
            self.assertTrue(r_chunk["ok"])
            self.assertTrue(r_chunk.get("chunked"))
            self.assertEqual(self.srv.requests[-1]["fields"]["stage"], "chunk")
            self.assertNotIn("context_before", self.srv.requests[-1]["fields"])

    def test_cmd_serve_handles_concurrent_team_note_requests_in_parallel(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            wav0 = _write_wav(tmp_path / "c0.wav", 0.4)
            wav1 = _write_wav(tmp_path / "c1.wav", 0.4)
            serve_file = tmp_path / "asr-serve.json"

            # Barrier of 2 proves BOTH cmd_serve note requests hit the Team Server simultaneously!
            self.srv.barrier = threading.Barrier(2)

            def resp(rec):
                f = rec["fields"]
                return 200, {
                    "ok": True,
                    "text": f"{f.get('take_id')}|{f.get('context_before', '')}",
                    "model": "qwen-audio-3.1-asr-flash",
                    "duration_ms": 50,
                    "asr_seconds": 1,
                    "retried": False,
                    "echo": False,
                    "context_dump": False,
                }

            self.srv.response_fn = resp

            def run_server():
                a = type("A", (), {
                    "preload": False, "model_id": None, "purpose": "dictation",
                    "no_download": True, "idle": 30, "exit_after": 30, "parent": None,
                })()
                T.cmd_serve(a)

            with mock.patch.object(T, "SERVE_FILE", serve_file), \
                 mock.patch.object(T, "RUN_DIR", tmp_path), \
                 mock.patch.object(T, "serve_packages", return_value=[]), \
                 mock.patch.object(T, "emit", lambda _obj: None), \
                 mock.patch.object(T, "voiceprint_settings", return_value=(False, 0.5)):
                th = threading.Thread(target=run_server, daemon=True)
                th.start()
                deadline = time.time() + 5
                while not serve_file.exists() and time.time() < deadline:
                    time.sleep(0.02)
                self.assertTrue(serve_file.exists())

                out: list[dict | None] = [None, None]

                def call_note(idx: int, wav: Path, before: str):
                    out[idx] = T._server_call({
                        "cmd": "note",
                        "wav": str(wav),
                        "language": "auto",
                        "model_id": "qwen3-asr-flash",
                        "purpose": "dictation",
                        "before": before,
                        "take_id": f"d-take-{idx}",
                        "source_type": "dictation",
                        "stage": "chunk",
                    }, timeout=10)

                t0 = threading.Thread(target=call_note, args=(0, wav0, "chunk0-before"))
                t1 = threading.Thread(target=call_note, args=(1, wav1, ""))
                t0.start()
                t1.start()
                t0.join(timeout=10)
                t1.join(timeout=10)

                T._server_call({"cmd": "exit"}, timeout=5)
                th.join(timeout=5)

            self.assertIsNotNone(out[0])
            self.assertIsNotNone(out[1])
            self.assertTrue(out[0]["ok"], out[0])
            self.assertTrue(out[1]["ok"], out[1])
            self.assertTrue(out[0].get("chunked"))
            self.assertTrue(out[1].get("chunked"))
            self.assertEqual(out[0]["text"], "d-take-0|chunk0-before")
            self.assertEqual(out[1]["text"], "d-take-1|")

    def test_error_code_mapping_and_retries(self):
        args = type("A", (), {"model": None, "language": None, "prompt": None})()
        ds = T.DashScope(args)
        x = np.zeros(int(0.2 * T.SR), dtype=np.float32)

        # Single-attempt errors (no retry for 401/402/403/408/504)
        ds.retries = 2
        for status, body, expected_code in [
            (401, {"ok": False, "code": "unauthorized", "message": "expired"}, "auth"),
            (402, {"ok": False, "code": "quota_exceeded", "message": "limit"}, "quota"),
            (403, {"ok": False, "code": "forbidden", "message": "blocked"}, "bad_response"),
            (408, {"ok": False, "code": "timeout", "message": "request timeout"}, "timeout"),
            (504, {"ok": False, "code": "timeout", "message": "gateway timeout"}, "timeout"),
        ]:
            self.srv.requests.clear()
            self.srv.status_queue = [(status, body)]
            with self.subTest(status=status):
                with self.assertRaises(T.Fail) as ctx:
                    ds.transcribe_team_chunk(x, stage="final")
                self.assertEqual(ctx.exception.code, expected_code)
                self.assertEqual(len(self.srv.requests), 1)

        # 502 / 503 retry then network; 429 retries then rate_limited / quota
        with mock.patch.object(T.time, "sleep", lambda _s: None):
            for status, body, expected_code in [
                (502, {"ok": False, "code": "bad_gateway", "message": "upstream"}, "network"),
                (503, {"ok": False, "code": "unavailable", "message": "down"}, "network"),
                (429, {"ok": False, "code": "rate_limited", "message": "too fast"}, "rate_limited"),
                (429, {"ok": False, "code": "quota", "message": "quota"}, "quota"),
            ]:
                self.srv.requests.clear()
                self.srv.status_queue = [(status, body), (status, body)]
                with self.subTest(retry_status=status, body=body):
                    with self.assertRaises(T.Fail) as ctx:
                        ds.transcribe_team_chunk(x, stage="final")
                    self.assertEqual(ctx.exception.code, expected_code)
                    self.assertEqual(len(self.srv.requests), 2)

    def test_preview_stage_tracks_chunks_and_skips_multichunk_archive(self):
        args = type("A", (), {"model": None, "language": None, "prompt": None})()
        ds = T.DashScope(args)

        # Single-chunk preview (<= 50s): chunks == 1, stage == "preview", not chunked.
        short_samples = np.ones(10 * T.SR, dtype=np.float32) * 0.1
        meta_single = {
            "stage": "preview",
            "take_id": "d-preview-short",
            "source_type": "dictation",
            "context_before": "",
            "context_prior": "",
            "context_hint": "",
            "language": None,
            "prompt": None,
        }
        T.transcribe_track(short_samples, ds, "dashscope", T.CLOUD_WORKERS, quiet=True, team_meta=meta_single)
        self.assertEqual(meta_single.get("chunks"), 1)
        self.assertFalse(meta_single.get("chunked", False))
        self.assertEqual(self.srv.requests[-1]["fields"]["stage"], "preview")

        # Multi-chunk preview (> 50s): chunks == 2, chunked == True, stage == "preview",
        # and archive_team_multichunk is NOT called.
        self.srv.requests.clear()
        long_samples = np.ones(60 * T.SR, dtype=np.float32) * 0.1
        meta_multi = {
            "stage": "preview",
            "take_id": "d-preview-long",
            "source_type": "dictation",
            "context_before": "ctx",
            "context_prior": "",
            "context_hint": "",
            "language": None,
            "prompt": None,
        }
        with mock.patch.object(T, "vad_segments", return_value=[(0.0, 28.0), (30.0, 58.0)]), \
             mock.patch.object(ds, "archive_team_multichunk") as arch:
            T.transcribe_track(long_samples, ds, "dashscope", T.CLOUD_WORKERS, quiet=True, team_meta=meta_multi)
        self.assertEqual(meta_multi.get("chunks"), 2)
        self.assertTrue(meta_multi.get("chunked"))
        arch.assert_not_called()
        self.assertEqual(len(self.srv.requests), 2)
        for req in self.srv.requests:
            self.assertEqual(req["fields"]["stage"], "preview")


if __name__ == "__main__":
    unittest.main()
