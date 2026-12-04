# /// script
# requires-python = ">=3.10"
# ///
"""Read the speech and AI models assigned to the signed-in Yapper account.

Run setup.py status to see the active models or setup.py recommend to check whether
anything needs setting up. Yapper uses the team's settings for all four jobs.
Both commands require the desktop app. Older clients can also accept setup changes.
"""
from __future__ import annotations

import argparse
import getpass
import hashlib
import json
import os
import socket
import sys
import time
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
PROTOCOL = 1
MAX_SOCKET_PATH = 103

# Where each curated service's key is made — the app's own list (BlurtCore CloudServices.swift `keyPage`; a test keeps
# the two the same). Checked 2026-10-31: both Model Studio consoles answer, Volcengine's sends you to sign in and back.
KEY_PAGES = {
    "deepseek": {"any": "https://platform.deepseek.com/api_keys"},
    "dashscope": {"china": "https://bailian.console.aliyun.com/?tab=model#/api-key",
                  "global": "https://modelstudio.console.alibabacloud.com/?tab=model#/api-key"},
    "volcengine-speech": {"china": "https://console.volcengine.com/speech/app"},
}
PROVIDER_NAMES = {"deepseek": "DeepSeek", "dashscope": "Alibaba Cloud Model Studio (阿里云百炼)",
                  "volcengine-speech": "Volcengine Speech (火山引擎豆包语音)"}
TEXT_JOBS = ("polish", "translate", "vision")
# the Mac's (MLX) and Windows / Linux's (the CPU builds the desktop app downloads)
LOCAL_RECOGNIZERS = ("qwen3-asr-0.6b-mlx", "fun-asr-nano-mlx", "qwen3-asr-1.7b-mlx", "fun-asr-nano-onnx", "sensevoice-small")
CLOUD_RECOGNIZERS = {"qwen3-asr-flash": "dashscope", "volcengine-seedasr": "volcengine-speech"}
DICTATION_CHOICES = ("apple-speech", *LOCAL_RECOGNIZERS, "cloud-polish", *CLOUD_RECOGNIZERS)

OPEN_APP = "open -a Yapper" if sys.platform == "darwin" else "start Yapper (Start menu)" if os.name == "nt" else "start Yapper"
NOT_RUNNING = {"ok": False, "code": "app_not_running",
               "error": f"Yapper isn't running. Open it ({OPEN_APP}), then run this again.", "fix": OPEN_APP}


SANDBOXED = ("this command's sandbox blocks the connection to Yapper; run setup.py outside the sandbox (ask the user "
             "to approve it)")


class SetupError(Exception):
    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code

    def json(self) -> dict:
        return {"ok": False, "code": self.code, "error": str(self)}


# ------------------------------------------------------------------ the socket
def home() -> Path:
    try:
        from _common import blurt_home  # noqa: PLC0415  (BLURT_HOME, else the folder chosen in the app)
    except ImportError:
        return Path(os.environ.get("BLURT_HOME") or Path.home() / ".blurt")
    return blurt_home()


def socket_path(h: Path | None = None, uid: int | None = None) -> str:
    """$BLURT_HOME/run/control.sock, or — when that is longer than a socket address holds — /tmp/blurt-<uid>/<12 hex of
    sha256(home)>.sock (the app's rule: BlurtCore AgentSetup.socketPath)."""
    h = h or home()
    p = str(h / "run" / "control.sock")
    if len(p.encode()) <= MAX_SOCKET_PATH:
        return p
    uid = os.getuid() if uid is None else uid
    return f"/tmp/blurt-{uid}/{hashlib.sha256(str(h).encode()).hexdigest()[:12]}.sock"


def run_file(h: Path | None = None) -> Path:
    """Windows / Linux: where the app says its endpoint is — {pid, port, token, protocol} (the warm servers' pattern)."""
    return (h or home()) / "run" / "control.json"


