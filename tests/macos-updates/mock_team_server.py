#!/usr/bin/env python3
"""A stand-in team server and OSS for checking the Mac app's Sparkle updates end to end on a Mac (docs/design/updates.md).

  python3 tests/macos-updates/mock_team_server.py --dmg DIR/Yapper-1.3.1-202612020000-arm64.dmg \
      --version 1.3.1 --build 202612020000 --log /tmp/mock-requests.jsonl

Team server (default http://127.0.0.1:8765): the minimum TeamAuthStore needs to sign in (GET /auth/login sends the
browser straight back to the app's callback with a code; POST /api/v1/auth/desktop/exchange returns the refresh token
"rt-test", which the app saves itself) and to restore a session (POST /api/v1/auth/refresh accepts "rt-test";
GET /api/v1/bootstrap), plus the release endpoints the
Mac client uses: the appcast (Bearer required) and the download (ticket required), which redirects to the "OSS" origin
(default http://localhost:8766, another host and port). The OSS stand-in refuses (400) any request with Authorization,
as OSS refuses one signed both by header and by query. Every request's method, path and headers go to --log as JSON lines.
The signature comes from <dmg>.sparkle-sig (build.sh with SPARKLE_ED_KEY_FILE).
"""
import argparse
import hashlib
import hmac
import json
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, quote, urlparse
from xml.sax.saxutils import escape

SECRET = os.urandom(32)
TOKENS: set[str] = set()
LOCK = threading.Lock()


def log(args, origin, handler, status, note=""):
    line = {"t": time.strftime("%H:%M:%S"), "origin": origin, "method": handler.command, "path": handler.path,
            "status": status, "headers": dict(handler.headers.items())}
    if note:
        line["note"] = note
    with LOCK, open(args.log, "a") as f:
        f.write(json.dumps(line) + "\n")


def ticket(file: str, exp: int) -> str:
    mac = hmac.new(SECRET, f"yapper-release-download\n{exp}\n{file}".encode(), hashlib.sha256).hexdigest()
    return f"{exp}.{mac}"


def ticket_ok(file: str, t: str) -> bool:
    try:
        exp = int(t.split(".", 1)[0])
    except ValueError:
        return False
    return exp > time.time() and hmac.compare_digest(t, ticket(file, exp))


