# /// script
# requires-python = ">=3.10"
# ///
"""Prepare one local recording for the team organizer and wait for its items."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import time

import items
from _common import blurt_home, cut_clip, ffmpeg_bin, file_lock, items_lock, load_json, new_ulid, save_json, uv_bin
from team_client import TeamClient, TeamError, server_url_from_env_or_config, token_from_env


def run_media(argv, env=None):
    proc = subprocess.run(argv, capture_output=True, text=True, encoding="utf-8", errors="replace", env=env)
    if proc.returncode:
        raise TeamError(proc.stderr.strip()[-700:] or proc.stdout.strip()[-700:] or "Media processing failed", "media")
    return proc.stdout


def prepare(client, session, project, language, video_id, model):
    meta = load_json(session / "meta.json", {}) or {}
    video = session / "recording.mp4"
    info = json.loads(run_media([ffmpeg_bin("ffprobe"), "-v", "error", "-show_entries",
                                 "stream=codec_type:format=duration", "-of", "json", str(video)]))
    duration = float(info["format"]["duration"])
    transcript = ""
    if any(s["codec_type"] == "audio" for s in info["streams"]):
        uv = uv_bin()
        if not uv:
            raise TeamError("uv is missing", "media")
        env = dict(os.environ,
                   YAPPER_TEAM_SERVER_URL=client.server_url,
                   YAPPER_TEAM_TOKEN=client.access_token,
                   BLURT_TEAM_SERVER_URL=client.server_url,
                   BLURT_TEAM_TOKEN=client.access_token,
                   DASHSCOPE_ASR_MODEL=model or "qwen3-asr-flash",
                   BLURT_SOURCE_TYPE="recording")
        env.pop("DASHSCOPE_BASE_URL", None)
        run_media([uv, "run", "--quiet", "--script", str(Path(__file__).with_name("transcribe.py")),
                   "run", str(video), "--model-id", "qwen3-asr-flash"], env)
        transcript = (session / "transcript.txt").read_text(encoding="utf-8").strip()

    cards = []
    for number, shot in items.read_shots(session).items():
        if shot.get("deleted"):
            continue
        card = {k: shot[k] for k in ("type", "t", "text", "said", "kind") if shot.get(k) is not None}
        voice = items._shot_voice_path(session, number, shot)
        if voice:
            shot["voice"] = str(voice)
        for field, dest, category in (("marked", "marked_file_id", "screenshot"), ("file", "file_id", "screenshot"),
                                      ("voice", "voice_file_id", "voice_memo")):
            value = shot.get(field)
            if not isinstance(value, str) or not value or (field == "file" and card.get("marked_file_id")):
                continue
            path = (session / value).resolve()
            if not path.is_relative_to(session) or not path.is_file():
                raise TeamError(f"Missing recording attachment: {Path(value).name}", "media")
            card[dest] = client.upload_file_direct(path, category)["file_id"]
        cards.append(card)
    frames = []
    # Sample across the entire recording without decoding a long video into memory.
    with TemporaryDirectory() as temp:
        for t in sorted({round(min(duration * fraction, max(0, duration - .2)), 2) for fraction in (0, .33, .66, .95)}):
            frame = Path(temp) / f"frame-{t:.2f}.jpg"
            run_media([ffmpeg_bin(), "-nostdin", "-v", "error", "-ss", str(t), "-i", str(video),
                       "-frames:v", "1", "-vf", "scale='min(1280,iw)':-2", "-q:v", "3", str(frame)])
            if frame.is_file():
                frames.append({"t": t, "file_id": client.upload_file_direct(frame, "screenshot")["file_id"]})
    if not frames and not cards and not transcript:
        raise TeamError("No frames or speech could be read from this recording", "media")
    payload = {"job_type": "recording", "session_id": session.name, "language": language,
               "split_items": bool((meta.get("organize") or {}).get("split")), "transcript": transcript,
               "cards": cards, "keyframes": frames}
    project = project if project is not None else meta.get("project")
    if project and project != "inbox":
        payload["project_id"] = project
    if video_id:
        payload["video_file_id"] = video_id
    return payload


def attach_clips(client, session, ids, owner, job_id):
    if not ids or os.environ.get("BLURT_SKIP_AUTO_CLIP") == "1":
        return
    video = session / "recording.mp4"
    meta = load_json(session / "meta.json", {}) or {}
    duration = items._probe_duration(video, meta)
    single = len(ids) == 1 and not (meta.get("organize") or {}).get("split")
    for uid in ids:
        attachment = None
        for attempt in range(3):
            item = client.get_item(uid)["item"]
            attachments = item.get("attachments") or []
            source = item.get("source_meta") or {}
            if (source.get("organize_job_id") != job_id or item.get("owner_id") != owner
                    or item.get("state") == "discarded" or any(a.get("kind") == "clip" for a in attachments)):
                break
            if not attachment:
                span = items.clip_span(source.get("time"), duration, single)
                if not span:
                    break
                with TemporaryDirectory() as temp:
                    clip = Path(temp) / "clip.mp4"
                    cut_clip(video, *span, clip)
                    attachment = {"file_id": client.upload_file_direct(clip, "item_media")["file_id"],
                                  "kind": "clip", "filename": "clip.mp4"}
            try:
                client.update_item(uid, {"expected_version": item["version"], "attachments": [*attachments, attachment]})
                break
            except TeamError as err:
                if err.status != 409 or attempt == 2:
                    raise


def organize(client, session, project=None, language="en", video_id=None):
    session = session.resolve(strict=True)
    boot = client.bootstrap()
    owner = boot["user"]["id"]
    state_file = session / "team-organize.json"
    with file_lock(session / ".team-organize.lock"):
        marker = load_json(state_file, {}) or {}
        if marker and (marker.get("owner") != owner or marker.get("server") != client.server_url):
            raise TeamError("This recording belongs to another account", "forbidden")
        job_id = marker.get("job_id")
        if not job_id:
            marker = {"owner": owner, "server": client.server_url, "request_id": marker.get("request_id") or new_ulid()}
            save_json(state_file, marker)
            model = boot.get("models", {}).get("defaults", {}).get("asr")
            payload = prepare(client, session, project, language, video_id, model)
            payload["request_id"] = marker["request_id"]
            job_id = client.submit_organize_job(payload)["job"]["id"]
            marker["job_id"] = job_id
            save_json(state_file, marker)
    deadline = time.monotonic() + 1800
    while time.monotonic() < deadline:
        job = client.get_organize_job(job_id)["job"]
        if job["status"] == "failed":
            with file_lock(session / ".team-organize.lock"):
                if (load_json(state_file) or {}).get("job_id") == job_id:
                    save_json(state_file, {k: v for k, v in marker.items() if k not in ("job_id", "request_id")})
            raise TeamError(job.get("error_message") or "Cloud organize failed", "cloud")
        if job["status"] == "done":
            ids = job["result_item_ids"]
            # Only a local job can associate a remote item with this computer's original video.
            # Multiple pulls/retries keep the user's batch edits.
            key = hashlib.sha256(job_id.encode()).hexdigest()
            save_json(blurt_home() / "run" / "team-recordings" / f"{key}.json",
                      {"session": str(session), "owner": owner, "items": ids})
            with items_lock(session):
                batch = items.load_batch(session) or items.new_batch(session)
                batch["items"] = list(dict.fromkeys([*batch["items"], *ids]))
                batch["source_video"] = "recording.mp4"
                items.save_batch(session, batch)
            # A periodic pull may already have mirrored a result before the job finished.
            # Its cloud version need not change, so relink that local row under the same
            # store lock used by cloud_mirror. Future pulls read the binding under that lock.
            for uid in ids:
                path = items.find_path(uid)
                if not path:
                    continue
                with items.st.store_of_item(path).lock():
                    if path.is_file():
                        item = items.st.read_item(path)
                        if (item.get("cloud_owner_id") == owner and item.get("cloud_permission") == "owner"
                                and item.get("cloud_session_id") == session.name and item.get("uid") == uid):
                            source = item.setdefault("source", {})
                            if source.get("session") != str(session):
                                source["session"] = str(session)
                                items.st.write_item(path, item)
                                items.TOUCHED.append(path)
            items.reindex_touched()
            attach_clips(client, session, ids, owner, job_id)
            return {"ok": True, "job_id": job_id, "item_ids": ids}
        time.sleep(1.5)
    raise TeamError("Cloud organize timed out", "timeout")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("session", type=Path)
    parser.add_argument("--project-id")
    parser.add_argument("--language", default="en")
    parser.add_argument("--video-file-id")
    args = parser.parse_args()
    try:
        result = organize(TeamClient(server_url_from_env_or_config(), token_from_env()),
                          args.session, args.project_id, args.language, args.video_file_id)
        print(json.dumps(result, ensure_ascii=False))
    except (TeamError, OSError, RuntimeError, ValueError, KeyError) as error:
        print(json.dumps({"ok": False, "code": getattr(error, "code", "media"), "error": str(error)}, ensure_ascii=False))
        sys.exit(1)
