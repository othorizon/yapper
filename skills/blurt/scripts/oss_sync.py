# /// script
# requires-python = ">=3.10"
# ///
"""Cloud object storage sync, presigned download links, and synced-file cleanup (stdlib only).

Supports:
  - Generic S3-compatible endpoints (AWS S3, Cloudflare R2, MinIO, etc.) using AWS Signature Version 4.
  - Aliyun OSS quick preset using native Aliyun OSS V4 signatures (OSS4-HMAC-SHA256, virtual-hosted style).

Non-secret configuration lives in `$BLURT_HOME/config.json` under `storage.oss`:
  {
    "enabled": true,
    "preset": "aliyun" | "s3",
    "region": "cn-hangzhou",
    "endpoint": "https://oss-cn-hangzhou.aliyuncs.com",
    "bucket": "my-bucket",
    "prefix": "blurt",
    "path_style": false,
    "link_ttl_minutes": 10,
    "cleanup_days": 0
  }

Credentials (`access_key_id`, `access_key_secret`) are NEVER stored in config.json.
Desktop apps pass them via stdin JSON (`--stdin`) or callers may set `BLURT_OSS_ACCESS_KEY_ID` and
`BLURT_OSS_ACCESS_KEY_SECRET`.

Subcommands:
  oss_sync.py test [--stdin]
  oss_sync.py sync [--full] [--path PATH ...] [--stdin]
  oss_sync.py status
  oss_sync.py cleanup [--days N] [--dry-run] [--trash]
  oss_sync.py presign --file PATH [--ttl MINUTES] [--stdin]
"""
from __future__ import annotations

import argparse
import concurrent.futures
import datetime
import hashlib
import hmac
import http.client
import json
import mimetypes
import os
import re
import ssl
import subprocess
import sys
import tempfile
import time
import uuid
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
from dataclasses import dataclass
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
sys.path.insert(0, str(SCRIPTS))
import dictation  # noqa: E402
from _common import (  # noqa: E402
    blurt_home,
    blurt_workspace,
    file_lock,
    global_config,
    load_json,
    now_iso,
    read_stdin_utf8,
    real,
    save_json,
    use_system_certs,
)

use_system_certs()

DEFAULT_LINK_TTL_MINUTES = 10
MIN_LINK_TTL_MINUTES = 1
MAX_LINK_TTL_MINUTES = 7 * 24 * 60  # 10080 minutes (7 days, SigV4 / OSS V4 maximum)
MULTIPART_THRESHOLD = 16 * 1024 * 1024  # 16 MiB
MULTIPART_CHUNK = 8 * 1024 * 1024       # 8 MiB
MAX_SYNC_WORKERS = 4

ALIYUN_REGIONS: list[tuple[str, str]] = [
    ("cn-hangzhou", "https://oss-cn-hangzhou.aliyuncs.com"),
    ("cn-shanghai", "https://oss-cn-shanghai.aliyuncs.com"),
    ("cn-beijing", "https://oss-cn-beijing.aliyuncs.com"),
    ("cn-shenzhen", "https://oss-cn-shenzhen.aliyuncs.com"),
    ("cn-guangzhou", "https://oss-cn-guangzhou.aliyuncs.com"),
    ("cn-chengdu", "https://oss-cn-chengdu.aliyuncs.com"),
    ("cn-hongkong", "https://oss-cn-hongkong.aliyuncs.com"),
    ("ap-southeast-1", "https://oss-ap-southeast-1.aliyuncs.com"),
    ("us-west-1", "https://oss-us-west-1.aliyuncs.com"),
    ("eu-central-1", "https://oss-eu-central-1.aliyuncs.com"),
]

# Files inside synced trees that are local runtime / lock / temporary noise and should never upload.
SKIP_NAMES = {".DS_Store", "Thumbs.db", ".seq", ".lock", ".oss-state.lock"}
SKIP_SUFFIXES = (".tmp", ".lock", ".part", ".wal", ".shm")
SKIP_DIRS = {"live", "models", "cache", "python", "run", "tmp", "logs", "skill", "build", "secrets", "__pycache__"}
MEDIA_SUFFIXES = {".png", ".jpg", ".jpeg", ".webp", ".heic", ".wav", ".m4a", ".mov", ".mp4"}
ORIGINAL_VIDEO_NAMES = {"recording.mp4", "recording.scan.npz"}


class OSSError(Exception):
    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code
        self.missing_files: list[str] = []


def _transfer_settings(raw: dict) -> tuple:
    # Also detects edits by older clients that did not assign a revision.
    return tuple(raw.get(k) for k in ("enabled", "revision", "credential_slot", "preset", "region",
                                      "endpoint", "bucket", "prefix", "path_style", "cleanup_days",
                                      "archive_original_video"))


@dataclass
class OSSConfig:
    enabled: bool
    preset: str          # "aliyun" | "s3"
    region: str
    endpoint: str
    bucket: str
    prefix: str
    path_style: bool
    link_ttl_minutes: int
    cleanup_days: int
    access_key_id: str = ""
    access_key_secret: str = ""
    archive_original_video: bool = True

    # Present for operations started from saved settings. An edit invalidates outstanding work.
    saved_settings: tuple | None = None

    def check_active(self) -> None:
        if self.saved_settings is None:
            return
        raw = (global_config().get("storage") or {}).get("oss") or {}
        if not raw.get("enabled") or _transfer_settings(raw) != self.saved_settings:
            raise OSSError("oss_paused", "Cloud storage settings changed")

    @property
    def is_aliyun(self) -> bool:
        if self.preset == "aliyun":
            return True
        host = (urllib.parse.urlparse(self.endpoint).hostname or "").lower()
        return host.endswith(".aliyuncs.com") and self.preset != "s3"

    @property
    def aliyun_region(self) -> str:
        r = self.region.strip()
        if r.startswith("oss-"):
            r = r[4:]
        if r:
            return r
        host = (urllib.parse.urlparse(self.endpoint).hostname or "").lower()
        m = re.match(r"oss-([a-z0-9-]+?)(?:-internal)?\.aliyuncs\.com$", host)
        return m.group(1) if m else "cn-hangzhou"

    @property
    def effective_region(self) -> str:
        if self.is_aliyun:
            return self.aliyun_region
        return self.region.strip() or "us-east-1"

    @property
    def normalized_prefix(self) -> str:
        return self.prefix.strip().strip("/")

    @property
    def target_fingerprint(self) -> str:
        return json.dumps([self.preset, self.endpoint.rstrip("/"), self.bucket, self.normalized_prefix,
                           self.effective_region, self.path_style], separators=(",", ":"))

    @property
    def legacy_target(self) -> str:
        return f"{self.preset}|{self.endpoint.rstrip('/')}|{self.bucket}|{self.normalized_prefix}"

    def validate(self, require_creds: bool = True) -> None:
        if not self.endpoint or not re.match(r"^https?://[^/\s]+", self.endpoint):
            raise OSSError("bad_config", "endpoint must start with http:// or https://")
        if not self.bucket or "/" in self.bucket or any(c.isspace() for c in self.bucket):
            raise OSSError("bad_config", "invalid bucket name")
        if require_creds and (not self.access_key_id or not self.access_key_secret):
            raise OSSError("oss_no_credentials", "AccessKey ID and AccessKey Secret are required")


def clamp_ttl_minutes(v) -> int:
    try:
        n = int(v)
    except (TypeError, ValueError):
        return DEFAULT_LINK_TTL_MINUTES
    return max(MIN_LINK_TTL_MINUTES, min(MAX_LINK_TTL_MINUTES, n))


def clamp_cleanup_days(v) -> int:
    try:
        n = int(v)
    except (TypeError, ValueError):
        return 0
    return max(0, n)


def aliyun_endpoint_for(region: str) -> str:
    r = region.strip()
    if r.startswith("oss-"):
        r = r[4:]
    return f"https://oss-{r}.aliyuncs.com" if r else ""


def load_oss_config(override: dict | None = None) -> OSSConfig:
    """Read `storage.oss` from config.json, merged with optional stdin override and env credentials."""
    cfg = global_config()
    raw = dict(((cfg.get("storage") or {}).get("oss") or {}))
    saved_revision = str(raw.get("revision") or "")
    saved_settings = _transfer_settings(raw)
    if isinstance(override, dict):
        inner = override.get("oss") if isinstance(override.get("oss"), dict) else override
        for k, v in inner.items():
            if v is not None:
                raw[k] = v
    if raw.get("expected_revision", saved_revision) != saved_revision:
        raise OSSError("oss_paused", "Cloud storage settings changed")
    preset = str(raw.get("preset") or "aliyun").strip().lower()
    if preset not in ("aliyun", "s3"):
        preset = "s3"
    region = str(raw.get("region") or ("cn-hangzhou" if preset == "aliyun" else "us-east-1")).strip()
    endpoint = str(raw.get("endpoint") or "").strip().rstrip("/")
    if not endpoint and preset == "aliyun" and region:
        endpoint = aliyun_endpoint_for(region)
    bucket = str(raw.get("bucket") or "").strip()
    prefix = str(raw.get("prefix") if raw.get("prefix") is not None else "blurt").strip().strip("/")
    path_style = bool(raw.get("path_style", False)) if preset != "aliyun" else False
    ak = str(raw.get("access_key_id") or os.environ.get("BLURT_OSS_ACCESS_KEY_ID") or "").strip()
    sk = str(raw.get("access_key_secret") or os.environ.get("BLURT_OSS_ACCESS_KEY_SECRET") or "").strip()
    return OSSConfig(
        enabled=bool(raw.get("enabled", False)),
        preset=preset,
        region=region,
        endpoint=endpoint,
        bucket=bucket,
        prefix=prefix,
        path_style=path_style,
        link_ttl_minutes=clamp_ttl_minutes(raw.get("link_ttl_minutes", DEFAULT_LINK_TTL_MINUTES)),
        cleanup_days=clamp_cleanup_days(raw.get("cleanup_days", 0)),
        access_key_id=ak,
        access_key_secret=sk,
        archive_original_video=bool(raw.get("archive_original_video", True)),
        saved_settings=saved_settings,
    )