def make_team(args):
    dmg = Path(args.dmg)
    sig = Path(str(dmg) + ".sparkle-sig").read_text().strip()

    class Team(BaseHTTPRequestHandler):
        def send(self, status, body=b"", ctype="application/json", headers=None, note=""):
            self.send_response(status)
            self.send_header("Content-Type", ctype)
            for k, v in (headers or {}).items():
                self.send_header(k, v)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            log(args, "team", self, status, note)

        def bearer(self):
            h = self.headers.get("Authorization", "")
            return h[7:] if h.startswith("Bearer ") and h[7:] in TOKENS else None

        def do_POST(self):
            body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
            if self.path == "/api/v1/auth/desktop/exchange":
                if (json.loads(body or b"{}") or {}).get("code") != "c-test":
                    return self.send(400, b'{"error":"invalid code"}')
                tok = f"at-{int(time.time())}-{os.urandom(4).hex()}"
                TOKENS.add(tok)
                tokens = {"access_token": tok, "refresh_token": "rt-test", "expires_in": args.token_seconds}
                return self.send(200, json.dumps({"tokens": tokens}).encode())
            if self.path == "/api/v1/auth/refresh":
                rt = (json.loads(body or b"{}") or {}).get("refresh_token")
                if rt != "rt-test":
                    return self.send(401, b'{"error":"invalid refresh token"}')
                tok = f"at-{int(time.time())}-{os.urandom(4).hex()}"
                TOKENS.add(tok)
                # no new refresh_token: the app keeps the one in the Keychain (no Keychain write in the test)
                return self.send(200, json.dumps({"tokens": {"access_token": tok, "expires_in": args.token_seconds}}).encode())
            self.send(404, b'{"error":"not in the mock"}')

        def do_GET(self):
            u = urlparse(self.path)
            q = parse_qs(u.query)
            if u.path == "/auth/login":
                cb, state = q.get("desktop_callback", [""])[0], q.get("desktop_state", [""])[0]
                if not cb.startswith("http://127.0.0.1:"):
                    return self.send(400, b'{"error":"bad callback"}')
                return self.send(302, headers={"Location": f"{cb}?code=c-test&state={quote(state)}"}, note="sign-in")
            if u.path == "/api/v1/bootstrap":
                if not self.bearer():
                    return self.send(401, b'{"error":"unauthorized"}')
                boot = {"user": {"id": "u-1", "email": "mac-test@example.com", "display_name": "Mac Test", "avatar_url": "",
                                 "role": "member", "status": "active"},
                        "quota": {k: 0 for k in ("token_limit", "token_used", "token_remaining", "asr_seconds_limit",
                                                 "asr_seconds_used", "asr_seconds_remaining")},
                        "models": {"provider": "team", "proxy_base_url": "", "asr_base_url": "",
                                   "defaults": {"asr": "a", "polish": "p", "translate": "t", "vision": "v"}, "available": []},
                        "storage": {"mode": "local", "mandatory": False, "oss_configured": False, "user_prefix": "u-1/"},
                        "mcp": {"endpoint": ""}}
                return self.send(200, json.dumps(boot).encode())
            if u.path == "/api/v1/releases/appcast.xml":
                if not self.bearer():
                    return self.send(401, b'{"error":"unauthorized"}', note="appcast without a valid Bearer")
                channel, arch = q.get("channel", [""])[0], q.get("arch", [""])[0]
                file = dmg.name
                t = ticket(file, int(time.time()) + 7 * 86400)
                url = f"{args.base}/api/v1/releases/download/{channel}/{args.build}/{quote(file)}?t={t}"
                xml = f"""<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle">
<channel><title>Yapper {escape(channel)}</title>
<item><title>Yapper {args.version}</title>
<sparkle:version>{args.build}</sparkle:version><sparkle:shortVersionString>{args.version}</sparkle:shortVersionString>
<sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>
<pubDate>{time.strftime('%a, %d %b %Y %H:%M:%S +0000', time.gmtime())}</pubDate>
<description>Mock release for {escape(arch)}</description>
<enclosure url="{escape(url)}" length="{dmg.stat().st_size}" type="application/octet-stream" sparkle:edSignature="{sig}"/>
</item></channel></rss>"""
                return self.send(200, xml.encode(), "application/xml", note=f"channel={channel} arch={arch}")
            if u.path.startswith("/api/v1/releases/download/"):
                file = u.path.rsplit("/", 1)[-1]
                if not ticket_ok(file, q.get("t", [""])[0]) and not self.bearer():
                    return self.send(401, b'{"error":"no ticket"}')
                exp = int(time.time()) + 600
                oss_sig = hmac.new(SECRET, f"oss\n{exp}\n{file}".encode(), hashlib.sha256).hexdigest()
                return self.send(302, headers={"Location": f"{args.oss}/oss/{quote(file)}?Expires={exp}&Signature={oss_sig}"},
                                 note="redirect to OSS")
            self.send(404, b'{"error":"not in the mock"}')

        def log_message(self, *a):
            pass

    return Team


def make_oss(args):
    dmg = Path(args.dmg)

    class OSS(BaseHTTPRequestHandler):
        def do_GET(self):
            u = urlparse(self.path)
            if self.headers.get("Authorization"):
                body = b"<Error><Code>InvalidArgument</Code><Message>Only one auth mechanism allowed</Message></Error>"
                self.send_response(400)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
                return log(args, "oss", self, 400, "Authorization header present")
            if u.path != f"/oss/{quote(dmg.name)}" or "Signature" not in parse_qs(u.query):
                self.send_response(403)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return log(args, "oss", self, 403)
            data = dmg.read_bytes()
            self.send_response(200)
            self.send_header("Content-Type", "application/x-apple-diskimage")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            log(args, "oss", self, 200)

        def log_message(self, *a):
            pass

    return OSS


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--dmg", required=True)
    ap.add_argument("--version", required=True)
    ap.add_argument("--build", required=True)
    ap.add_argument("--log", default="mock-requests.jsonl")
    ap.add_argument("--team", default="127.0.0.1:8765")
    ap.add_argument("--oss-listen", default="127.0.0.1:8766")
    ap.add_argument("--oss", default="http://localhost:8766", help="the OSS origin the download redirects to")
    ap.add_argument("--token-seconds", type=int, default=900)
    args = ap.parse_args()
    args.base = f"http://{args.team}"
    th, tp = args.team.rsplit(":", 1)
    oh, op = args.oss_listen.rsplit(":", 1)
    oss = ThreadingHTTPServer((oh, int(op)), make_oss(args))
    threading.Thread(target=oss.serve_forever, daemon=True).start()
    print(f"team {args.base}  oss {args.oss}  log {args.log}", flush=True)
    ThreadingHTTPServer((th, int(tp)), make_team(args)).serve_forever()


if __name__ == "__main__":
    main()
