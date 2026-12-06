"""Materialize the Dev namespace in a private staging tree, including the skill's standalone CLIs.

The shipped skill has many independently runnable entry points and instructions for external agents.
Specialize their identifiers, file names and links together, before compiling or signing either part.
"""
import argparse
import hashlib
import os
import json
from pathlib import Path
import plistlib
import re
import shutil
import subprocess

ROOT = Path(__file__).resolve().parents[2]
SKILL = Path("skills/blurt")
TEXT = {".swift", ".py", ".json", ".md", ".html", ".strings", ".stringsdict", ".sh", ".plist"}
SERVICES = ("Cloud Polish", "Cloud Speech", "Cloud Storage", "iPhone Remote", "Remote Viewer")
NAMES = {
    "dev.blurt.recorder": "dev.blurt.recorder.dev",
    "dev.blurt.items": "dev.blurt.items.dev",
    "dev.blurt.project": "dev.blurt.project.dev",
    "dev.blurt.capture": "dev.blurt.capture.dev",
    "Blurt.app": "Blurt Dev.app",
    "blurt-recorder": "blurt-dev-rec",  # also fits the Darwin process name used by pgrep
    "_blurt-remote._tcp": "_blurt-dev._tcp",
    "blurt://": "blurt-dev://",
    'scheme == "blurt"': 'scheme == "blurt-dev"',
    "blurt-app:": "blurt-dev-app:",
    '"blurt-app"': '"blurt-dev-app"',
    'appendingPathComponent("Blurt"': 'appendingPathComponent("Blurt Dev"',
    'Path.home() / "Blurt"': 'Path.home() / "Blurt Dev"',
    "~/Blurt/": "~/Blurt Dev/",
    "/Blurt/inbox/": "/Blurt Dev/inbox/",
    "/tmp/blurt-": "/tmp/blurt-dev-",
    'appendingPathComponent("blurt-': 'appendingPathComponent("blurt-dev-',
    "mcp__blurt": "mcp__blurt-dev",
    "mcp_servers.blurt.": "mcp_servers.blurt-dev.",
    ".claude/skills/blurt": ".claude/skills/blurt-dev",
}
for service in SERVICES:
    NAMES["Blurt " + service] = "Blurt Dev " + service

ASR_ENV = ("OPENAI_API_KEY", "GROQ_API_KEY", "DASHSCOPE_API_KEY", "DASHSCOPE_ASR_MODEL", "DASHSCOPE_BASE_URL",
           "VOLC_ACCESS_TOKEN", "VOLC_APP_ID")


def specialize(text, path):
    for old, new in NAMES.items():
        text = text.replace(old, new)
    # A directory component, never the middle of a domain name such as meet.blurt.work.
    text = re.sub(r"""(?<![\w.])\.blurt(?=[/\\])|(?<=["'])\.blurt(?=["'])""", ".blurt-dev", text)
    # Terminal path components and commands in diagnostics also name the data store.
    text = re.sub(r"""(?<=/)\.blurt(?![\w.-])""", ".blurt-dev", text)
    if path.name == "doctor.py":
        text = text.replace("--cached .blurt", "--cached .blurt-dev")
    if path.name == "SKILL.md":
        text = text.replace('"/blurt"', '"/blurt-dev"')
        terminal_cache = 'For terminal runs, first set `export UV_CACHE_DIR="${BLURT_HOME:-$HOME/.blurt-dev}/cache/uv"` in that shell.'
        text = text.replace("Scripts live in", terminal_cache + "\n\nScripts live in", 1)
    if path.name == "agents.json":
        # A desktop MCP client launches uv before Python can set its own environment.
        text = text.replace('"run", "--script", "{mcp_server}"',
                            '"--cache-dir", "{dev_cache}", "run", "--script", "{mcp_server}"')
        text = text.replace(r'args=[\"run\", \"-q\"', r'args=[\"--cache-dir\", {dev_sandbox_cache_json}, \"run\", \"-q\"')
    if path.name == "agents.py":
        text = text.replace('run --script {server}', '--cache-dir {dev_cache} run --script {server}')
    if path.suffix == ".strings" or path.name == "Info.plist":
        text = re.sub(r"\bBlurt\b(?! Dev)", "Blurt Dev", text)
        text = text.replace("口喷鸡", "Blurt Dev")
    if path.name in {"MainWindowController.swift", "MainMenu.swift", "DictationContext.swift",
                     "DictationLab.swift", "RemoteHostFiles.swift", "ViewerFileSender.swift", "AgentSetupServer.swift"}:
        text = text.replace('"Blurt"', '"Blurt Dev"')
    # All runtime environment names, including helper binary paths, socket overrides and ASR keys.
    # BLURT_DEV and BLURT_TEST_HOOKS are Swift compilation conditions.
    text = re.sub(r"\bBLURT_(?!DEV\b|TEST_HOOKS\b)", "BLURT_DEV_", text)
    for key in ASR_ENV:
        text = re.sub(r"\b" + key + r"\b", "BLURT_DEV_" + key, text)
    if path.name in {"agents.py", "agents.json", "mcp_server.py", "organize_prompt.json", "SKILL.md",
                     "Agents.swift", "AgentHub.swift", "AgentsPane.swift", "Workspaces.swift", "handoff.py"}:
        text = re.sub(r"(?<![\w./-])blurt(?![\w-]|\.[\w-])", "blurt-dev", text)
    if path.name in {"CloudStorage.swift", "CloudStorageSheet.swift", "oss_sync.py"}:
        text = text.replace('"blurt"', '"blurt-dev"')
    return text