# ------------------------------------------------------------------ S3 SigV4 & Aliyun OSS V4 signing
def _hmac(key: bytes, msg: str) -> bytes:
    return hmac.new(key, msg.encode("utf-8"), hashlib.sha256).digest()


def _sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def _uri_encode(s: str, keep_slash: bool = False) -> str:
    return urllib.parse.quote(s, safe="/-_.~" if keep_slash else "-_.~")


def _canonical_query(params: dict[str, str | None], aliyun: bool) -> str:
    items = []
    for k, v in params.items():
        ek = _uri_encode(k)
        if v is None:
            items.append((ek, None))
        else:
            items.append((ek, _uri_encode(str(v))))
    items.sort(key=lambda kv: (kv[0], "" if kv[1] is None else kv[1]))
    parts = []
    for ek, ev in items:
        if ev is None:
            parts.append(ek if aliyun else f"{ek}=")
        else:
            parts.append(f"{ek}={ev}")
    return "&".join(parts)


def _progress() -> None:
    if os.environ.get("BLURT_TRANSFER_PROGRESS") == "1":
        print(".", end="", file=sys.stderr, flush=True)


class ObjectStorageClient:
    """Minimal stdlib HTTP client supporting AWS S3 SigV4 and Aliyun OSS native V4."""

    def __init__(self, cfg: OSSConfig, timeout: float = 60.0):
        cfg.validate(require_creds=True)
        self.cfg = cfg
        self.check_settings = True
        self.timeout = timeout
        parsed = urllib.parse.urlparse(cfg.endpoint)
        self.scheme = parsed.scheme.lower()
        self.base_host = parsed.netloc
        self.base_path = parsed.path.rstrip("/")
        if self.scheme not in ("http", "https") or not self.base_host:
            raise OSSError("bad_config", f"invalid endpoint: {cfg.endpoint}")

    def _target(self, key: str) -> tuple[str, str, str]:
        """Returns (request_host, request_path, canonical_uri) for an object key ('' = bucket root)."""
        clean_key = key.lstrip("/")
        encoded_key = _uri_encode(clean_key, keep_slash=True) if clean_key else ""
        if self.cfg.is_aliyun:
            host = f"{self.cfg.bucket}.{self.base_host}"
            req_path = f"/{encoded_key}" if encoded_key else "/"
            canon_uri = f"/{self.cfg.bucket}/{encoded_key}" if encoded_key else f"/{self.cfg.bucket}/"
            return host, req_path, canon_uri
        if self.cfg.path_style:
            host = self.base_host
            p = f"{self.base_path}/{self.cfg.bucket}"
            req_path = f"{p}/{encoded_key}" if encoded_key else f"{p}/"
            return host, req_path, req_path
        host = f"{self.cfg.bucket}.{self.base_host}"
        req_path = f"{self.base_path}/{encoded_key}" if encoded_key else f"{self.base_path}/"
        return host, req_path, req_path

    def _signing_key(self, date_stamp: str) -> tuple[bytes, str]:
        region = self.cfg.effective_region
        if self.cfg.is_aliyun:
            k_date = _hmac(("aliyun_v4" + self.cfg.access_key_secret).encode("utf-8"), date_stamp)
            k_region = _hmac(k_date, region)
            k_service = _hmac(k_region, "oss")
            k_signing = _hmac(k_service, "aliyun_v4_request")
            return k_signing, f"{date_stamp}/{region}/oss/aliyun_v4_request"
        k_date = _hmac(("AWS4" + self.cfg.access_key_secret).encode("utf-8"), date_stamp)
        k_region = _hmac(k_date, region)
        k_service = _hmac(k_region, "s3")
        k_signing = _hmac(k_service, "aws4_request")
        return k_signing, f"{date_stamp}/{region}/s3/aws4_request"

    def _sign_headers(
        self,
        method: str,
        key: str,
        params: dict[str, str | None],
        headers: dict[str, str],
        payload_hash: str,
        now: datetime.datetime | None = None,
    ) -> tuple[str, dict[str, str]]:
        now = now or datetime.datetime.now(datetime.timezone.utc)
        amz_date = now.strftime("%Y%m%dT%H%M%SZ")
        date_stamp = now.strftime("%Y%m%d")
        host, req_path, canon_uri = self._target(key)
        signing_key, scope = self._signing_key(date_stamp)
        canon_qs = _canonical_query(params, aliyun=self.cfg.is_aliyun)

        req_headers = {k: v for k, v in headers.items() if v is not None}
        req_headers["Host"] = host

        if self.cfg.is_aliyun:
            req_headers["x-oss-date"] = amz_date
            req_headers["x-oss-content-sha256"] = payload_hash
            lower = {k.lower(): v.strip() for k, v in req_headers.items()}
            # OSS V4 canonical headers: content-type, content-md5, all x-oss-*, plus AdditionalHeaders (host)
            canon_keys = sorted(
                k for k in lower if k in ("host", "content-type", "content-md5") or k.startswith("x-oss-")
            )
            canon_headers = "".join(f"{k}:{lower[k]}\n" for k in canon_keys)
            additional = "host"
            canon_req = "\n".join([method, canon_uri, canon_qs, canon_headers, additional, payload_hash])
            sts = "\n".join(["OSS4-HMAC-SHA256", amz_date, scope, _sha256_hex(canon_req.encode("utf-8"))])
            sig = hmac.new(signing_key, sts.encode("utf-8"), hashlib.sha256).hexdigest()
            req_headers["Authorization"] = (
                f"OSS4-HMAC-SHA256 Credential={self.cfg.access_key_id}/{scope},"
                f"AdditionalHeaders={additional},Signature={sig}"
            )
        else:
            req_headers["x-amz-date"] = amz_date
            req_headers["x-amz-content-sha256"] = payload_hash
            lower = {k.lower(): v.strip() for k, v in req_headers.items()}
            signed_keys = sorted(lower.keys())
            canon_headers = "".join(f"{k}:{lower[k]}\n" for k in signed_keys)
            signed_headers = ";".join(signed_keys)
            canon_req = "\n".join([method, canon_uri, canon_qs, canon_headers, signed_headers, payload_hash])
            sts = "\n".join(["AWS4-HMAC-SHA256", amz_date, scope, _sha256_hex(canon_req.encode("utf-8"))])
            sig = hmac.new(signing_key, sts.encode("utf-8"), hashlib.sha256).hexdigest()
            req_headers["Authorization"] = (
                f"AWS4-HMAC-SHA256 Credential={self.cfg.access_key_id}/{scope}, "
                f"SignedHeaders={signed_headers}, Signature={sig}"
            )

        url = f"{self.scheme}://{host}{req_path}"
        if canon_qs:
            url += "?" + canon_qs
        return url, req_headers

    def presign_get(
        self,
        key: str,
        expires_seconds: int = DEFAULT_LINK_TTL_MINUTES * 60,
        now: datetime.datetime | None = None,
    ) -> str:
        """Build a presigned GET URL (pure offline signing, no network call)."""
        expires = max(60, min(7 * 24 * 3600, int(expires_seconds)))
        now = now or datetime.datetime.now(datetime.timezone.utc)
        amz_date = now.strftime("%Y%m%dT%H%M%SZ")
        date_stamp = now.strftime("%Y%m%d")
        host, req_path, canon_uri = self._target(key)
        signing_key, scope = self._signing_key(date_stamp)
        canon_headers = f"host:{host}\n"

        if self.cfg.is_aliyun:
            params: dict[str, str | None] = {
                "x-oss-signature-version": "OSS4-HMAC-SHA256",
                "x-oss-credential": f"{self.cfg.access_key_id}/{scope}",
                "x-oss-date": amz_date,
                "x-oss-expires": str(expires),
                "x-oss-additional-headers": "host",
            }
            canon_qs = _canonical_query(params, aliyun=True)
            canon_req = "\n".join(["GET", canon_uri, canon_qs, canon_headers, "host", "UNSIGNED-PAYLOAD"])
            sts = "\n".join(["OSS4-HMAC-SHA256", amz_date, scope, _sha256_hex(canon_req.encode("utf-8"))])
            sig = hmac.new(signing_key, sts.encode("utf-8"), hashlib.sha256).hexdigest()
            return f"{self.scheme}://{host}{req_path}?{canon_qs}&x-oss-signature={sig}"

        params = {
            "X-Amz-Algorithm": "AWS4-HMAC-SHA256",
            "X-Amz-Credential": f"{self.cfg.access_key_id}/{scope}",
            "X-Amz-Date": amz_date,
            "X-Amz-Expires": str(expires),
            "X-Amz-SignedHeaders": "host",
        }
        canon_qs = _canonical_query(params, aliyun=False)
        canon_req = "\n".join(["GET", canon_uri, canon_qs, canon_headers, "host", "UNSIGNED-PAYLOAD"])
        sts = "\n".join(["AWS4-HMAC-SHA256", amz_date, scope, _sha256_hex(canon_req.encode("utf-8"))])
        sig = hmac.new(signing_key, sts.encode("utf-8"), hashlib.sha256).hexdigest()
        return f"{self.scheme}://{host}{req_path}?{canon_qs}&X-Amz-Signature={sig}"

    def _request(
        self,
        method: str,
        key: str,
        *,
        params: dict[str, str | None] | None = None,
        headers: dict[str, str] | None = None,
        body: bytes = b"",
    ) -> tuple[int, dict[str, str], bytes]:
        if self.check_settings:
            self.cfg.check_active()
        payload_hash = "UNSIGNED-PAYLOAD" if self.cfg.is_aliyun else _sha256_hex(body)
        req_headers = dict(headers or {})
        if body or method in ("PUT", "POST"):
            req_headers.setdefault("Content-Length", str(len(body)))
            req_headers.setdefault("Content-Type", "application/octet-stream")
        url, signed_headers = self._sign_headers(method, key, params or {}, req_headers, payload_hash)
        req = urllib.request.Request(url, data=body if method in ("PUT", "POST") else None, headers=signed_headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                resp_headers = {k.lower(): v for k, v in resp.headers.items()}
                data = resp.read()
                _progress()
                return resp.status, resp_headers, data
        except urllib.error.HTTPError as e:
            err_body = b""
            try:
                err_body = e.read()
            except OSError:
                pass
            raise self._classify_http_error(e.code, err_body) from None
        except TimeoutError:
            raise OSSError("oss_timeout", "connection timed out") from None
        except (urllib.error.URLError, ssl.SSLError, http.client.HTTPException, OSError) as e:
            raise OSSError("oss_network", f"network error: {e}") from None

    @staticmethod
    def _classify_http_error(status: int, body: bytes) -> OSSError:
        xml_code, xml_msg = "", ""
        if body:
            try:
                root = ET.fromstring(body)
                for el in root.iter():
                    tag = el.tag.rsplit("}", 1)[-1]
                    if tag == "Code" and not xml_code:
                        xml_code = (el.text or "").strip()
                    elif tag == "Message" and not xml_msg:
                        xml_msg = (el.text or "").strip()
            except ET.ParseError:
                pass
        detail = f"HTTP {status}" + (f" ({xml_code}: {xml_msg})" if xml_code else "")
        if xml_code in ("InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidSecurity", "SecurityTokenExpired") or status == 401:
            return OSSError("oss_auth", detail)
        if xml_code in ("NoSuchBucket",):
            return OSSError("oss_no_bucket", detail)
        if status == 403 or xml_code in ("AccessDenied",):
            return OSSError("oss_forbidden", detail)
        if status == 404:
            return OSSError("oss_not_found", detail)
        return OSSError("oss_upload_failed", detail)

    def test_connection(self) -> tuple[int, bool]:
        """Exercise a private GET link using the same permissions a handoff needs."""
        self.check_settings = False  # the form tests an unsaved destination
        t0 = time.monotonic()
        probe_key = _join_key(self.cfg.normalized_prefix, ".blurt-connection-test", uuid.uuid4().hex)
        payload = uuid.uuid4().bytes
        self.put_bytes(probe_key, payload)
        removed = False
        try:
            try:
                with urllib.request.urlopen(self.presign_get(probe_key, 60), timeout=self.timeout) as resp:
                    if resp.read(len(payload) + 1) != payload:
                        raise OSSError("oss_read_failed", "Probe contents did not match")
            except urllib.error.HTTPError as e:
                raise OSSError("oss_read_failed", f"GET probe returned HTTP {e.code}") from None
            except (OSError, http.client.HTTPException) as e:
                raise OSSError("oss_network", f"GET probe failed: {e}") from None
        finally:
            try:
                self._request("DELETE", probe_key)
                removed = True
            except OSSError as e:
                # Delete permission is optional for an archive.
                print(f"Could not remove connection probe: {e}", file=sys.stderr)
        return int(round((time.monotonic() - t0) * 1000)), removed

    def _metadata(self, transfer: str) -> dict[str, str]:
        prefix = "x-oss" if self.cfg.is_aliyun else "x-amz"
        return {f"{prefix}-meta-blurt-upload": transfer}

    def _receipt(self, key: str, etag: str, size: int, transfer: str) -> str:
        if etag.strip('" '):
            return etag.strip('" ')
        # A previous object of the same length is not evidence of this write.
        _, head, _ = self._request("HEAD", key)
        if (head.get("content-length") == str(size)
                and self._metadata(transfer).items() <= head.items() and head.get("etag", "").strip('" ')):
            return head["etag"].strip('" ')
        raise OSSError("oss_upload_failed", "Object has no verifiable upload receipt")

    def matches(self, entry: dict) -> bool:
        if not entry.get("etag") or not entry.get("key") or not isinstance(entry.get("size"), int):
            return False
        try:
            _, head, _ = self._request("HEAD", entry["key"])
        except OSSError as e:
            if e.code == "oss_not_found":
                return False
            raise
        return (head.get("content-length") == str(entry["size"])
                and head.get("etag", "").strip('" ') == entry["etag"])

    def copy_legacy_version(self, entry: dict, key: str, name: str) -> tuple[str, str] | None:
        """Pin a cloud-only legacy receipt before giving its mutable key to a new reader."""
        self.cfg.check_active()
        req = urllib.request.Request(self.presign_get(entry["key"]), headers={"If-Match": f'"{entry["etag"]}"'})
        with tempfile.TemporaryDirectory(prefix="blurt-archive-") as tmp:
            copy = Path(tmp) / "download"
            try:
                with urllib.request.urlopen(req, timeout=self.timeout) as response, copy.open("wb") as out:
                    if (response.headers.get("ETag", "").strip('" ') != entry["etag"]
                            or response.headers.get("Content-Length") != str(entry["size"])):
                        return None
                    for chunk in iter(lambda: response.read(1024 * 1024), b""):
                        self.cfg.check_active()
                        out.write(chunk)
                        _progress()
            except urllib.error.HTTPError as e:
                if e.code in (404, 412):
                    return None
                raise self._classify_http_error(e.code, e.read()) from None
            except (urllib.error.URLError, http.client.HTTPException) as e:
                raise OSSError("oss_network", "Could not read the archived file") from e
            if copy.stat().st_size != entry["size"]:
                return None
            return self.put_file(key, copy, _guess_content_type(name))

    def put_bytes(self, key: str, data: bytes, content_type: str | None = None) -> str:
        transfer = uuid.uuid4().hex
        headers = {"Content-Type": content_type or _guess_content_type(key), **self._metadata(transfer)}
        _, hdrs, _ = self._request("PUT", key, headers=headers, body=data)
        return self._receipt(key, hdrs.get("etag", ""), len(data), transfer)

    def put_file(self, key: str, path: Path, content_type: str | None = None) -> tuple[str, str]:
        size = path.stat().st_size
        ct = content_type or _guess_content_type(path.name)
        if size <= MULTIPART_THRESHOLD:
            data = path.read_bytes()
            return self.put_bytes(key, data, content_type=ct), hashlib.sha256(data).hexdigest()
        return self._multipart_upload(key, path, ct)

    def _multipart_upload(self, key: str, path: Path, content_type: str) -> tuple[str, str]:
        digest = hashlib.sha256()
        transfer = uuid.uuid4().hex
        size = path.stat().st_size
        headers = {"Content-Type": content_type, **self._metadata(transfer)}
        _, _, init_body = self._request("POST", key, params={"uploads": None}, headers=headers)
        upload_id = _xml_text(init_body, "UploadId")
        if not upload_id:
            raise OSSError("oss_upload_failed", "multipart upload did not return UploadId")
        parts: list[tuple[int, str]] = []
        try:
            with open(path, "rb") as fh:
                part_no = 1
                while True:
                    chunk = fh.read(MULTIPART_CHUNK)
                    if not chunk:
                        break
                    digest.update(chunk)
                    _, hdrs, _ = self._request(
                        "PUT",
                        key,
                        params={"partNumber": str(part_no), "uploadId": upload_id},
                        body=chunk,
                    )
                    etag = hdrs.get("etag", "").strip('"')
                    if not etag:
                        raise OSSError("oss_upload_failed", f"part {part_no} missing ETag")
                    parts.append((part_no, etag))
                    part_no += 1
            xml_parts = "".join(
                f"<Part><PartNumber>{n}</PartNumber><ETag>\"{et}\"</ETag></Part>" for n, et in parts
            )
            complete_body = f"<CompleteMultipartUpload>{xml_parts}</CompleteMultipartUpload>".encode("utf-8")
            _, hdrs, resp_body = self._request(
                "POST",
                key,
                params={"uploadId": upload_id},
                headers={"Content-Type": "application/xml"},
                body=complete_body,
            )
            try:
                root = ET.fromstring(resp_body)
            except ET.ParseError:
                raise OSSError("oss_upload_failed", "Invalid multipart completion XML") from None
            if root.tag.rsplit("}", 1)[-1] != "CompleteMultipartUploadResult":
                raise self._classify_http_error(200, resp_body)
            etag = root.findtext("{*}ETag") or hdrs.get("etag", "")
            return self._receipt(key, etag, size, transfer), digest.hexdigest()
        except Exception:
            try:
                self._request("DELETE", key, params={"uploadId": upload_id})
            except OSSError:
                pass
            raise


def _xml_text(data: bytes, tag_name: str) -> str:
    try:
        root = ET.fromstring(data)
    except ET.ParseError:
        return ""
    for el in root.iter():
        if el.tag.rsplit("}", 1)[-1] == tag_name and el.text:
            return el.text.strip()
    return ""


def _guess_content_type(name: str) -> str:
    low = name.lower()
    if low.endswith(".md"):
        return "text/markdown; charset=utf-8"
    if low.endswith(".jsonl") or low.endswith(".json"):
        return "application/json; charset=utf-8"
    if low.endswith(".wav"):
        return "audio/wav"
    if low.endswith(".mp4"):
        return "video/mp4"
    ct, _ = mimetypes.guess_type(name)
    return ct or "application/octet-stream"


def _join_key(*parts: str) -> str:
    cleaned = [p.strip("/") for p in parts if p and p.strip("/")]
    return "/".join(cleaned)


# ------------------------------------------------------------------ Local data discovery & key mapping
def _state_file() -> Path:
    return blurt_home() / "oss-state.json"


def _active_recording_session() -> Path | None:
    rec = load_json(blurt_home() / "recording.json", {})
    if isinstance(rec, dict) and rec.get("session"):
        return real(rec["session"])
    return None


def _project_stores() -> list[tuple[str, Path]]:
    """Returns [(project_id, store_root)] for every registered project whose .blurt exists."""
    out: list[tuple[str, Path]] = []
    reg = load_json(blurt_home() / "projects.json", {})
    if not isinstance(reg, dict):
        return out
    cloud_root = real(blurt_home() / "cloud")
    for entry in reg.get("projects") or []:
        if not isinstance(entry, dict) or not entry.get("id") or not entry.get("path"):
            continue
        if entry.get("cloud"):
            continue
        p = real(entry["path"])
        try:
            if p.is_relative_to(cloud_root):
                continue
        except AttributeError:
            pass
        store_dir = p / ".blurt"
        if store_dir.is_dir():
            out.append((str(entry["id"]), store_dir))
    return out


def _cloud_project_stores() -> list[tuple[str, Path]]:
    """Returns [(project_id, store_root)] for registered cloud projects whose .blurt exists."""
    out: list[tuple[str, Path]] = []
    reg = load_json(blurt_home() / "projects.json", {})
    if not isinstance(reg, dict):
        return out
    for entry in reg.get("projects") or []:
        if not isinstance(entry, dict) or not entry.get("id") or not entry.get("path") or not entry.get("cloud"):
            continue
        p = real(entry["path"])
        store_dir = p / ".blurt"
        if store_dir.is_dir():
            out.append((str(entry["id"]), store_dir))
    return out


def _all_project_stores() -> list[tuple[str, Path]]:
    out: list[tuple[str, Path]] = []
    seen: set[str] = set()
    for pid, store_dir in _project_stores() + _cloud_project_stores():
        if pid not in seen:
            seen.add(pid)
            out.append((pid, store_dir))
    return out


def sync_roots() -> list[tuple[str, Path]]:
    """Every local tree synced to OSS as (remote_subprefix, local_dir).

    Covers:
      - Inbox store & cards:    $BLURT_WORKSPACE/inbox/
      - Legacy v0.6 recordings: $BLURT_WORKSPACE/recordings/
      - Project stores & cards: <project>/.blurt/ (plus cloud project sessions/)
      - Handoff notes:          $BLURT_HOME/handoff/
      - Dictation history/wav:  $BLURT_HOME/dictation/
      - Screen-text history:    $BLURT_HOME/screen-text/
    Excludes: models/, index.db, cache/, python/, run/, tmp/, logs/, skill/, build/, secrets/.
    """
    home = real(blurt_home())
    ws = real(blurt_workspace())
    roots: list[tuple[str, Path]] = [
        ("inbox", ws / "inbox"),
        ("recordings", ws / "recordings"),
        ("handoff", home / "handoff"),
        ("dictation", home / "dictation"),
        ("screen-text", home / "screen-text"),
    ]
    for pid, store_dir in _all_project_stores():
        roots.append((f"projects/{pid}", store_dir))
    return roots


def _saved_dictation_audio() -> set[Path]:
    directory = blurt_home() / "dictation"
    return {real(directory / e["audio"]) for e in dictation.load(directory / "history.jsonl")
            if isinstance(e.get("audio"), str) and e["audio"]}


def _kept_shot_voices(batch_dir: Path, cache: dict[Path, set[str]] | None = None) -> set[str]:
    """The voice notes a capture batch kept: shots.jsonl's `voice` per capture (later lines win, key by key; a
    dropped voice is written back as null). A note records straight into shots/NNN.wav (an edit's re-record into
    shots/NNN.retake.wav) and the capture names it only once the recording is kept, so an unnamed wav is one still
    being written, or one about to be deleted."""
    key = real(batch_dir)
    if cache is not None and key in cache:
        return cache[key]
    voices: dict[object, object] = {}
    try:
        lines = (batch_dir / "shots.jsonl").read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeDecodeError):
        lines = []
    for line in lines:
        try:
            o = json.loads(line)
        except ValueError:
            continue
        if isinstance(o, dict) and "n" in o and "voice" in o:
            voices[o["n"]] = o["voice"]
    kept = {v for v in voices.values() if isinstance(v, str) and v}
    if cache is not None:
        cache[key] = kept
    return kept