def _connect(timeout: float) -> tuple[socket.socket, str | None]:
    """A connected socket to the running app, and the secret every request carries on Windows / Linux."""
    path = socket_path()
    rf = run_file()
    use_tcp = os.name == "nt" or (not os.path.exists(path) and rf.exists())
    if use_tcp:
        try:
            o = json.loads(rf.read_text(encoding="utf-8"))
            port, secret = int(o["port"]), str(o["token"])
        except (OSError, ValueError, KeyError, TypeError):
            raise SetupError("app_not_running", NOT_RUNNING["error"]) from None
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        s.settimeout(timeout)
        try:
            s.connect(("127.0.0.1", port))
        except (ConnectionRefusedError, socket.timeout, OSError) as e:
            s.close()
            if isinstance(e, PermissionError):
                raise SetupError("sandboxed", SANDBOXED) from None
            raise SetupError("app_not_running", NOT_RUNNING["error"]) from None
        return s, secret
    if not os.path.exists(path):
        raise SetupError("app_not_running", NOT_RUNNING["error"])
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(timeout)
    try:
        s.connect(path)
    except (ConnectionRefusedError, FileNotFoundError):
        s.close()
        raise SetupError("app_not_running", NOT_RUNNING["error"]) from None
    except PermissionError:
        # the socket is there but this process may not connect: an agent's sandbox (Codex's seatbelt) — not "Blurt
        # isn't running", which sent agents to open an app that was open
        s.close()
        raise SetupError("sandboxed", SANDBOXED) from None
    except OSError as e:
        s.close()
        raise SetupError("app_not_running", f"couldn't talk to Yapper: {e.strerror or e}") from None
    return s, None


def call(req: dict, timeout: float = 30) -> dict:
    """One request to the running app → its answer. Raises SetupError("app_not_running") when nothing listens."""
    s, secret = _connect(timeout)
    if secret:
        req = {**req, "auth": secret}
    try:
        s.sendall(json.dumps(req, ensure_ascii=False).encode() + b"\n")
        buf = b""
        while b"\n" not in buf:
            chunk = s.recv(65536)
            if not chunk:
                break
            buf += chunk
    except socket.timeout:
        raise SetupError("timeout", f"Yapper didn't answer within {int(timeout)} s") from None
    except OSError as e:
        raise SetupError("app_not_running", f"couldn't talk to Yapper: {e.strerror or e}") from None
    finally:
        s.close()
    line = buf.split(b"\n", 1)[0]
    try:
        out = json.loads(line)
    except ValueError:
        raise SetupError("bad_response", "Yapper's answer wasn't JSON") from None
    if not isinstance(out, dict):
        raise SetupError("bad_response", "Yapper's answer wasn't an object")
    return out


def request(op: str, timeout: float = 30, **fields) -> dict:
    """call() with $BLURT_SETUP_TOKEN as the token when it is set, and no None fields; never raises."""
    req = {"op": op, **{k: v for k, v in fields.items() if v is not None}}
    tok = os.environ.get("BLURT_SETUP_TOKEN")
    if tok:
        req["token"] = tok
    try:
        return call(req, timeout)
    except SetupError as e:
        out = e.json()
        if e.code == "app_not_running":
            out["fix"] = NOT_RUNNING["fix"]
        return out


# ------------------------------------------------------------------ status
def status() -> dict:
    r = request("status", timeout=60)
    if r.get("ok"):
        r["source"] = "app"
    return r


# ------------------------------------------------------------------ recommend
def _base(code: str) -> str:
    return code.lower().replace("_", "-").split("-")[0]


