import json
from pathlib import Path
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "skills" / "blurt" / "scripts"))
import team_recording as recording


class Team:
    server_url = "https://team.example"
    access_token = "test"

    def __init__(self):
        self.sent = []
        self.uploads = []
        self.attachments = []
        self.owner = "user1"
        self.offline = False

    def bootstrap(self):
        return {"user": {"id": self.owner}}

    def upload_file_direct(self, path, category):
        self.uploads.append((path.name, category))
        return {"file_id": f"F{len(self.uploads)}"}

    def submit_organize_job(self, payload):
        self.sent.append(payload)
        return {"job": {"id": payload["request_id"]}}

    def get_organize_job(self, job_id):
        if self.offline:
            raise recording.TeamError("Connection interrupted", "network")
        return {"job": {"status": "done", "result_item_ids": ["ITEM"]}}

    def get_item(self, uid):
        return {"item": {"id": uid, "owner_id": self.owner, "version": 3, "attachments": self.attachments,
                         "source_meta": {"organize_job_id": self.sent[0]["request_id"], "time": {"start": .2, "end": .4}}}}

    def update_item(self, uid, patch):
        assert patch["expected_version"] == 3
        self.attachments = patch["attachments"]


class RecordingTest(unittest.TestCase):
    @unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires ffmpeg")
    def test_silent_recording_preserves_annotations_resume_and_original_privacy(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"YAPPER_HOME": str(Path(tmp) / "home"),
                                                                   "YAPPER_WORKSPACE": str(Path(tmp) / "ws")}):
            session = Path(tmp) / "take"
            session.mkdir()
            video = session / "recording.mp4"
            subprocess.run(["ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "color=size=64x64",
                            "-t", "1", "-pix_fmt", "yuv420p", str(video)], check=True)
            (session / "meta.json").write_text(json.dumps({"organize": {"split": True}, "project": "PROJECT"}))
            shots = session / "shots"
            shots.mkdir()
            (shots / "001.marked.png").write_bytes(b"frame")
            (shots / "001.wav").write_bytes(b"audio")
            lines = [{"n": 1, "file": "shots/001.png", "marked": "shots/001.marked.png", "t": .3},
                     {"n": 1, "text": "typed", "said": "spoken", "voice": "shots/001.wav"},
                     {"n": 2, "deleted": True, "file": "a-missing-picture.jpg"}]
            (session / "shots.jsonl").write_text("\n".join(map(json.dumps, lines)))
            team = Team()
            team.offline = True
            with self.assertRaisesRegex(recording.TeamError, "interrupted"):
                recording.organize(team, session, language="zh")
            payload, = team.sent
            self.assertEqual(payload["project_id"], "PROJECT")
            self.assertTrue(payload["split_items"])
            self.assertNotIn("video_file_id", payload)
            self.assertEqual(payload["cards"], [{"t": .3, "text": "typed", "said": "spoken",
                                                "marked_file_id": "F1", "voice_file_id": "F2"}])
            self.assertTrue(payload["keyframes"])
            self.assertFalse(payload["transcript"])
            self.assertNotIn(("recording.mp4", "recording"), team.uploads)
            mirror = {"uid": "ITEM", "item_code": "IN-100", "owner_id": team.owner, "permission": "owner",
                      "title": "Item", "version": 1, "source_meta": {"source_type": "recording",
                      "session_id": session.name, "organize_job_id": payload["request_id"]}}
            path = Path(recording.items.cloud_mirror({"items": [mirror]})["paths"]["ITEM"])
            self.assertIsNone(recording.items.st.read_item(path)["source"].get("session"))
            team.offline = False
            self.assertEqual(recording.organize(team, session)["item_ids"], ["ITEM"])
            self.assertEqual(recording.items.st.read_item(path)["source"]["session"], str(session))
            recording.items.cloud_mirror({"items": [mirror]})
            self.assertEqual(recording.items.st.read_item(path)["source"]["session"], str(session))
            self.assertEqual(team.attachments[0]["kind"], "clip")
            prior = list(team.uploads)
            recording.organize(team, session)
            self.assertEqual(prior, team.uploads)
            self.assertEqual(len(team.sent), 1)
            self.assertEqual(json.loads((session / "batch.json").read_text())["items"], ["ITEM"])
            team.owner = "user2"
            with self.assertRaisesRegex(recording.TeamError, "another account"):
                recording.organize(team, session)
            self.assertEqual(prior, team.uploads)

    def test_audio_uses_team_proxy_and_preserves_transcript_times(self):
        with tempfile.TemporaryDirectory() as tmp:
            session = Path(tmp)
            (session / "transcript.txt").write_text("[00:01-00:02] sample")
            info = json.dumps({"format": {"duration": "3"}, "streams": [{"codec_type": "audio"}]})
            with patch.object(recording, "run_media", return_value=info) as run, patch.object(recording, "uv_bin", return_value="uv"), patch.object(recording, "ffmpeg_bin", side_effect=lambda name="ffmpeg": name):
                payload = recording.prepare(Team(), session, "inbox", "en", "ARCHIVED", "team-asr")
            call = run.call_args_list[1]
            self.assertEqual(call.args[0][-2:], ["--model-id", "qwen3-asr-flash"])
            self.assertEqual(call.args[1]["YAPPER_TEAM_SERVER_URL"], Team.server_url)
            self.assertEqual(call.args[1]["YAPPER_TEAM_TOKEN"], Team.access_token)
            self.assertEqual(call.args[1]["BLURT_TEAM_SERVER_URL"], Team.server_url)
            self.assertEqual(call.args[1]["BLURT_TEAM_TOKEN"], Team.access_token)
            self.assertEqual(call.args[1]["DASHSCOPE_ASR_MODEL"], "team-asr")
            self.assertEqual(call.args[1]["BLURT_SOURCE_TYPE"], "recording")
            self.assertNotIn("DASHSCOPE_BASE_URL", call.args[1])
            self.assertEqual(payload["transcript"], "[00:01-00:02] sample")
            self.assertEqual(payload["video_file_id"], "ARCHIVED")
            self.assertNotIn("project_id", payload)