def _archive_original_video_setting() -> bool:
    raw = (global_config().get("storage") or {}).get("oss") or {}
    v = raw.get("archive_original_video", True)
    return True if v is None else bool(v)


def _session_all_items_discarded(session_dir: Path, cache: dict[Path, bool] | None = None) -> bool:
    """True when a finalized organized session has items and every single one is discarded/removed."""
    key = real(session_dir)
    if cache is not None and key in cache:
        return cache[key]

    def _compute() -> bool:
        try:
            meta = load_json(session_dir / "meta.json", {}) or {}
        except (ValueError, OSError):
            return False
        if not isinstance(meta, dict) or meta.get("video_only"):
            return False
        batch_path = session_dir / "batch.json"
        if not batch_path.is_file():
            return False
        try:
            batch = load_json(batch_path, {}) or {}
        except (ValueError, OSError):
            return False
        if not isinstance(batch, dict) or batch.get("processing"):
            return False
        uids = [u for u in (batch.get("items") or []) if isinstance(u, str) and u]
        removed = batch.get("removed") if isinstance(batch.get("removed"), dict) else {}
        if not uids:
            return bool(removed)
        import store as st  # noqa: PLC0415

        stores = [st.inbox_store()] + [st.Store(root) for _, root in _all_project_stores()]
        uid_state: dict[str, str] = {}
        for s in stores:
            if not s.items_dir.is_dir():
                continue
            for p in s.items_dir.glob("*.md"):
                try:
                    hdr = st.read_header(p)
                except Exception:  # noqa: BLE001
                    continue
                if isinstance(hdr, dict) and hdr.get("uid") in uids:
                    uid_state[hdr["uid"]] = str(hdr.get("state") or "new")
        for uid in uids:
            if uid in removed:
                continue
            if uid_state.get(uid) != "discarded":
                return False
        return True

    res = _compute()
    if cache is not None:
        cache[key] = res
    return res