def plan(st: dict, audio: str = "local", text: str = "cloud", budget: str = "paid",
         languages: list[str] | None = None) -> dict:
    """The setup to propose, from `status` and the user's answers (agent-setup.md §3). Pure.

    audio: may the voice leave the Mac (cloud recognition); text: may the text of each dictation go to a cloud model
    (polish, translate, Copy Text from Screen); budget: free = nothing paid. The defaults are the eval's option A
    (dictation-eval-2026-10-31.md §6.3): this Mac's recogniser + DeepSeek V4.1 Flash for polish — as accurate as cloud
    recognition, no audio upload, works offline."""
    if st.get("team_managed"):
        return {"ok": True, "team_managed": True, "source": st.get("source"),
                "dictation": st.get("dictation", {}).get("recognizer"), "jobs": st.get("jobs", {}),
                "connect": [], "use": [], "download": [], "alternatives": [], "notes": [], "steps": []}
    mac = st.get("mac") or {}
    langs = [_base(x) for x in (languages or mac.get("languages") or []) if x]
    chinese = any(x in ("zh", "yue") for x in langs)
    region = "china" if (mac.get("region") == "CN") else "global"
    d = st.get("dictation") or {}
    local = d.get("recommended_local") or "apple-speech"
    installed = {m["id"] for m in d.get("models") or [] if m.get("installed")}
    keyed = {s.get("preset"): s.get("id") for s in st.get("services") or [] if s.get("key")}
    paid = budget != "free"
    text_cloud = paid and text == "cloud"
    audio_cloud = paid and audio == "cloud"
    can_local = local in LOCAL_RECOGNIZERS
    out: dict = {"ok": True, "source": st.get("source"), "answers": {"audio": audio, "text": text, "budget": budget,
                                                                    "languages": langs},
                 "connect": [], "use": [], "download": [], "alternatives": [], "notes": []}

    def connect(preset: str, why: str) -> None:
        if any(c["preset"] == preset for c in out["connect"]):
            return
        r = region if preset == "dashscope" else ("china" if preset == "volcengine-speech" else None)
        pages = KEY_PAGES[preset]
        out["connect"].append({"preset": preset, "name": PROVIDER_NAMES[preset], "region": r,
                               "key_page": pages.get(r or "any") or next(iter(pages.values())),
                               "connected": preset in keyed, "why": why})

    # dictation's recogniser
    dictation = local
    if audio_cloud and not can_local:
        # no local model runs well here (Intel, under 8 GB): the cloud hears it (§6.3 B)
        dictation = "qwen3-asr-flash"
        connect("dashscope", "cloud recognition (Qwen3-ASR Flash): this Mac can't run a local speech model well")
    # the text jobs: one service for all three — the one connected already, else Model Studio when it hears speech
    # here too (one key, first-minute-speech.md §4.3), else DeepSeek (the founder's pick: cheap, one key)
    service = None
    if text_cloud:
        if "deepseek" in keyed:
            service = "deepseek"
        elif "dashscope" in keyed or dictation == "qwen3-asr-flash":
            service = "dashscope"
        else:
            service = "deepseek"
        connect(service, "polish, translate and Copy Text from Screen")
        if can_local and dictation == local:
            dictation = "cloud-polish"
    opts = st.get("options") or {}
    for job in TEXT_JOBS:
        if service:
            o = next((x for x in opts.get(job) or [] if x.get("service") == service
                      and (not x.get("regions") or service != "dashscope" or region in x["regions"])), None)
            out["use"].append({"job": job, "option": keyed.get(service, service) + (":" + o["model"] if o else ""),
                               "name": o.get("name") if o else None})
        else:
            out["use"].append({"job": job, "option": "local"})
    out["use"].insert(0, {"job": "dictation", "option": dictation})
    # what has to come down first: the local recogniser (cloud polish sits on it)
    if can_local and dictation in (local, "cloud-polish") and local not in installed:
        size = next((m.get("size_mb") for m in d.get("models") or [] if m.get("id") == local), None)
        out["download"].append({"model": local, "size_mb": size})
    # worth mentioning, never the default
    if audio_cloud and can_local:
        out["alternatives"].append({"dictation": "qwen3-asr-flash", "connect": "dashscope",
                                    "why": "cloud recognition: as accurate as the default, the voice goes to Alibaba "
                                           "Cloud, ~¥0.8 / $0.11 an hour of speech"})
    if audio_cloud and chinese:
        out["alternatives"].append({"dictation": "volcengine-seedasr", "connect": "volcengine-speech",
                                    "why": "Volcengine Seed-ASR 2.0, streamed while you speak: ~0.5 s after you stop "
                                           "even on long takes; mainland China accounts (real-name verification); "
                                           "~¥1 an hour; names are weaker, cloud polish fixes most"})
    if not paid:
        out["notes"].append("free: everything stays on this Mac; nothing to connect")
    if langs and not chinese:
        own = langs[0]
        if own == "ja":
            out["notes"].append("Japanese isn't rated (its test set mixes kanji and kana spellings); macOS Speech was the "
                                "best local engine measured on Japanese")
        elif own in ("en", "de"):
            out["notes"].append(f"measured on {own} public speech too: status → dictation.choices[].levels.{own}")
        else:
            out["notes"].append(f"{own} wasn't measured; the levels are from Chinese + English speech")
    out["steps"] = _steps(out)
    return out


