#!/usr/bin/env python3
"""Print every user-facing string this branch adds or changes, and fail on words docs/design/copy.md bans.

    python3 tools/copy-check.py [base]      # defaults to origin/$GITHUB_BASE_REF, origin/dev (on feature branches), or origin/main

Read every printed line in both languages before sending a change (docs/design/copy.md).
"""
import os
import re
import subprocess
import sys
from pathlib import Path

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


def _git_paths(*args: str) -> list[str]:
    output = subprocess.check_output(["git", *args])
    return [os.fsdecode(path) for path in output.split(b"\0") if path]


def _copy_lines(compare: str):
    diff = subprocess.run(["git", "diff", "-U0", compare, "--", *FILES], capture_output=True, text=True, check=True).stdout
    current = None
    for line in diff.splitlines():
        if line.startswith("+++ "):
            current = line[6:]
        elif current and line.startswith("+") and not line.startswith("+++"):
            yield current, line[1:]

    for name in _git_paths("ls-files", "--others", "--exclude-standard", "-z", "--", *FILES):
        print(f"Untracked copy file: {name}")
        path = Path(name)
        if path.is_symlink() or not path.is_file():
            continue
        try:
            content = path.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            print("  Review this file separately (non-UTF-8 content).")
            continue
        if "\0" in content:
            print("  Review this file separately (binary content).")
            continue
        for line in content.splitlines():
            yield name, line


def main() -> None:
    BASE = sys.argv[1] if len(sys.argv) > 1 else _default_base()
    COMPARE = _merge_base(BASE)
    bad, shown = [], 0
    for current, line in _copy_lines(COMPARE):
        text = line.strip()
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
    admin_paths = ["web/apps/admin/src/", ":(exclude)web/apps/admin/src/locales/*.json"]
    admin_changed = set(_git_paths("diff", "--name-only", "--diff-filter=d", "-z", COMPARE, "--", *admin_paths))
    admin_changed.update(_git_paths("ls-files", "--others", "--exclude-standard", "-z", "--", *admin_paths))
    if admin_changed:
        print("Note: Team Web Portal files also changed (" + ", ".join(sorted(admin_changed)) + "); review any inline user-facing strings in both languages.")
    if bad:
        print("\nBanned words:\n" + "\n".join(bad))
        sys.exit(1)


if __name__ == "__main__":
    main()