def _should_skip_file(rel: Path, abs_path: Path, active_session: Path | None,
                      saved_audio: set[Path] | None = None, *,
                      apply_video_policy: bool = False,
                      archive_original_video: bool = True,
                      discarded_cache: dict[Path, bool] | None = None,
                      voices_cache: dict[Path, set[str]] | None = None) -> bool:
    name = abs_path.name
    if not rel.parts:
        return True
    # A capture's voice note is archived once its capture keeps it (as dictation's take below): a sweep during the
    # recording read a growing file ("File changed during upload", every 8 s debounced sync while a note was said)
    if (len(rel.parts) >= 3 and rel.parent.name == "shots" and name.lower().endswith(".wav")
            and f"shots/{name}" not in _kept_shot_voices(abs_path.parent.parent, voices_cache)):
        return True
    # The recorder creates a named take and its working pieces before deciding whether to keep audio.
    if (rel.parent == Path("audio") and re.match(r"d-\d{8}-\d{6}-[0-9a-f]{4}[-.]", name)
            and abs_path.parent == real(blurt_home() / "dictation/audio")):
        kept = _saved_dictation_audio() if saved_audio is None else saved_audio
        if not dictation.TAKE_WAV.fullmatch(name) or abs_path not in kept:
            return True
    if name in SKIP_NAMES or name.startswith(".#") or name.startswith("._"):
        return True
    if any(name.endswith(suf) for suf in SKIP_SUFFIXES):
        return True
    parts = rel.parts
    # Both recorders create the pending marker before writing media. Older native
    # recordings have no marker and only gain a final video field when kept.
    root = abs_path.parents[len(parts) - 1]
    session_parts = parts[1:] if parts[0] == "sessions" else parts if root == real(blurt_workspace()) / "recordings" else ()
    if len(session_parts) >= 2:
        directory = abs_path.parents[len(session_parts) - 2]
        if (directory / ".recording-pending").exists():
            return True
        if re.fullmatch(r"\d{8}-\d{6}", directory.name) or (directory / "recording.mp4").is_file():
            try:
                meta = load_json(directory / "meta.json", {})
            except (ValueError, OSError):
                return True
            if (not isinstance(meta, dict) or meta.get("state") == "failed"
                    or not (meta.get("video") or meta.get("video_removed") or meta.get("mode") == "shots")):
                return True
            if apply_video_policy and name in ORIGINAL_VIDEO_NAMES:
                if not archive_original_video:
                    return True
                if _session_all_items_discarded(directory, discarded_cache):
                    return True
    if any(p.startswith(".") for p in parts):
        return True
    if any(part.lower() in SKIP_DIRS for part in parts[:-1]) or name.startswith("index.db"):
        return True
    if active_session is not None:
        try:
            abs_path.relative_to(active_session)
            return True
        except ValueError:
            pass
    return False