def prepare(destination, manifest):
    if manifest:
        names = manifest.read_bytes()
    else:
        names = subprocess.check_output(["git", "ls-files", "-co", "--exclude-standard", "-z", "--", str(SKILL)], cwd=ROOT)
    destination.mkdir(parents=True, exist_ok=False)
    stamp = hashlib.sha256()
    for name in sorted(set(names.split(b"\0")) - {b""}):
        rel = Path(os.fsdecode(name))
        if ".." in rel.parts or not rel.is_relative_to(SKILL):
            continue
        src, dst = ROOT / rel, destination / rel.relative_to(SKILL)
        if not src.exists():
            continue  # tracked deletion in this working tree
        dst.parent.mkdir(parents=True, exist_ok=True)
        if src.is_symlink():
            raise ValueError(f"unexpected linked input: {rel}")
        if src.suffix in TEXT:
            dst.write_text(specialize(src.read_text(), rel))
            shutil.copymode(src, dst)
        else:
            shutil.copy2(src, dst)
        stamp.update(name + b"\0" + hashlib.sha256(dst.read_bytes()).digest())
    plist = destination / "recorder/macos/Info.plist"
    info = plistlib.loads(plist.read_bytes())
    info.update(CFBundleName="Blurt Dev", CFBundleDisplayName="Blurt Dev")
    info["CFBundleURLTypes"][0]["CFBundleURLSchemes"] = ["blurt-dev", "blurt-dev-app"]
    for key in ("CFBundleDocumentTypes", "NSServices", "SUEnableAutomaticChecks", "SUFeedURL", "SUPublicEDKey",
                "SUScheduledCheckInterval", "YapperUpdateChannel"):
        info.pop(key, None)
    plist.write_bytes(plistlib.dumps(info))
    # Both kinds of child process can inherit the release environment from a terminal or login shell.
    # Generate this deny-list after specialization: it must match the original variable names.
    (destination / "scripts/_dev_profile.py").write_text(
        "def inherited(name):\n"
        f"    return name not in {ASR_ENV!r} and (not name.startswith('BLURT_') or name.startswith('BLURT_DEV_'))\n"
    )
    (destination / "recorder/macos/Sources/BlurtCore/DevProfile.swift").write_text(
        "public enum DevProfile {\n"
        f"    private static let releaseASR: Set<String> = {json.dumps(ASR_ENV)}\n"
        "    public static func inherited(_ name: String) -> Bool {\n"
        '        !releaseASR.contains(name) && (!name.hasPrefix("BLURT_") || name.hasPrefix("BLURT_DEV_"))\n'
        "    }\n}\n"
    )
    stamp.update(Path(__file__).read_bytes())
    (destination / "scripts/.dev-edition").touch()
    (destination / ".version").write_text(stamp.hexdigest() + "\n")

if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("destination", type=Path)
    parser.add_argument("--manifest", type=Path, help="NUL-separated git ls-files -co list for an exported working tree")
    args = parser.parse_args()
    prepare(args.destination, args.manifest)
