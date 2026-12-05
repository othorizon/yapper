# /// script
# requires-python = ">=3.10"
# ///
"""Blurt Cloud Team Server client (zero external dependencies, stdlib only).

Used by both desktop clients (macOS Swift and Windows/Linux Tauri) and shared scripts
(transcribe.py, polish_cloud.py, oss_sync.py, dictation.py) to communicate with the
Go Blurt Team Server without ever storing upstream API keys or OSS AK/SK locally.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import mimetypes
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
from _common import global_config, read_stdin_utf8, use_system_certs  # noqa: E402

use_system_certs()

_MIME_BY_EXT = {
    ".png": "image/png",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".webp": "image/webp",
    ".gif": "image/gif",
    ".mp4": "video/mp4",
    ".mov": "video/quicktime",
    ".webm": "video/webm",
    ".wav": "audio/wav",
    ".mp3": "audio/mpeg",
    ".m4a": "audio/mp4",
    ".ogg": "audio/ogg",
    ".json": "application/json",
    ".jsonl": "application/json",
    ".md": "text/markdown",
    ".txt": "text/plain",
    ".pdf": "application/pdf",
}


class TeamError(Exception):
    def __init__(self, message: str, code: str = "server_error", status: int = 0):
        super().__init__(message)
        self.code = code
        self.status = status


def proxy_refusal(status: int, body: bytes) -> str | None:
    """The team proxy forwards provider errors. Only its own codes identify a session or team quota failure."""
    if status == 429:
        return "busy"
    if status == 403:
        return "service"
    if status not in (401, 402):
        return None
    try:
        response = json.loads(body)
    except ValueError:
        response = {}
    if not isinstance(response, dict) or response.get("ok") is not False:
        return "service"
    code = response.get("code")
    if status == 401 and code in ("unauthorized", "auth_expired"):
        return "auth"
    if status == 402 and code == "quota_exceeded":
        return "quota_exceeded"
    return "service"


def server_url_from_env_or_config(override: str | None = None) -> str:
    raw = (
        override
        or os.environ.get("YAPPER_TEAM_SERVER_URL")
        or os.environ.get("BLURT_TEAM_SERVER_URL")
        or ((global_config().get("team") or {}).get("server_url") if isinstance(global_config().get("team"), dict) else "")
        or ""
    )
    return str(raw).strip().rstrip("/")


def token_from_env(override: str | None = None) -> str:
    return str(override or os.environ.get("YAPPER_TEAM_TOKEN") or os.environ.get("BLURT_TEAM_TOKEN") or "").strip()


class TeamClient:
    """Typed stdlib HTTP client for Blurt Cloud Team Server."""

    def __init__(self, server_url: str, access_token: str, timeout: float = 60.0):
        self.server_url = server_url.strip().rstrip("/")
        self.access_token = access_token.strip()
        self.timeout = timeout
        if not self.server_url:
            raise TeamError("team server_url is not configured", "config")
        if not self.access_token:
            raise TeamError("team access_token is missing", "unauthorized")

    def request_json(
        self,
        method: str,
        path: str,
        body: dict | None = None,
        headers: dict[str, str] | None = None,
        timeout: float | None = None,
    ) -> dict:
        url = self.server_url + path
        data = json.dumps(body, ensure_ascii=False).encode("utf-8") if body is not None else None
        req_headers = {
            "Authorization": f"Bearer {self.access_token}",
            "Accept": "application/json",
        }
        if data is not None:
            req_headers["Content-Type"] = "application/json"
        if headers:
            req_headers.update(headers)
        req = urllib.request.Request(url, data=data, headers=req_headers, method=method.upper())
        try:
            with urllib.request.urlopen(req, timeout=timeout or self.timeout) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                return json.loads(raw) if raw.strip() else {"ok": True}
        except urllib.error.HTTPError as e:
            raw = e.read().decode("utf-8", errors="replace")
            try:
                err_obj = json.loads(raw)
            except ValueError:
                err_obj = {}
            code = str(err_obj.get("code") or _status_to_code(e.code))
            msg = str(err_obj.get("error") or f"HTTP {e.code}")
            raise TeamError(msg, code=code, status=e.code) from None
        except urllib.error.URLError as e:
            raise TeamError(f"network error: {e.reason}", code="network") from None

    # ---- Bootstrap & Auth
    def bootstrap(self) -> dict:
        return self.request_json("GET", "/api/v1/bootstrap")

    def team_members(self) -> dict:
        return self.request_json("GET", "/api/v1/team/members")

    # ---- OSS Presigned Direct Upload / Download
    def presign_upload(
        self,
        category: str,
        filename: str,
        content_type: str,
        size_bytes: int,
        sha256_hex: str,
        local_meta: dict | None = None,
    ) -> dict:
        return self.request_json(
            "POST",
            "/api/v1/storage/presign-upload",
            {
                "category": category,
                "filename": filename,
                "content_type": content_type,
                "size_bytes": size_bytes,
                "sha256": sha256_hex,
                "local_meta": local_meta or {},
            },
        )

    def commit_upload(
        self,
        file_id: str,
        etag: str = "",
        size_bytes: int = 0,
        parts: list[dict] | None = None,
    ) -> dict:
        payload: dict = {"file_id": file_id}
        if etag:
            payload["etag"] = etag
        if size_bytes > 0:
            payload["size_bytes"] = size_bytes
        if parts:
            payload["parts"] = parts
        return self.request_json("POST", "/api/v1/storage/commit", payload)

    def presign_download(self, file_id: str) -> dict:
        qs = urllib.parse.urlencode({"file_id": file_id})
        return self.request_json("GET", f"/api/v1/storage/presign-download?{qs}")

    def upload_file_direct(
        self,
        path: Path,
        category: str,
        local_meta: dict | None = None,
        progress_cb=None,
        check_active=None,
    ) -> dict:
        """Obtain presigned OSS PUT URL(s), upload directly to OSS (single or multipart), and commit."""
        if check_active:
            check_active()
        st = path.stat()
        size_bytes = st.st_size
        sha = _file_sha256(path)
        ctype = _MIME_BY_EXT.get(path.suffix.lower()) or mimetypes.guess_type(path.name)[0] or "application/octet-stream"

        pre = self.presign_upload(
            category=category,
            filename=path.name,
            content_type=ctype,
            size_bytes=size_bytes,
            sha256_hex=sha,
            local_meta=local_meta,
        )
        file_id = pre["file_id"]
        object_key = pre["object_key"]

        if pre.get("deduplicated"):
            return {
                "ok": True,
                "file_id": file_id,
                "object_key": object_key,
                "sha256": sha,
                "size_bytes": size_bytes,
                "etag": sha[:32],
                "deduplicated": True,
            }

        mode = pre.get("mode", "single")
        if mode == "multipart":
            parts_spec = pre.get("parts") or []
            completed_parts: list[dict] = []
            with path.open("rb") as fh:
                for p in parts_spec:
                    if check_active:
                        check_active()
                    part_num = int(p["part_number"])
                    offset = int(p["offset"])
                    part_size = int(p["size"])
                    fh.seek(offset)
                    chunk = fh.read(part_size)
                    etag = _put_presigned(p["upload_url"], chunk, {}, timeout=max(self.timeout, 120.0))
                    completed_parts.append({"part_number": part_num, "etag": etag})
                    if progress_cb:
                        progress_cb()
            if check_active:
                check_active()
            committed = self.commit_upload(file_id=file_id, size_bytes=size_bytes, parts=completed_parts)
        else:
            if check_active:
                check_active()
            data = path.read_bytes()
            headers = dict(pre.get("headers") or {})
            etag = _put_presigned(pre["upload_url"], data, headers, timeout=max(self.timeout, 120.0))
            if progress_cb:
                progress_cb()
            committed = self.commit_upload(file_id=file_id, etag=etag, size_bytes=size_bytes)

        f = committed.get("file") or {}
        return {
            "ok": True,
            "file_id": file_id,
            "object_key": object_key,
            "sha256": sha,
            "size_bytes": size_bytes,
            "etag": str(f.get("etag") or ""),
            "deduplicated": False,
        }

    # ---- Voice Assets
    def finalize_voice_asset(self, payload: dict) -> dict:
        return self.request_json("POST", "/api/v1/assets/voice/finalize", payload)

    # ---- Projects & Items
    def list_projects(self) -> dict:
        return self.request_json("GET", "/api/v1/projects")

    def create_project(self, name: str, key: str = "", description: str = "") -> dict:
        return self.request_json("POST", "/api/v1/projects", {"name": name, "key": key, "description": description})

    def update_project(self, project_id: str, payload: dict) -> dict:
        return self.request_json("PATCH", f"/api/v1/projects/{urllib.parse.quote(project_id, safe='')}", payload)

    def delete_project(self, project_id: str) -> dict:
        return self.request_json("DELETE", f"/api/v1/projects/{urllib.parse.quote(project_id, safe='')}")

    def list_items(self, scope: str = "all", project_id: str = "", query: str = "", include_discarded: bool = False) -> dict:
        params = {}
        if scope:
            params["scope"] = scope
        if project_id:
            params["project_id"] = project_id
        if query:
            params["query"] = query
        if include_discarded:
            params["include_discarded"] = "true"
        qs = ("?" + urllib.parse.urlencode(params)) if params else ""
        return self.request_json("GET", f"/api/v1/items{qs}")

    def get_item(self, item_id: str) -> dict:
        return self.request_json("GET", f"/api/v1/items/{urllib.parse.quote(item_id, safe='')}")

    def create_item(self, payload: dict) -> dict:
        return self.request_json("POST", "/api/v1/items", payload)

    def update_item(self, item_id: str, payload: dict) -> dict:
        return self.request_json("PATCH", f"/api/v1/items/{urllib.parse.quote(item_id, safe='')}", payload)

    def delete_item(self, item_id: str) -> dict:
        return self.request_json("DELETE", f"/api/v1/items/{urllib.parse.quote(item_id, safe='')}")

    def create_handoff(self, item_ids: list[str], lang: str = "en", mark: bool = False,
                       ttl_minutes: int | None = None) -> dict:
        payload: dict = {"item_ids": list(item_ids), "lang": lang, "mark": bool(mark)}
        if ttl_minutes is not None and int(ttl_minutes) > 0:
            payload["ttl_minutes"] = int(ttl_minutes)
        return self.request_json("POST", "/api/v1/handoff", payload)

    def submit_organize_job(self, payload: dict) -> dict:
        return self.request_json("POST", "/api/v1/organize/jobs", payload)

    def get_organize_job(self, job_id: str) -> dict:
        return self.request_json("GET", f"/api/v1/organize/jobs/{urllib.parse.quote(job_id, safe='')}")


def _file_sha256(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        while True:
            chunk = fh.read(1 << 20)
            if not chunk:
                break
            h.update(chunk)
    return h.hexdigest()


class _PresignedPutRequest(urllib.request.Request):
    def add_unredirected_header(self, key: str, val: str) -> None:
        # urllib adds a form Content-Type to requests with a body. OSS only expects
        # the Content-Type supplied in the presigned headers (none for an upload part).
        if key.lower() != "content-type":
            super().add_unredirected_header(key, val)


def _put_presigned(url: str, data: bytes, headers: dict[str, str], timeout: float = 120.0) -> str:
    req = _PresignedPutRequest(url, data=data, headers=headers, method="PUT")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return (resp.headers.get("ETag") or "").strip().strip('"')
    except urllib.error.HTTPError as e:
        raw = e.read().decode("utf-8", errors="replace")[:300]
        raise TeamError(f"OSS direct PUT HTTP {e.code}: {raw}", code="oss_upload_failed", status=e.code) from None
    except urllib.error.URLError as e:
        raise TeamError(f"OSS direct PUT network error: {e.reason}", code="network") from None


def _status_to_code(status: int) -> str:
    return {
        401: "auth_expired",
        402: "quota_exceeded",
        403: "forbidden",
        404: "not_found",
        409: "version_conflict",
        429: "rate_limited",
    }.get(status, "server_error")


def main(argv: list[str] | None = None) -> None:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("bootstrap")
    s_up = sub.add_parser("upload")
    s_up.add_argument("--file", required=True)
    s_up.add_argument("--category", required=True)
    s_fin = sub.add_parser("finalize-voice")
    s_fin.add_argument("--stdin", action="store_true")

    args = p.parse_args(argv)
    try:
        client = TeamClient(server_url_from_env_or_config(), token_from_env())
        if args.cmd == "bootstrap":
            out = client.bootstrap()
        elif args.cmd == "upload":
            out = client.upload_file_direct(Path(args.file), args.category)
        elif args.cmd == "finalize-voice":
            body = json.loads(read_stdin_utf8() or "{}") if args.stdin else {}
            out = client.finalize_voice_asset(body)
        else:
            raise TeamError(f"unknown command {args.cmd}", "bad_args")
        print(json.dumps(out, ensure_ascii=False), flush=True)
    except TeamError as e:
        print(json.dumps({"ok": False, "code": e.code, "error": str(e)}, ensure_ascii=False), flush=True)
        sys.exit(1)


if __name__ == "__main__":
    main()