def source_prefix(cfg: OSSConfig) -> str:
    with file_lock(blurt_home() / ".oss-state.lock"):
        path = blurt_home() / "oss-source.json"
        source = load_json(path, None)
        if not isinstance(source, str) or not re.fullmatch(r"[0-9a-f]{32}", source):
            source = uuid.uuid4().hex
            save_json(path, source)
    return _join_key(cfg.normalized_prefix, "sources", source)


def remote_key_for_path(path: Path, prefix: str) -> str:
    """Map any local Blurt file (or external attached file) to its deterministic OSS object key."""
    p = real(path)
    for subprefix, root in sync_roots():
        try:
            rel = p.relative_to(real(root))
            if _should_skip_file(rel, p, _active_recording_session()):
                raise OSSError("oss_upload_failed", f"Cannot archive a runtime file: {p}")
            return _join_key(prefix, subprefix, rel.as_posix())
        except ValueError:
            continue
    # External attachments have no managed store identity.
    digest = hashlib.sha256(os.fsencode(p)).hexdigest()[:16]
    safe_name = re.sub(r"[^A-Za-z0-9._\u4e00-\u9fff-]", "_", p.name) or "file"
    return _join_key(prefix, "attachments", digest, safe_name)


def collect_sync_files(only_paths: list[Path] | None = None, *,
                       archive_original_video: bool | None = None) -> list[tuple[Path, str]]:
    """Return [(local_abs_path, remote_subpath_without_prefix)] for all files in sync roots."""
    active = _active_recording_session()
    saved_audio = _saved_dictation_audio()
    archive_video = _archive_original_video_setting() if archive_original_video is None else bool(archive_original_video)
    discarded_cache: dict[Path, bool] = {}
    voices_cache: dict[Path, set[str]] = {}
    selected = None
    if only_paths:
        selected = {real(p) for p in only_paths if not p.is_symlink()}
    files = {}
    cloud_store_roots = {real(r) for _, r in _cloud_project_stores()}
    for subprefix, root in sync_roots():
        if root != real(root) or not root.is_dir():
            continue
        is_cloud_store = real(root) in cloud_store_roots

        def add(path: Path) -> None:
            rel = path.relative_to(root)
            if is_cloud_store and (not rel.parts or rel.parts[0] != "sessions"):
                return
            if path == real(path) and not _should_skip_file(
                rel, path, active, saved_audio,
                apply_video_policy=True, archive_original_video=archive_video, discarded_cache=discarded_cache,
                voices_cache=voices_cache,
            ):
                files.setdefault(path, _join_key(subprefix, rel.as_posix()))

        default_starts = [root / "sessions"] if is_cloud_store else [root]
        starts = default_starts if selected is None else [p for p in selected if p.is_relative_to(root)]
        for start in starts:
            if start.is_file():
                add(start)
                continue
            if not start.is_dir() or (active is not None and start.is_relative_to(active)):
                continue
            if any(part.startswith(".") or part.lower() in SKIP_DIRS for part in start.relative_to(root).parts):
                continue
            for directory, dirs, names in os.walk(start):
                parent = Path(directory)
                dirs[:] = [d for d in dirs if not d.startswith(".") and d.lower() not in SKIP_DIRS
                           and not (parent / d).is_symlink() and parent / d != active]
                for name in names:
                    path = parent / name
                    if path.is_file():
                        add(path)
    return list(files.items())


# ------------------------------------------------------------------ Ledger & sync operations
def _archive_history(state: dict) -> bool:
    return bool(state.get("has_archives") or state.get("files") or
                (not state.get("receipt_schema") and state.get("last_sync") and state.get("last_cleanup")))


def _load_state(cfg: OSSConfig | None = None) -> dict:
    st = load_json(_state_file(), {})
    if not isinstance(st, dict):
        st = {}
    if cfg is not None:
        target = cfg.target_fingerprint
        old_target = st.get("target")
        if old_target not in (target, cfg.legacy_target):
            others = st.pop("other_targets", {})
            if old_target:
                others[old_target] = st
            st = others.pop(target, None)
            if st is None:
                st = others.pop(cfg.legacy_target, {})
            st["other_targets"] = others
        st["target"] = target
    st.setdefault("files", {})
    st["has_archives"] = _archive_history(st)
    if cfg is not None and st.get("receipt_schema") != 3:
        # Before stable IDs were stored, both flat and per-device keys already encoded the project identity.
        base = _join_key(cfg.normalized_prefix)
        for old_path, entry in list(st["files"].items()):
            key = entry.get("logical") or entry.get("key", "")
            if base and not key.startswith(base + "/"):
                continue
            suffix = key[len(base) + 1:] if base else key
            project = re.fullmatch(r"(?:sources/[0-9a-f]{32}/)?(projects/[^/]+/.+)", suffix)
            if project and Path(old_path).is_absolute():
                st["files"].setdefault(project[1], entry)
                del st["files"][old_path]
        st["receipt_schema"] = 3
    if st.get("cleanup_error") == "oss_archive_changed":
        # Previous ledgers marked each changed remote by clearing its ETag.
        for entry in st["files"].values():
            if not entry.get("etag"):
                entry["error"] = "oss_archive_changed"
        st.pop("cleanup_error")
    return st


def _path_lock(identity: str):
    # Serialize uploads and cleanup of a path across processes; bound the number of lock files.
    stripe = hashlib.sha256(os.fsencode(identity)).hexdigest()[:2]
    return file_lock(blurt_home() / ".oss-locks" / stripe)


def _receipt_id(path: Path, logical: str, prefix: str) -> str:
    subpath = logical.removeprefix(prefix + "/")
    return subpath if subpath.startswith("projects/") else str(path)


def _entry(cfg: OSSConfig, receipt_id: str) -> dict:
    with file_lock(blurt_home() / ".oss-state.lock"):
        return _load_state(cfg)["files"].get(receipt_id, {})


def _record(cfg: OSSConfig, receipt_id: str, entry: dict) -> None:
    with file_lock(blurt_home() / ".oss-state.lock"):
        cfg.check_active()
        state = _load_state(cfg)
        state["has_archives"] = True
        state["files"][receipt_id] = entry
        save_json(_state_file(), state)


