#!/usr/bin/env python3
"""Print every user-facing string this branch adds or changes, and fail on words docs/design/copy.md bans.

    python3 tools/copy-check.py [base]      # defaults to origin/$GITHUB_BASE_REF, origin/dev (on feature branches), or origin/main

Read every printed line in both languages before sending a change (docs/design/copy.md).
"""
import os
import re
import subprocess
import sys

FILES = ["*.strings", "*.stringsdict", "*/locales/*.json", "web/packages/i18n/src/common/*.json", "*strings.xml", "*.xcstrings", "README*.md", "site/*.html"]
# words that never belong in Yapper's UI (docs/design/copy.md); matched in added lines only. On the phones 这台 Mac names the Mac
# being shown, so PHONE_OK lifts that one there.
BANNED = ["牵线", "一键", "赋能", "丝滑", "随手", "递给", "就出字", "这台 Mac", "这台Mac",
          "seamless", "supercharge", "unleash", "magic", "go-between", "Go-between",
          "那边", "这边", "那里", "Someone at"]
# product name inside a status or error line: allowed in names like 欢迎使用口喷鸡, so only flagged next to these words
PHONE_OK = {"这台 Mac", "这台Mac"}
PHONE_PATHS = ("apps/ios/", "apps/android/")
PRODUCT_IN_STATUS = re.compile(r"(未经|已被|无法|不能|正在)[^\"<]{0,6}(口喷鸡|Blurt|Yapper)(?! ?技能| MCP| ?Remote| Test|之外)")

def _ref_exists(ref: str) -> bool:
    return subprocess.run(
        ["git", "rev-parse", "--verify", "--quiet", ref],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    ).returncode == 0


def _default_base() -> str:
    gh_base = os.environ.get("GITHUB_BASE_REF")
    if gh_base and _ref_exists(f"origin/{gh_base}"):
        return f"origin/{gh_base}"
    branch = subprocess.run(
        ["git", "rev-parse", "--abbrev-ref", "HEAD"],
        capture_output=True, text=True,
    ).stdout.strip()
    if branch not in ("dev", "main") and _ref_exists("origin/dev"):
        return "origin/dev"
    if _ref_exists("origin/main"):
        return "origin/main"
    if _ref_exists("origin/dev"):
        return "origin/dev"
    return "HEAD"


def _merge_base(base: str) -> str:
    res = subprocess.run(
        ["git", "merge-base", base, "HEAD"],
        capture_output=True, text=True,
    )
    return res.stdout.strip() if res.returncode == 0 and res.stdout.strip() else base


def main() -> None:
    BASE = sys.argv[1] if len(sys.argv) > 1 else _default_base()
    COMPARE = _merge_base(BASE)
    diff = subprocess.run(["git", "diff", "-U0", COMPARE, "--", *FILES], capture_output=True, text=True, check=True).stdout
    current, bad, shown = None, [], 0
    for line in diff.splitlines():
        if line.startswith("+++ "):
            current = line[6:]
            continue
        if not line.startswith("+") or line.startswith("+++"):
            continue
        text = line[1:].strip()
        if not text or text.startswith(("//", "/*", "<!--", "#")):
            continue
        if current and current.endswith("strings.xml") and "<string" not in text:
            continue
        print(f"{current}: {text}")
        shown += 1
        hits = [w for w in BANNED if w in text and not (current.startswith(PHONE_PATHS) and w in PHONE_OK)] + (["product name in status"] if PRODUCT_IN_STATUS.search(text) else [])
        if hits:
            bad.append(f"{current}: {text}  ← {', '.join(hits)}")

    print(f"\n{shown} added or changed lines against {BASE}. Read each one (docs/design/copy.md).")
    admin_changed = [
        p for p in subprocess.run(
            ["git", "diff", "--name-only", COMPARE, "--", "web/apps/admin/src/"],
            capture_output=True, text=True, check=True,
        ).stdout.splitlines() if p
    ]
    if admin_changed:
        print("Note: Team Web Portal files also changed (" + ", ".join(admin_changed) + "); include their user-facing strings in copy-judge review.")
    if bad:
        print("\nBanned words:\n" + "\n".join(bad))
        sys.exit(1)


if __name__ == "__main__":
    main()
