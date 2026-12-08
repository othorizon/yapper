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
PORTAL_CODE_PATHS = [
    "web/apps/admin/src/*.ts",
    "web/apps/admin/src/*.tsx",
    "web/apps/admin/src/**/*.ts",
    "web/apps/admin/src/**/*.tsx",
    ":(exclude)web/apps/admin/src/*.test.ts",
    ":(exclude)web/apps/admin/src/*.test.tsx",
    ":(exclude)web/apps/admin/src/**/*.test.ts",
    ":(exclude)web/apps/admin/src/**/*.test.tsx",
]
# Words banned in Yapper's UI (docs/design/copy.md, GLOSSARY.md _Avoid_, and removed Keychain copy);
# matched in added lines only. On phones 这台 Mac names the Mac being shown, so PHONE_OK lifts it there.
BANNED = [
    "牵线", "一键", "赋能", "丝滑", "随手", "递给", "就出字", "这台 Mac", "这台Mac",
    "seamless", "supercharge", "unleash", "magic", "go-between", "Go-between",
    "那边", "这边", "那里", "Someone at",
    # Written negatives, not spoken ones (docs/design/copy.md)
    "也能连", "都能连", "插着电", "没有发送", "没人及时回应", "先关掉试试",
    # Glossary _Avoid_ terms (GLOSSARY.md)
    "团队日报", "团队全景", "团队项目", "共享项目", "未归纳", "App 黑名单", "不纳入记忆", "不纳入团队动态",
    # Mac secrets moved to owner-only files (0fbbcc26 / 5797ca95)
    "Keychain", "钥匙串",
]
# product name inside a status or error line: allowed in names like 欢迎使用口喷鸡, so only flagged next to these words
PHONE_OK = {"这台 Mac", "这台Mac"}
PHONE_PATHS = ("apps/ios/", "apps/android/")
PRODUCT_IN_STATUS = re.compile(r"(未经|已被|无法|不能|正在)[^\"<]{0,6}(口喷鸡|Blurt|Yapper)(?! ?技能| MCP| ?Remote| Test|之外)")
CJK_RE = re.compile(r"[\u4e00-\u9fff]")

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


def _added_lines(compare: str, paths: list[str], *, announce_untracked: bool = True):
    diff = subprocess.run(["git", "diff", "-U0", compare, "--", *paths], capture_output=True, text=True, check=True).stdout
    current = None
    for line in diff.splitlines():
        if line.startswith("+++ "):
            current = line[6:]
        elif current and line.startswith("+") and not line.startswith("+++"):
            yield current, line[1:]

    for name in _git_paths("ls-files", "--others", "--exclude-standard", "-z", "--", *paths):
        if announce_untracked:
            print(f"Untracked copy file: {name}")
        path = Path(name)
        if path.is_symlink() or not path.is_file():
            continue
        try:
            content = path.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            if announce_untracked:
                print("  Review this file separately (non-UTF-8 content).")
            continue
        if "\0" in content:
            if announce_untracked:
                print("  Review this file separately (binary content).")
            continue
        for line in content.splitlines():
            yield name, line


def check_copy_line(current: str, line: str) -> list[str]:
    text = line.strip()
    if not text or text.startswith(("//", "/*", "<!--", "#")):
        return []
    if current and current.endswith("strings.xml") and "<string" not in text:
        return []
    hits = [w for w in BANNED if w in text and not (current.startswith(PHONE_PATHS) and w in PHONE_OK)]
    if PRODUCT_IN_STATUS.search(text):
        hits.append("product name in status")
    return hits


def check_portal_inline_line(current: str, line: str) -> str | None:
    if not current.startswith("web/apps/admin/src/") or current.endswith((".test.ts", ".test.tsx")):
        return None
    text = line.strip()
    if not text or text.startswith("//"):
        return None
    # Strip inline JSX / block comments first so code after `{/* ... */}` or `/* ... */` is still checked.
    code = re.sub(r"\{/\*.*?\*/\}", "", text)
    code = re.sub(r"/\*.*?\*/", "", code)
    # Strip unclosed multi-line block / JSX comment openings (`/* ...` or `{/* ...`).
    code = re.sub(r"\{?/\*.*$", "", code)
    # Handle middle/closing lines of multi-line block comments (`* ...` or `*/ ...`).
    if code.lstrip().startswith("*"):
        if "*/" not in code:
            return None
        code = re.sub(r"^\s*\*.*?\*/\}?", "", code)
    # Strip trailing `//` comments without truncating `http://` / `https://` URLs.
    code = re.sub(r"(?<!:)//.*$", "", code)
    if CJK_RE.search(code):
        return f"{current}: {text}  ← hardcoded Chinese in portal code; add to web/apps/admin/src/locales/{{en,zh-Hans}}.json and use t(...)"
    return None


def main() -> None:
    BASE = sys.argv[1] if len(sys.argv) > 1 else _default_base()
    COMPARE = _merge_base(BASE)
    bad, shown = [], 0
    for current, line in _added_lines(COMPARE, FILES):
        text = line.strip()
        if not text or text.startswith(("//", "/*", "<!--", "#")):
            continue
        if current and current.endswith("strings.xml") and "<string" not in text:
            continue
        print(f"{current}: {text}")
        shown += 1
        hits = check_copy_line(current, line)
        if hits:
            bad.append(f"{current}: {text}  ← {', '.join(hits)}")

    portal_bad = []
    for current, line in _added_lines(COMPARE, PORTAL_CODE_PATHS, announce_untracked=False):
        err = check_portal_inline_line(current, line)
        if err:
            portal_bad.append(err)

    print(f"\n{shown} added or changed lines against {BASE}. Read each one (docs/design/copy.md).")
    admin_changed = set(_git_paths("diff", "--name-only", "--diff-filter=d", "-z", COMPARE, "--", *PORTAL_CODE_PATHS))
    admin_changed.update(_git_paths("ls-files", "--others", "--exclude-standard", "-z", "--", *PORTAL_CODE_PATHS))
    if admin_changed:
        print(
            "Note: Team Web Portal code also changed ("
            + ", ".join(sorted(admin_changed))
            + "); review any inline English strings not in web/apps/admin/src/locales/*.json."
        )
    if bad:
        print("\nBanned words:\n" + "\n".join(bad))
    if portal_bad:
        print("\nHardcoded portal strings:\n" + "\n".join(portal_bad))
    if bad or portal_bad:
        sys.exit(1)


if __name__ == "__main__":
    main()