def _file_digest(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as file:
        for chunk in iter(lambda: file.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def _version_key(prefix: str, logical: str) -> str:
    return _join_key(prefix, "versions", uuid.uuid4().hex, logical.removeprefix(prefix + "/"))


def _same_file_version(before, after) -> bool:
    return (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns) == (
        after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns, after.st_ctime_ns)


def _upload(client: ObjectStorageClient, path: Path, logical: str, prefix: str, *,
            verify: bool = False, full: bool = False) -> tuple[dict, bool]:
    """Caller holds the path lock. Only bytes confirmed by a completed PUT become current."""
    cfg = client.cfg
    cfg.check_active()
    receipt_id = _receipt_id(path, logical, prefix)
    entry = _entry(cfg, receipt_id)
    before = path.stat()
    if (not full and entry.get("logical") == logical and entry.get("etag")
            and before.st_size == entry.get("size") and before.st_mtime_ns == entry.get("mtime_ns")
            and _file_digest(path) == entry.get("sha256") and (not verify or client.matches(entry))
            and _same_file_version(before, path.stat())):
        return entry, False
    if entry.get("etag"):
        # Once a new version is observed, losing the local path cannot revive the old one.
        _record(cfg, receipt_id, {**entry, "logical": logical, "etag": ""})
    key = _version_key(prefix, logical)
    etag, digest = client.put_file(key, path)
    after = path.stat()
    if not _same_file_version(before, after):
        raise OSSError("oss_upload_failed", f"File changed during upload: {path}")
    entry = {"logical": logical, "key": key, "sha256": digest, "size": before.st_size,
             "mtime_ns": before.st_mtime_ns, "etag": etag, "synced_at": now_iso()}
    _record(cfg, receipt_id, entry)
    return entry, True


def sync_files(cfg: OSSConfig, *, full: bool = False, only_paths: list[Path] | None = None) -> dict:
    cfg.check_active()
    client = ObjectStorageClient(cfg)
    candidates = collect_sync_files(only_paths=only_paths, archive_original_video=cfg.archive_original_video)
    prefix = source_prefix(cfg)
    lock = blurt_home() / ".oss-state.lock"
    def sync_one(candidate):
        path, subpath = candidate
        with _path_lock(subpath):
            if not path.is_file():
                return {}, False  # cleanup may have completed since enumeration
            logical = remote_key_for_path(path, prefix)
            if logical != _join_key(prefix, subpath):
                raise OSSError("oss_upload_failed", f"File moved before upload: {path}")
            return _upload(client, path, logical, prefix, full=full)

    uploaded = skipped = uploaded_bytes = 0
    errors = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=MAX_SYNC_WORKERS) as pool:
        futures = {pool.submit(sync_one, candidate): candidate[0] for candidate in candidates}
        for future in concurrent.futures.as_completed(futures):
            try:
                entry, changed = future.result()
                _progress()
                if changed:
                    uploaded += 1
                    uploaded_bytes += entry["size"]
                else:
                    skipped += 1
            except (OSSError, OSError) as e:
                if isinstance(e, OSSError) and e.code == "oss_paused":
                    for pending in futures:
                        pending.cancel()
                    raise
                errors.append((getattr(e, "code", "oss_upload_failed"), f"{futures[future].name}: {e}"))

    synced_at = now_iso()
    with file_lock(lock):
        cfg.check_active()
        state = _load_state(cfg)
        state.update(last_sync=synced_at, last_error=errors[0][0] if errors else None)
        save_json(_state_file(), state)
    return {"ok": not errors, "code": errors[0][0] if errors else None,
            "error": "; ".join(e for _, e in errors[:3]) or None,
            "uploaded": uploaded, "skipped": skipped, "failed": len(errors), "bytes": uploaded_bytes,
            "synced_files": sum(bool(e.get("etag")) for e in state["files"].values()), "synced_at": synced_at}


def ensure_archived(client: ObjectStorageClient, paths: list[Path]) -> dict[Path, str]:
    cfg = client.cfg
    prefix = source_prefix(cfg)
    keys = {}
    missing = []
    for raw_path in paths:
        cfg.check_active()
        path = real(raw_path)
        logical = remote_key_for_path(path, prefix)
        with _path_lock(logical.removeprefix(prefix + "/")):
            if path.is_file():
                entry, _ = _upload(client, path, logical, prefix, verify=True)
            else:
                receipt_id = _receipt_id(path, logical, prefix)
                entry = _entry(cfg, receipt_id)
                if not client.matches(entry):
                    missing.append(str(path))
                    continue
                if not entry.get("sha256"):
                    key = _version_key(prefix, logical)
                    receipt = client.copy_legacy_version(entry, key, path.name)
                    if receipt is None:
                        missing.append(str(path))
                        continue
                    etag, digest = receipt
                    entry = {**entry, "logical": logical, "key": key, "etag": etag, "sha256": digest}
                    _record(cfg, receipt_id, entry)
            keys[path] = entry["key"]
    if missing:
        error = OSSError("oss_missing_files", "\n".join(missing))
        error.missing_files = missing
        raise error
    return keys


def record_published_note(cfg: OSSConfig) -> None:
    # A share with no attachments can be the first cloud copy, before any background sync.
    with file_lock(blurt_home() / ".oss-state.lock"):
        cfg.check_active()
        state = _load_state(cfg)
        if not state.get("has_archives"):
            state["has_archives"] = True
            save_json(_state_file(), state)


def _is_cleanup_eligible(path: Path) -> bool:
    """Only Blurt-owned media and generated notes, including at the instant of removal."""
    if path != real(path) or not path.is_file():
        return False
    for name, root in sync_roots():
        if root != real(root) or not path.is_relative_to(root):
            continue
        rel = path.relative_to(root)
        if _should_skip_file(rel, path, _active_recording_session()):
            return False
        parts = rel.parts
        if name == "handoff":
            return len(parts) == 1 and re.fullmatch(r"H-\d{4,}\.md", path.name) is not None
        if name == "dictation":
            return len(parts) == 2 and parts[0] == "audio" and path.suffix.lower() in {".wav", ".m4a"}
        if name == "recordings":
            session = parts
        elif name == "inbox" or name.startswith("projects/"):
            if len(parts) == 3 and parts[0] == "assets":
                return path.suffix.lower() in MEDIA_SUFFIXES
            if parts[0] != "sessions":
                return False
            session = parts[1:]
        else:
            return False
        return ((len(session) == 2 and path.name in {"recording.mp4", "audio.wav"})
                or (len(session) == 3 and session[1] in {"shots", "frames", "clips"}
                    and path.suffix.lower() in MEDIA_SUFFIXES))
    return False


def _move_to_trash(path: Path) -> None:
    if sys.platform == "win32":
        import ctypes
        from ctypes import wintypes

        class _SHFILEOPSTRUCTW(ctypes.Structure):
            if ctypes.sizeof(ctypes.c_void_p) == 4:
                _pack_ = 1
            _fields_ = [
                ("hwnd", wintypes.HWND),
                ("wFunc", ctypes.c_uint),
                ("pFrom", wintypes.LPCWSTR),
                ("pTo", wintypes.LPCWSTR),
                ("fFlags", ctypes.c_uint16),
                ("fAnyOperationsAborted", wintypes.BOOL),
                ("hNameMappings", ctypes.c_void_p),
                ("lpszProgressTitle", wintypes.LPCWSTR),
            ]

        FO_DELETE = 3
        FOF_SILENT = 0x0004
        FOF_NOCONFIRMATION = 0x0010
        FOF_ALLOWUNDO = 0x0040
        pfrom_buf = ctypes.create_unicode_buffer(str(path) + "\0\0")
        op = _SHFILEOPSTRUCTW(
            hwnd=None,
            wFunc=FO_DELETE,
            pFrom=ctypes.cast(pfrom_buf, wintypes.LPCWSTR),
            pTo=None,
            fFlags=FOF_ALLOWUNDO | FOF_NOCONFIRMATION | FOF_SILENT,
            fAnyOperationsAborted=False,
            hNameMappings=None,
            lpszProgressTitle=None,
        )
        shell32 = ctypes.windll.shell32
        shell32.SHFileOperationW.argtypes = [ctypes.POINTER(_SHFILEOPSTRUCTW)]
        shell32.SHFileOperationW.restype = ctypes.c_int
        rc = shell32.SHFileOperationW(ctypes.byref(op))
        if rc != 0 or op.fAnyOperationsAborted:
            raise OSSError("oss_cleanup_failed", f"Could not move {path} to Recycle Bin")
        return
    if sys.platform != "darwin":
        raise OSSError("oss_trash_unsupported", "System Trash is unavailable")
    script = ('ObjC.import("Foundation"); function run(a) { var err = Ref(); '
              'if (!$.NSFileManager.defaultManager.trashItemAtURLResultingItemURLError('
              '$.NSURL.fileURLWithPath(a[0]), null, err)) throw Error(ObjC.unwrap(err[0].localizedDescription)); }')
    result = subprocess.run(["/usr/bin/osascript", "-l", "JavaScript", "-e", script, str(path)],
                            capture_output=True, timeout=15)
    if result.returncode:
        raise OSSError("oss_cleanup_failed", f"Could not move {path} to Trash")


def cleanup_synced(cfg: OSSConfig, *, days: int | None = None, dry_run: bool = False, trash: bool = False) -> dict:
    limit_days = clamp_cleanup_days(days if days is not None else cfg.cleanup_days)
    if not cfg.enabled or limit_days <= 0:
        return {"ok": True, "deleted": 0, "bytes": 0, "paths": [], "dry_run": dry_run}
    if trash and not dry_run and sys.platform not in ("darwin", "win32"):
        raise OSSError("oss_trash_unsupported", "System Trash is unavailable")
    cutoff = time.time() - limit_days * 86400
    client = ObjectStorageClient(cfg)
    prefix = source_prefix(cfg)
    lock = blurt_home() / ".oss-state.lock"
    with file_lock(lock):
        paths = list(_load_state(cfg)["files"])
    deleted_paths = []
    freed_bytes = 0
    errors = []
    stores = dict(_all_project_stores())
    for receipt_id in paths:
        p = Path(receipt_id)
        if not p.is_absolute():
            if len(p.parts) < 3 or p.parts[0] != "projects" or p.parts[1] not in stores or ".." in p.parts:
                continue
            p = stores[p.parts[1]].joinpath(*p.parts[2:])
        try:
            if not _is_cleanup_eligible(p):
                continue
            logical = remote_key_for_path(p, prefix)
            with _path_lock(logical.removeprefix(prefix + "/")):
                cfg.check_active()
                if _receipt_id(p, logical, prefix) != receipt_id:
                    continue
                entry = _entry(cfg, receipt_id)
                stat = p.stat()
                if stat.st_mtime > cutoff or entry.get("logical") != logical or not entry.get("etag"):
                    continue
                if (entry.get("mtime_ns") != stat.st_mtime_ns or entry.get("size") != stat.st_size
                        or entry.get("sha256") != _file_digest(p)):
                    if not dry_run:
                        _record(cfg, receipt_id, {**entry, "etag": ""})
                    continue
                if not client.matches(entry):
                    # The next incremental sync must repair a missing or replaced object.
                    _record(cfg, receipt_id, {**entry, "etag": "", "error": "oss_archive_changed"})
                    raise OSSError("oss_archive_changed", f"Cloud copy changed: {p}")
                cfg.check_active()
                current = p.stat()
                if not _is_cleanup_eligible(p) or not _same_file_version(stat, current):
                    continue
                if not dry_run:
                    if trash:
                        _move_to_trash(p)
                    else:
                        p.unlink()
                deleted_paths.append(str(p))
                freed_bytes += stat.st_size
        except (OSSError, OSError, subprocess.SubprocessError) as e:
            if isinstance(e, OSSError) and e.code == "oss_paused":
                raise
            errors.append((getattr(e, "code", "oss_cleanup_failed"), str(e)))
    if not dry_run:
        with file_lock(lock):
            cfg.check_active()
            state = _load_state(cfg)
            state.update(last_cleanup=now_iso(), cleanup_error=next((code for code, _ in errors if code != "oss_archive_changed"), None))
            save_json(_state_file(), state)
    return {"ok": not errors, "code": errors[0][0] if errors else None, "error": "; ".join(e for _, e in errors[:3]) or None,
            "deleted": len(deleted_paths), "bytes": freed_bytes, "paths": deleted_paths, "dry_run": dry_run}


def _classify_team_category(path: Path, subpath: str) -> str:
    low = subpath.lower()
    ext = path.suffix.lower()
    if "dictation" in low and ext in (".wav", ".m4a", ".mp3"):
        return "asr_audio"
    if ext in (".mp4", ".mov", ".webm", ".mkv"):
        return "recording"
    if ext in (".wav", ".m4a", ".mp3", ".ogg", ".opus"):
        return "voice_memo"
    if ext in (".png", ".jpg", ".jpeg", ".webp", ".heic"):
        if "items/" in low:
            return "item_media"
        return "screenshot"
    return "item_media"


def _team_oss_cfg(server_url: str, user_prefix: str = "") -> OSSConfig:
    oss_raw = (global_config().get("storage") or {}).get("oss") or {}
    return OSSConfig(
        enabled=True,
        preset="team-presigned",
        region="team",
        endpoint=server_url.rstrip("/"),
        bucket="team-oss",
        prefix=user_prefix or "team",
        path_style=False,
        link_ttl_minutes=DEFAULT_LINK_TTL_MINUTES,
        cleanup_days=clamp_cleanup_days(oss_raw.get("cleanup_days")),
        archive_original_video=bool(oss_raw.get("archive_original_video", True)),
    )


def _team_ledger_path() -> Path:
    return blurt_home() / "team-sync.json"


def _team_uploaded_file_id(sha256: str) -> str | None:
    if not sha256:
        return None
    try:
        data = load_json(_team_ledger_path(), {}) or {}
        uploaded = data.get("uploadedFiles")
        if isinstance(uploaded, dict):
            fid = uploaded.get(sha256)
            if isinstance(fid, str) and fid.strip():
                return fid.strip()
    except (OSError, ValueError):
        pass
    return None


def _record_team_uploaded_file(sha256: str, file_id: str) -> None:
    if not sha256 or not file_id:
        return
    lp = _team_ledger_path()
    if not lp.is_file():
        return
    try:
        with file_lock(blurt_home() / ".team-sync.lock"):
            data = load_json(lp, {}) or {}
            if not isinstance(data, dict):
                return
            uploaded = data.get("uploadedFiles")
            if not isinstance(uploaded, dict):
                uploaded = {}
                data["uploadedFiles"] = uploaded
            if uploaded.get(sha256) != file_id:
                uploaded[sha256] = file_id
                save_json(lp, data)
    except (OSError, ValueError):
        pass


def session_video_file_id(session_dir: Path) -> str | None:
    """Return the committed Team Cloud `file_id` for `<session_dir>/recording.mp4`, if archived."""
    try:
        video = real(Path(session_dir) / "recording.mp4")
        raw = load_json(_state_file(), {}) or {}
        if not isinstance(raw, dict):
            return None
        candidates = [raw.get("files")]
        other = raw.get("other_targets")
        if isinstance(other, dict):
            for v in other.values():
                if isinstance(v, dict):
                    candidates.append(v.get("files") if isinstance(v.get("files"), dict) else v)
        video_str = str(video)
        suffix = f"/sessions/{video.parent.name}/recording.mp4"
        for table in candidates:
            if not isinstance(table, dict):
                continue
            direct = table.get(video_str)
            if isinstance(direct, dict) and direct.get("file_id"):
                return str(direct["file_id"])
            for rid, entry in table.items():
                if not isinstance(entry, dict) or not entry.get("file_id"):
                    continue
                logical = str(entry.get("logical") or "")
                rid_norm = rid.replace("\\", "/")
                logical_norm = logical.replace("\\", "/")
                if rid == video_str or rid_norm.endswith(suffix) or logical_norm.endswith(suffix):
                    return str(entry["file_id"])
    except (OSError, ValueError):
        pass
    return None


def sync_team_files(server_url: str, access_token: str, *, full: bool = False,
                    only_paths: list[Path] | None = None, user_prefix: str = "") -> dict:
    """Sync local Blurt media to Alibaba Cloud OSS via Team Server presigned direct upload URLs."""
    import team_client  # noqa: PLC0415

    client = team_client.TeamClient(server_url, access_token, timeout=120.0)
    cfg = _team_oss_cfg(server_url, user_prefix=user_prefix)
    candidates = collect_sync_files(only_paths=only_paths, archive_original_video=cfg.archive_original_video)
    prefix = source_prefix(cfg)
    lock = blurt_home() / ".oss-state.lock"

    def _check_file_still_wanted(path: Path) -> None:
        if path.name in ORIGINAL_VIDEO_NAMES:
            if not _archive_original_video_setting():
                raise OSSError("oss_skipped", "Original video archiving disabled")
            if _session_all_items_discarded(path.parent):
                raise OSSError("oss_skipped", "All items in session discarded")

    def sync_one(candidate):
        path, subpath = candidate
        with _path_lock(subpath):
            if not path.is_file():
                return {}, False
            _check_file_still_wanted(path)
            logical = remote_key_for_path(path, prefix)
            receipt_id = _receipt_id(path, logical, prefix)
            entry = _entry(cfg, receipt_id)
            before = path.stat()
            digest = _file_digest(path)
            if (not full and entry.get("logical") == logical and entry.get("file_id")
                    and before.st_size == entry.get("size") and before.st_mtime_ns == entry.get("mtime_ns")
                    and digest == entry.get("sha256")
                    and _same_file_version(before, path.stat())):
                _record_team_uploaded_file(digest, str(entry["file_id"]))
                return entry, False
            # Unified media ledger: reuse committed file_id from team-sync.json if identical bytes already exist.
            cached_fid = None if full else _team_uploaded_file_id(digest)
            if cached_fid:
                new_entry = {
                    "logical": logical,
                    "key": entry.get("key") or logical,
                    "file_id": cached_fid,
                    "sha256": digest,
                    "size": before.st_size,
                    "mtime_ns": before.st_mtime_ns,
                    "etag": entry.get("etag") or digest[:32],
                    "synced_at": now_iso(),
                }
                _record(cfg, receipt_id, new_entry)
                return new_entry, False
            cat = _classify_team_category(path, subpath)
            res = client.upload_file_direct(
                path,
                category=cat,
                local_meta={"subpath": subpath, "mtime_ns": before.st_mtime_ns},
                progress_cb=_progress,
                check_active=lambda: _check_file_still_wanted(path),
            )
            after = path.stat()
            if not _same_file_version(before, after):
                raise OSSError("oss_upload_failed", f"File changed during upload: {path}")
            new_entry = {
                "logical": logical,
                "key": res["object_key"],
                "file_id": res["file_id"],
                "sha256": res["sha256"],
                "size": before.st_size,
                "mtime_ns": before.st_mtime_ns,
                "etag": res.get("etag") or res["sha256"][:32],
                "synced_at": now_iso(),
            }
            _record(cfg, receipt_id, new_entry)
            _record_team_uploaded_file(res["sha256"], res["file_id"])
            return new_entry, True

    uploaded = skipped = uploaded_bytes = 0
    errors = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=MAX_SYNC_WORKERS) as pool:
        futures = {pool.submit(sync_one, candidate): candidate[0] for candidate in candidates}
        for future in concurrent.futures.as_completed(futures):
            try:
                entry, changed = future.result()
                _progress()
                if changed:
                    uploaded += 1
                    uploaded_bytes += int(entry.get("size") or 0)
                else:
                    skipped += 1
            except OSSError as e:
                if e.code == "oss_skipped":
                    skipped += 1
                else:
                    errors.append((e.code, f"{futures[future].name}: {e}"))
            except Exception as e:  # noqa: BLE001
                errors.append((getattr(e, "code", "oss_upload_failed"), f"{futures[future].name}: {e}"))

    synced_at = now_iso()
    with file_lock(lock):
        state = _load_state(cfg)
        state.update(last_sync=synced_at, last_error=errors[0][0] if errors else None)
        save_json(_state_file(), state)
    return {
        "ok": not errors,
        "code": errors[0][0] if errors else None,
        "error": "; ".join(e for _, e in errors[:3]) or None,
        "mode": "team-presigned",
        "uploaded": uploaded,
        "skipped": skipped,
        "failed": len(errors),
        "bytes": uploaded_bytes,
        "synced_files": sum(bool(e.get("file_id") or e.get("etag")) for e in state["files"].values()),
        "synced_at": synced_at,
    }