def _steps(p: dict) -> list[str]:
    """The plan as the commands to run, in order."""
    s = [f"setup.py connect {c['preset']}" + (f" --region {c['region']}" if c["preset"] == "dashscope" else "")
         for c in p["connect"] if not c["connected"]]
    s += [f"setup.py download {d['model']} --wait" for d in p["download"]]
    s += [f"setup.py use {u['job']} {u['option']}" for u in p["use"]]
    s.append("setup.py verify")
    return s


def recommend(audio: str = "local", text: str = "cloud", budget: str = "paid", languages: list[str] | None = None,
              st: dict | None = None) -> dict:
    st = st or status()
    if not st.get("ok"):
        return st
    return plan(st, audio, text, budget, languages)


# ------------------------------------------------------------------ changes
def connect(preset: str, secret: dict | None = None, region: str | None = None) -> dict:
    """secret: {"key": …} or, for Volcengine Speech, {"app_id": …, "access_token": …}. Sent to the app once."""
    current = status()
    if not current.get("ok"):
        return current
    if current.get("team_managed"):
        return {"ok": False, "code": "team_managed", "error": "Models and speech are managed by your team"}
    if secret is None:
        secret = _read_secret(preset)
    fields = {k: secret[k].strip() for k in ("key", "app_id", "access_token")
              if isinstance(secret.get(k), str) and secret[k].strip()}
    if not fields:
        return SetupError("no_key", "no key given: copy it, then pipe it in (pbpaste | setup.py connect …)").json()
    return request("connect", timeout=90, preset=preset, region=region, **fields)


def test(service: str) -> dict:
    return request("test", timeout=90, service=service)


def use(job: str, option: str, custom: bool = False) -> dict:
    return request("use", timeout=90, job=job, option=option, custom=bool(custom))


def download(model: str = "recommended", wait: bool = False, limit: float = 3600, every: float = 3) -> dict:
    r = request("download", timeout=120, model=model)
    if not r.get("ok") or not wait or not r.get("started"):
        return r
    want = set(r["started"])
    t0 = time.time()
    while time.time() - t0 < limit:
        time.sleep(every)
        st = request("status", timeout=60)
        if not st.get("ok"):
            return st
        if want & set(st.get("download_failed") or []):
            return {"ok": False, "code": "download_failed", "error": "the download stopped with an error; "
                    "Settings → Models shows why", "models": sorted(want)}
        if not want & {d["id"] for d in st.get("downloads") or []}:
            return {"ok": True, "installed": sorted(want), "seconds": int(time.time() - t0)}
    return {"ok": False, "code": "timeout", "error": "still downloading; run status to follow it", "models": sorted(want)}


def verify(language: str | None = None) -> dict:
    return request("verify", timeout=180, language=language)