def cleanup_team_synced(server_url: str, access_token: str, *, days: int | None = None,
                        dry_run: bool = False, trash: bool = False, user_prefix: str = "") -> dict:
    """Safely clean up local media older than `days` after confirming committed `file_id` receipts with Team Server."""
    import team_client  # noqa: PLC0415

    cfg = _team_oss_cfg(server_url, user_prefix=user_prefix)
    limit_days = clamp_cleanup_days(days if days is not None else cfg.cleanup_days)
    if limit_days <= 0:
        return {"ok": True, "deleted": 0, "bytes": 0, "paths": [], "dry_run": dry_run}
    if trash and not dry_run and sys.platform not in ("darwin", "win32"):
        raise OSSError("oss_trash_unsupported", "System Trash is unavailable")
    cutoff = time.time() - limit_days * 86400
    client = team_client.TeamClient(server_url, access_token, timeout=30.0)
    prefix = source_prefix(cfg)
    lock = blurt_home() / ".oss-state.lock"
    with file_lock(lock):
        paths = list(_load_state(cfg)["files"])
    deleted_paths: list[str] = []
    freed_bytes = 0
    errors: list[tuple[str, str]] = []
    stores = dict(_all_project_stores())
    for receipt_id in paths:
        p = Path(receipt_id)
        if not p.is_absolute():
            if len(p.parts) < 3 or p.parts[0] != "projects" or p.parts[1] not in stores or ".." in p.parts:
                continue
            p = stores[p.parts[1]].joinpath(*p.parts[2:])
        try:
            if not _is_cleanup_eligible(p):
                continue
            logical = remote_key_for_path(p, prefix)
            with _path_lock(logical.removeprefix(prefix + "/")):
                entry = _entry(cfg, receipt_id)
                fid = str(entry.get("file_id") or "").strip()
                stat = p.stat()
                if not fid or stat.st_mtime > cutoff or entry.get("logical") != logical:
                    continue
                if (entry.get("mtime_ns") != stat.st_mtime_ns or entry.get("size") != stat.st_size
                        or entry.get("sha256") != _file_digest(p)):
                    if not dry_run:
                        _record(cfg, receipt_id, {**entry, "etag": "", "file_id": ""})
                    continue
                try:
                    client.presign_download(fid)
                except team_client.TeamError:
                    _record(cfg, receipt_id, {**entry, "etag": "", "file_id": "", "error": "oss_archive_changed"})
                    raise OSSError("oss_archive_changed", f"Cloud copy missing: {p}") from None
                current = p.stat()
                if not _is_cleanup_eligible(p) or not _same_file_version(stat, current):
                    continue
                if not dry_run:
                    if trash:
                        _move_to_trash(p)
                    else:
                        p.unlink()
                deleted_paths.append(str(p))
                freed_bytes += stat.st_size
        except (OSSError, OSError, subprocess.SubprocessError) as e:
            errors.append((getattr(e, "code", "oss_cleanup_failed"), str(e)))
    if not dry_run:
        with file_lock(lock):
            state = _load_state(cfg)
            state.update(last_cleanup=now_iso(), cleanup_error=next((code for code, _ in errors if code != "oss_archive_changed"), None))
            save_json(_state_file(), state)
    return {"ok": not errors, "code": errors[0][0] if errors else None, "error": "; ".join(e for _, e in errors[:3]) or None,
            "deleted": len(deleted_paths), "bytes": freed_bytes, "paths": deleted_paths, "dry_run": dry_run}


def status_summary() -> dict:
    cfg = load_oss_config()
    if cfg.bucket and cfg.endpoint:
        st = _load_state(cfg)
    else:
        raw_state = load_json(_state_file(), None)
        target_raw = raw_state.get("target") if isinstance(raw_state, dict) else None
        team_target: tuple[str, str] | None = None
        if isinstance(target_raw, dict) and target_raw.get("preset") == "team-presigned":
            team_target = (str(target_raw.get("endpoint") or ""), str(target_raw.get("prefix") or ""))
        elif isinstance(target_raw, str):
            try:
                parsed = json.loads(target_raw)
                if isinstance(parsed, list) and len(parsed) >= 4 and parsed[0] == "team-presigned":
                    team_target = (str(parsed[1] or ""), str(parsed[3] or ""))
            except ValueError:
                pass
        if team_target is not None:
            cfg = _team_oss_cfg(team_target[0], user_prefix=team_target[1])
            st = _load_state(cfg)
        else:
            st = _load_state(None)
    files_map = {p: e for p, e in st["files"].items() if isinstance(e, dict) and (e.get("etag") or e.get("file_id"))}
    total_bytes = sum(int(v.get("size") or 0) for v in files_map.values() if isinstance(v, dict))
    error_code = (st.get("cleanup_error") or st.get("last_error")
                  or next((e["error"] for e in st["files"].values() if e.get("error")), None))
    if error_code and not re.fullmatch(r"oss_[a-z_]+", str(error_code)):
        error_code = "oss_upload_failed"  # pre-code ledgers stored filenames and server messages
    return {
        "ok": True,
        "has_archives": st["has_archives"] or any(_archive_history(t)
                                                   for t in st.get("other_targets", {}).values()),
        "enabled": cfg.enabled,
        "preset": cfg.preset,
        "region": cfg.effective_region,
        "endpoint": cfg.endpoint,
        "bucket": cfg.bucket,
        "prefix": cfg.normalized_prefix,
        "path_style": cfg.path_style,
        "link_ttl_minutes": cfg.link_ttl_minutes,
        "cleanup_days": cfg.cleanup_days,
        "synced_files": len(files_map),
        "synced_bytes": total_bytes,
        "last_sync": st.get("last_sync"),
        "last_cleanup": st.get("last_cleanup"),
        "last_error": error_code,
    }


# ------------------------------------------------------------------ CLI
def _read_stdin_json() -> dict:
    raw = read_stdin_utf8().strip()
    if not raw:
        return {}
    try:
        v = json.loads(raw)
        return v if isinstance(v, dict) else {}
    except ValueError as e:
        raise OSSError("bad_args", f"invalid stdin JSON: {e}") from None


def _emit(obj: dict) -> None:
    print(json.dumps(obj, ensure_ascii=False), flush=True)


def _fail(code: str, msg: str, exit_code: int = 1) -> None:
    _emit({"ok": False, "code": code, "error": msg})
    print(f"ERROR: {msg}", file=sys.stderr, flush=True)
    sys.exit(exit_code)


class _Parser(argparse.ArgumentParser):
    def error(self, message):
        _fail("bad_args", message)


def main(argv: list[str] | None = None) -> None:
    p = _Parser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True, parser_class=_Parser)

    s = sub.add_parser("test")
    s.add_argument("--stdin", action="store_true")

    s = sub.add_parser("sync")
    s.add_argument("--full", action="store_true")
    s.add_argument("--path", nargs="*", default=None)
    s.add_argument("--stdin", action="store_true")
    s.add_argument("--team-stdin", action="store_true")

    sub.add_parser("status")

    s = sub.add_parser("cleanup")
    s.add_argument("--stdin", action="store_true")
    s.add_argument("--team-stdin", action="store_true")
    s.add_argument("--days", type=int, default=None)
    s.add_argument("--dry-run", action="store_true")
    s.add_argument("--trash", action="store_true")

    s = sub.add_parser("presign")
    s.add_argument("--file", required=True)
    s.add_argument("--ttl", type=int, default=None)
    s.add_argument("--stdin", action="store_true")
    s.add_argument("--team-stdin", action="store_true")

    args = p.parse_args(argv)
    try:
        if getattr(args, "team_stdin", False):
            team_in = _read_stdin_json()
            server_url = str(
                team_in.get("server_url")
                or os.environ.get("YAPPER_TEAM_SERVER_URL")
                or os.environ.get("BLURT_TEAM_SERVER_URL")
                or ""
            ).strip()
            access_token = str(
                team_in.get("access_token")
                or os.environ.get("YAPPER_TEAM_TOKEN")
                or os.environ.get("BLURT_TEAM_TOKEN")
                or ""
            ).strip()
            user_prefix = str(team_in.get("user_prefix") or "").strip()
            if not server_url or not access_token:
                raise OSSError("auth", "team_stdin requires server_url and access_token")
            if args.cmd == "sync":
                only = [Path(x) for x in args.path] if args.path else None
                res = sync_team_files(server_url, access_token, full=args.full, only_paths=only, user_prefix=user_prefix)
                _emit(res)
                if not res.get("ok"):
                    sys.exit(1)
                return
            if args.cmd == "cleanup":
                res = cleanup_team_synced(server_url, access_token, days=args.days, dry_run=args.dry_run,
                                          trash=args.trash, user_prefix=user_prefix)
                _emit(res)
                if not res.get("ok"):
                    sys.exit(1)
                return
            if args.cmd == "presign":
                import team_client  # noqa: PLC0415
                fp = real(Path(args.file))
                sync_res = sync_team_files(server_url, access_token, only_paths=[fp], user_prefix=user_prefix)
                if not sync_res.get("ok"):
                    raise OSSError(sync_res.get("code") or "oss_upload_failed", sync_res.get("error") or "upload failed")
                cfg_team = _team_oss_cfg(server_url, user_prefix=user_prefix)
                prefix = source_prefix(cfg_team)
                logical = remote_key_for_path(fp, prefix)
                entry = _entry(cfg_team, _receipt_id(fp, logical, prefix))
                fid = entry.get("file_id")
                if not fid:
                    raise OSSError("oss_upload_failed", "missing file_id receipt after team sync")
                dl = team_client.TeamClient(server_url, access_token).presign_download(fid)
                _emit({"ok": True, "url": dl["download_url"], "file_id": fid, "expires_in_seconds": dl.get("expires_in_seconds")})
                return
        override = _read_stdin_json() if getattr(args, "stdin", False) else None
        if args.cmd == "status":
            _emit(status_summary())
            return
        cfg = load_oss_config(override)
        if args.cmd == "test":
            ms, removed = ObjectStorageClient(cfg, timeout=20.0).test_connection()
            _emit({"ok": True, "ms": ms, "probe_removed": removed, "region": cfg.effective_region, "bucket": cfg.bucket})
        elif args.cmd == "sync":
            only = [Path(x) for x in args.path] if args.path else None
            res = sync_files(cfg, full=args.full, only_paths=only)
            _emit(res)
            if not res.get("ok"):
                sys.exit(1)
        elif args.cmd == "cleanup":
            result = cleanup_synced(cfg, days=args.days, dry_run=args.dry_run, trash=args.trash)
            _emit(result)
            if not result["ok"]:
                sys.exit(1)
        elif args.cmd == "presign":
            fp = Path(args.file)
            client = ObjectStorageClient(cfg)
            keys = ensure_archived(client, [fp])
            ttl = clamp_ttl_minutes(args.ttl if args.ttl is not None else cfg.link_ttl_minutes)
            _emit({"ok": True, "url": client.presign_get(keys[real(fp)], ttl * 60), "ttl_minutes": ttl})
    except OSSError as e:
        _fail(e.code, str(e))


if __name__ == "__main__":
    main()