# ------------------------------------------------------------------ CLI
def _read_secret(preset: str) -> dict:
    """The key from stdin (a pipe: the whole of it, or a JSON object), or typed without echo at a terminal."""
    pair = preset == "volcengine-speech"
    if sys.stdin.isatty():
        if pair:
            return {"app_id": input("App ID: ").strip(), "access_token": getpass.getpass("Access Token: ").strip()}
        return {"key": getpass.getpass("API key: ").strip()}
    buf = getattr(sys.stdin, "buffer", None)
    raw = (buf.read().decode("utf-8-sig", errors="replace") if buf is not None else sys.stdin.read().lstrip("\ufeff")).strip()
    if raw.startswith("{"):
        try:
            o = json.loads(raw)
        except ValueError:
            raise SetupError("bad_request", "stdin looked like JSON but isn't") from None
        if not isinstance(o, dict):
            raise SetupError("bad_request", "stdin must be a JSON object")
        return {k: str(v) for k, v in o.items() if k in ("key", "app_id", "access_token") and v is not None}
    if pair:
        raise SetupError("bad_request", 'Volcengine Speech takes {"app_id": …, "access_token": …} on stdin')
    return {"key": raw}


def emit(o: dict) -> None:
    sys.stdout.write(json.dumps(o, ensure_ascii=False) + "\n")
    sys.stdout.flush()


class _Parser(argparse.ArgumentParser):
    """Usage errors as one JSON line, without repeating what was typed (a key pasted as an argument stays unsaid)."""

    def error(self, message):
        # "argument cmd: invalid choice: 'hello'…" read as "argument cmd": say what was wrong, never what was typed
        said = ("unrecognized arguments" if "unrecognized arguments" in message
                else "unknown " + {"cmd": "command"}.get(*[message.split(":", 1)[0].removeprefix("argument ")] * 2)
                if "invalid choice" in message else message)
        emit({"ok": False, "code": "bad_args", "error": f"{said} (see setup.py --help; a key goes on stdin, never as an "
                                                         "argument)"})
        sys.exit(2)


def main(argv: list[str] | None = None) -> int:
    ap = _Parser(prog="setup.py", description=__doc__.split("\n\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True, parser_class=_Parser)
    sub.add_parser("status")
    r = sub.add_parser("recommend")
    r.add_argument("--audio", choices=("local", "cloud"), default="local")
    r.add_argument("--text", choices=("local", "cloud"), default="cloud")
    r.add_argument("--budget", choices=("free", "paid"), default="paid")
    r.add_argument("--languages")
    c = sub.add_parser("connect")
    c.add_argument("preset")
    c.add_argument("--region", choices=("china", "global"))
    t = sub.add_parser("test")
    t.add_argument("service")
    u = sub.add_parser("use")
    u.add_argument("job", choices=("polish", "translate", "vision", "dictation"))
    u.add_argument("option")
    u.add_argument("--custom", action="store_true")
    d = sub.add_parser("download")
    d.add_argument("model", nargs="?", default="recommended")
    d.add_argument("--wait", action="store_true")
    v = sub.add_parser("verify")
    v.add_argument("--language")
    a = ap.parse_args(argv)
    try:
        if a.cmd == "status":
            out = status()
        elif a.cmd == "recommend":
            langs = [x.strip() for x in a.languages.split(",") if x.strip()] if a.languages else None
            out = recommend(a.audio, a.text, a.budget, langs)
        elif a.cmd == "connect":
            out = connect(a.preset, region=a.region)
        elif a.cmd == "test":
            out = test(a.service)
        elif a.cmd == "use":
            out = use(a.job, a.option, a.custom)
        elif a.cmd == "download":
            out = download(a.model, a.wait)
        else:
            out = verify(a.language)
    except SetupError as e:
        out = e.json()
    except KeyboardInterrupt:
        out = {"ok": False, "code": "interrupted", "error": "stopped"}
    emit(out)
    return 0 if out.get("ok") else 1


if __name__ == "__main__":
    sys.exit(main())
