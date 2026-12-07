# /// script
# requires-python = ">=3.10"
# ///
"""Hand items to the user's own agent: one Markdown note with everything it needs (contract K6), in
$BLURT_HOME/handoff/. The app copies the one-line instruction; the user pastes it into their agent.

  handoff.py create --items REF … [--lang en|zh] [--to external] [--mark]
        → {"ok","id","path","instruction","full","items":[uid]}
        --mark (the app calls it once the user has copied): items → handed_off, to external, handoff H-….
  handoff.py get H-0012          → the same fields

REF = an item uid, its id (BA-12) or its .md path — whatever `items.py get` takes. Images are absolute paths:
Claude Code and Codex read local images directly.
"""
from __future__ import annotations

import argparse
import contextlib
import datetime
import hashlib
import json
import os
import re
import stat
import subprocess
import sys
import uuid
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
sys.path.insert(0, str(SCRIPTS))
import items as item_storage
import jobs  # noqa: E402
import oss_sync  # noqa: E402
from _common import read_stdin_utf8, real, replace_atomic  # noqa: E402

ITEMS_PY = SCRIPTS / "items.py"
PROJECTS_PY = SCRIPTS / "projects.py"


# ------------------------------------------------------------------ the storage CLIs (P1: items.py, projects.py)
class CliError(Exception):
    def __init__(self, code: str, message: str, missing_files: list[str] | None = None):
        super().__init__(message)
        self.code = code
        self.missing_files = missing_files


def cli(script: Path, *args: str, timeout: float = 60) -> dict:
    """Run one of the storage CLIs; its last stdout line is the JSON answer."""
    try:
        p = subprocess.run([sys.executable, str(script), *map(str, args)], capture_output=True, text=True,
                           encoding="utf-8", errors="replace", timeout=timeout, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.TimeoutExpired) as e:
        raise CliError("io", f"{script.name}: {e}") from None
    line = next((ln for ln in reversed(p.stdout.splitlines()) if ln.startswith("{")), "")
    try:
        out = json.loads(line) if line else {}
    except ValueError:
        out = {}
    if p.returncode != 0 or out.get("ok") is False or not out:
        raise CliError(out.get("code") or ("locked" if p.returncode == 3 else "items"),
                       out.get("error") or (p.stderr.strip() or p.stdout.strip())[-500:] or f"{script.name} failed")
    return out


def item(ref: str) -> dict:
    """items.py get REF → the item with "path", "store", "project" (absolute paths)."""
    out = cli(ITEMS_PY, "get", ref)
    it = dict(out.get("item") or {})
    if not it.get("uid"):
        raise CliError("no_item", f"no item {ref}")
    return it


def set_work(uids: list[str], state: str, *, to: str | None = None, agent: str | None = None, job: str | None = None,
             handoff: str | None = None, by: str = "app", note: str | None = None, claim: str | None = None,
             commit: str | None = None, pr: str | None = None) -> dict:
    args = ["state", *uids, "--state", state, "--by", by]
    for flag, v in (("--to", to), ("--agent", agent), ("--job", job), ("--handoff", handoff), ("--note", note),
                    ("--claim", claim), ("--commit", commit), ("--pr", pr)):
        if v:
            args += [flag, v]
    return cli(ITEMS_PY, *args)


def projects() -> dict:
    """projects.py list → {"current", "projects": [Row], "inbox": Row}."""
    return cli(PROJECTS_PY, "list")


def project(pid: str | None) -> dict | None:
    if not pid:
        return None
    reg = projects()
    if pid == "inbox":
        return reg.get("inbox") or {"id": "inbox", "key": "IN", "name": "Unassigned", "path": None}
    return next((p for p in reg.get("projects", []) if p.get("id") == pid), None)


# ------------------------------------------------------------------ language
def ui_lang(lang: str | None = None) -> str:
    """"en" | "zh": --lang, else $BLURT_LANG (the app sets it on every script it runs: its own UI language, which may
    be a per-app language the global AppleLanguages doesn't show), else config "lang" (auto = the system's first
    preferred language)."""
    v = (lang or os.environ.get("BLURT_LANG") or "").strip().lower()
    if not v:
        try:
            from _common import parse_config_text  # noqa: PLC0415 — read as every script reads it
            v = str((parse_config_text((jobs.home() / "config.json").read_text(encoding="utf-8-sig")) or {}).get("lang") or "").lower()
        except (OSError, ValueError, AttributeError):
            v = ""
    if v.startswith("zh"):
        return "zh"
    if v and v != "auto":
        return "en"
    if sys.platform == "darwin":
        try:
            out = subprocess.run(["defaults", "read", "-g", "AppleLanguages"], capture_output=True, text=True,
                                 timeout=3).stdout
            first = re.search(r'"?([A-Za-z]{2,3}[-_A-Za-z]*)"?', out)
            if first:
                return "zh" if first.group(1).lower().startswith("zh") else "en"
        except (OSError, subprocess.SubprocessError):
            pass
    loc = os.environ.get("LC_ALL") or os.environ.get("LC_MESSAGES") or os.environ.get("LANG") or ""
    return "zh" if loc.lower().startswith("zh") else "en"


T = {
    "en": {
        "title_one": "{id} for {project}", "title_many": "{n} items for {project}", "title_bare": "{n} items",
        "folder": "Project folder: {path}",
        "mcp": "Report on each item in Yapper as you go: call the blurt MCP tool `mark_fixed` with its uid, state "
               "\"fixing\" when you start, then state \"fixed\" or \"wontfix\" with a one-line note when you finish.",
        "nomcp": "If that tool isn't there or a call fails (for example because it needs approval), run these instead. "
                 "When you start: `{start}`. When you finish: `{end}` (`--claim wontfix` if you won't fix it). Put your own "
                 "name after --agent (codex, claude…).",
        "your_name": "<name>",
        "rule_external": "Don't push, and don't commit unless the user asks you to.",  # still read by agents.py
        "said": "They said",
        "voice_with_quote": "**Voice recording** (original audio for \"They said\" above; already transcribed)",
        "voice_no_quote": "**Voice recording** (not transcribed)",
        "summary": "Summary", "why": "Why", "inspired_by": "Inspired by", "actual": "Actual",
        "expected": "Expected", "done_when": "Done when", "steps": "Steps", "details": "Details", "next_steps": "Next steps",
        "open_questions": "Open questions", "answer": "Their answer", "code": "Suspected code", "frame": "Frame",
        "clip_with_span": "**Video clip** (recording {span})",
        "clip_no_span": "**Video clip**",
        "span": "Recording span",
        "files_heading": "**Attached files**",
        "missing": "not found",
        "shot_note": "Screenshot note", "typed_note": "Typed note",
        "shot_voice_with_note": "Screenshot voice (original audio for the screenshot note above; already transcribed)",
        "shot_voice_no_note": "Screenshot voice (not transcribed)",
        "module": "module", "project": "project",
        "kind": {"issue": "issue", "idea": "idea", "note": "note", "task": "task"},
        "severity": {},
        "instr_one": "Please handle {id} — details and screenshots are in {path}. Report back with the blurt MCP tool "
                     "mark_fixed when you start and when you're done; if that fails, run the command in the note.",
        "instr_many": "Please handle these {n} items — details and screenshots are in {path}. Report back on each with "
                      "the blurt MCP tool mark_fixed when you start and when you're done; if that fails, run the command "
                      "in the note.",
        "instr_one_oss": "Please handle {id}. Run `curl -sS \"{url}\"` to read the note (links expire at {expires_at}). "
                         "Report back with the blurt MCP tool mark_fixed when you start and when you're done.",
        "instr_many_oss": "Please handle these {n} items. Run `curl -sS \"{url}\"` to read the note (links expire at "
                          "{expires_at}). Report back on each with the blurt MCP tool mark_fixed when you start and when "
                          "you're done.",
        "oss_note_notice": "> Valid until {expires_at}.",
    },
    "zh": {
        "title_one": "{project} · {id}", "title_many": "{project} 的 {n} 个事项", "title_bare": "{n} 个事项",
        "folder": "项目文件夹：{path}",
        "mcp": "边做边在 Yapper 里报告每一条：用它的 uid 调用 blurt MCP 工具 `mark_fixed`，开始时 state 填 \"fixing\"，"
               "做完时填 \"fixed\" 或 \"wontfix\"，附一句说明。",
        "nomcp": "如果没有这个工具，或者调用失败（比如需要批准），改为运行下面的命令。开始时：`{start}`。做完时：`{end}`"
                 "（不修就用 `--claim wontfix`）。--agent 后面填你自己的名字（codex、claude…）。",
        "your_name": "<name>",
        "rule_external": "不要推送；除非用户要求，也不要提交。",  # still read by agents.py
        "said": "原话",
        "voice_with_quote": "**语音原声**（上方「原话」的原始录音，已转写）",
        "voice_no_quote": "**语音原声**（未转写）",
        "summary": "概要", "why": "为什么", "inspired_by": "灵感来源", "actual": "实际效果",
        "expected": "预期效果", "done_when": "完成标准", "steps": "复现步骤", "details": "详情", "next_steps": "下一步", "open_questions": "待定问题",
        "answer": "用户的回答", "code": "疑似代码位置", "frame": "截图",
        "clip_with_span": "**视频片段**（录屏 {span}）",
        "clip_no_span": "**视频片段**",
        "span": "录屏区间",
        "files_heading": "**附加文件**",
        "missing": "找不到", "module": "模块", "project": "项目",
        "shot_note": "截图备注", "typed_note": "文字备注",
        "shot_voice_with_note": "截图语音（上方截图备注的原始录音，已转写）",
        "shot_voice_no_note": "截图语音（未转写）",
        "kind": {"issue": "问题", "idea": "想法", "note": "笔记", "task": "待办"},
        "severity": {"critical": "严重", "high": "高", "medium": "中", "low": "低"},
        "instr_one": "请处理 {id}，详情和截图见 {path}。开始和做完时用 blurt MCP 工具 mark_fixed 报告；调用失败就运行说明里的命令。",
        "instr_many": "请处理这 {n} 个事项，详情和截图见 {path}。开始和做完时用 blurt MCP 工具 mark_fixed 逐条报告；调用失败就运行说明里的命令。",
        "instr_one_oss": "请处理 {id}，运行 `curl -sS \"{url}\"` 获取说明（链接将于 {expires_at} 过期）。开始和做完时用 blurt MCP 工具 mark_fixed 报告。",
        "instr_many_oss": "请处理这 {n} 个事项，运行 `curl -sS \"{url}\"` 获取说明（链接将于 {expires_at} 过期）。开始和做完时用 blurt MCP 工具 mark_fixed 逐条报告。",
        "oss_note_notice": "> 链接有效期至 {expires_at}。",
    },
}


def instruction(lang: str, ids: list[str], note: Path, *, url: str | None = None, expires_at: str | None = None) -> str:
    t = T[lang]
    if url:
        return (t["instr_one_oss"].format(id=ids[0], url=url, expires_at=expires_at) if len(ids) == 1
                else t["instr_many_oss"].format(n=len(ids), url=url, expires_at=expires_at))
    return (t["instr_one"].format(id=ids[0], path=note) if len(ids) == 1
            else t["instr_many"].format(n=len(ids), path=note))


# ------------------------------------------------------------------ the note
def _mmss(t) -> str | None:
    try:
        s = max(0, int(round(float(t))))
    except (TypeError, ValueError):
        return None
    return f"{s // 60}:{s % 60:02d}"


def _link(p: Path) -> str:
    s = str(p)
    return f"<{s}>" if re.search(r"[\s()<>]", s) else s


def _text(v) -> str:
    if v is None:
        return ""
    if isinstance(v, list):
        return "\n".join(str(x) for x in v if x not in (None, ""))
    return str(v).strip()


def frames_of(it: dict, *, include_archived: bool = False) -> list[tuple[Path, dict]]:
    """The item's frames that exist, as absolute paths (front-matter paths are relative to the store)."""
    store = Path(it["store"]) if it.get("store") else None
    out = []
    for f in it.get("frames") or []:
        if not isinstance(f, dict) or not f.get("path"):
            continue
        p = Path(f["path"]).expanduser()
        if not p.is_absolute():
            if store is None:
                continue
            p = store / p
        if include_archived or p.is_file():
            out.append((p.resolve(), f))
    return out


def _item_voice_path(it: dict) -> Path | None:
    src = it.get("source")
    if not isinstance(src, dict):
        return None
    vref = src.get("voice")
    if not isinstance(vref, str) or not vref.strip():
        return None
    vp = Path(vref.strip()).expanduser()
    if not vp.is_absolute() and it.get("store"):
        vp = Path(it["store"]) / vp
    return vp


def render_item(
    n: int,
    it: dict,
    lang: str,
    show_project: bool = False,
    url_map: dict[Path, str] | None = None,
) -> str:
    t = T[lang]
    kind = it.get("kind") or "item"
    meta = [f"uid {it['uid']}", t["kind"].get(kind, kind)]
    if it.get("severity"):
        meta.append(t["severity"].get(str(it["severity"]).lower(), str(it["severity"])))
    if it.get("module"):
        meta.append(f"{t['module']} {it['module']}")
    if show_project and isinstance(it.get("_project"), dict) and it["_project"].get("name"):
        meta.append(f"{t['project']} {it['_project']['name']}")
    span_text = None
    t_obj = it.get("time")
    if isinstance(t_obj, dict):
        s_str, e_str = _mmss(t_obj.get("start")), _mmss(t_obj.get("end"))
        if s_str and e_str:
            span_text = f"{s_str}–{e_str}"
        elif s_str:
            span_text = s_str
        if span_text:
            meta.append(f"{t['span']} {span_text}")
    title = _text(it.get("title")) or _text(it.get("summary"))[:80] or it.get("id") or it["uid"]
    head = f"## {n}. {it.get('id') or it['uid']} · {title}"
    parts = [head, " · ".join(meta)]
    quote = _text(it.get("quote"))
    if quote:
        parts.append(f"**{t['said']}**\n" + "\n".join(f"> {ln}" if ln else ">" for ln in quote.splitlines()))
    item_voice = _item_voice_path(it)
    if item_voice is not None:
        vhead = t["voice_with_quote"] if quote else t["voice_no_quote"]
        vtarget = url_map.get(real(item_voice)) if url_map is not None else None
        if vtarget:
            parts.append(f"{vhead}\n- `{item_voice.name}`: {vtarget}")
        elif item_voice.is_file():
            parts.append(f"{vhead}\n- `{item_voice}`")
    # a task's `expected` is its "Done when" (the page labels it so): the agent's finish line, said right after the
    # details under the same name, as is a hand-written done_when
    task = kind == "task"
    for key in ("summary", "why", "inspired_by", "actual", "expected"):
        v = _text(it.get(key))
        if v and not (task and key == "expected"):
            parts.append(f"**{t[key]}**\n{v}")
    steps = [s for s in (it.get("steps") or []) if _text(s)] if isinstance(it.get("steps"), list) else []
    if steps:
        parts.append(f"**{t['steps']}**\n" + "\n".join(f"{i}. {_text(s)}" for i, s in enumerate(steps, 1)))
    if _text(it.get("details")):
        parts.append(f"**{t['details']}**\n{_text(it['details'])}")
    done_when = [v for v in ((_text(it.get("expected")) if task else ""), _text(it.get("done_when"))) if v]
    if done_when:
        parts.append(f"**{t['done_when']}**\n" + "\n".join(dict.fromkeys(done_when)))
    for key in ("next_steps", "open_questions"):
        vals = [x for x in (it.get(key) or []) if _text(x)] if isinstance(it.get(key), list) else []
        if vals:
            parts.append(f"**{t[key]}**\n" + "\n".join(f"- {_text(x)}" for x in vals))
    if _text(it.get("answer")):
        parts.append(f"**{t['answer']}**\n{_text(it['answer'])}")
    refs = [r for r in (it.get("code_refs") or []) if _text(r)] if isinstance(it.get("code_refs"), list) else []
    if refs:
        parts.append(f"**{t['code']}** " + ", ".join(f"`{_text(r)}`" for r in refs))
    for i, (p, f) in enumerate(frames_of(it, include_archived=url_map is not None), 1):
        label = f"{t['frame']} {i}"
        if _mmss(f.get("t")) is not None:
            label += f" · {_mmss(f.get('t'))}"
        cap = _text(f.get("caption")).replace("]", ")").replace("[", "(").replace("\n", " ")
        if cap:
            label += f" — {cap}"
        target = url_map.get(real(p)) if url_map is not None else None
        frame_block = [f"![{label}]({target or _link(p)})"]
        ftext = _text(f.get("text"))
        fnote = _text(f.get("note"))
        if ftext:
            frame_block.append(f"- {t['typed_note']}: {ftext}")
        if fnote:
            frame_block.append(f"> {t['shot_note']}: {fnote}")
        vref = f.get("voice")
        if isinstance(vref, str) and vref.strip():
            vp = Path(vref)
            if not vp.is_absolute() and it.get("store"):
                vp = Path(it["store"]) / vp
            vlabel = t["shot_voice_with_note"] if fnote else t["shot_voice_no_note"]
            vtarget = url_map.get(real(vp)) if url_map is not None else None
            if vtarget:
                frame_block.append(f"- {vlabel}: {vtarget}")
            elif vp.is_file():
                frame_block.append(f"- {vlabel}: `{vp}`")
        parts.append("\n".join(frame_block))
    clip_ref = it.get("clip")
    if isinstance(clip_ref, str) and clip_ref:
        cp = Path(clip_ref)
        if not cp.is_absolute() and it.get("store"):
            cp = Path(it["store"]) / cp
        clip_target = url_map.get(real(cp)) if url_map is not None else None
        clip_head = t["clip_with_span"].format(span=span_text) if span_text else t["clip_no_span"]
        if clip_target:
            parts.append(f"{clip_head}\n- `{cp.name}`: {clip_target}")
        else:
            parts.append(f"{clip_head}\n- `{cp}`" + ("" if cp.exists() else f" ({t['missing']})"))
    # v1.0.23: files the user dropped on the item (a PDF, a video…), referenced where they are (or presigned OSS URLs)
    files = [a for a in (it.get("attachments") or []) if isinstance(a, str) and a] if isinstance(it.get("attachments"), list) else []
    if files:
        lines = []
        for a in files:
            ap = Path(a)
            if url_map is not None:
                u = url_map.get(real(ap))
                if u:
                    lines.append(f"- `{ap.name}`: {u}")
                    continue
            lines.append(f"- `{a}`" + ("" if ap.exists() else f" ({t['missing']})"))
        parts.append(f"{t['files_heading']}\n" + "\n".join(lines))
    return "\n\n".join(parts)


def render(
    hid: str,
    created: str,
    items: list[dict],
    proj: dict | None,
    lang: str,
    to: str = "external",
    *,
    url_map: dict[Path, str] | None = None,
    ttl_minutes: int | None = None,
    expires_at: str | None = None,
) -> str:
    t = T[lang]
    same = proj is not None
    pname = (proj or {}).get("name") or ""
    if len(items) == 1 and same:
        title = t["title_one"].format(id=items[0].get("id") or items[0]["uid"], project=pname)
    elif same:
        title = t["title_many"].format(n=len(items), project=pname)
    else:
        title = t["title_bare"].format(n=len(items))
    is_oss = url_map is not None
    fm_project = {"id": proj.get("id"), "name": pname, "path": None if is_oss else proj.get("path")} if same else None
    fm = ["---", f"handoff: {hid}", f"created: {json.dumps(created)}",
          f"project: {json.dumps(fm_project, ensure_ascii=False)}",
          f"items: {json.dumps([i['uid'] for i in items])}", f"to: {to}", f"lang: {lang}", "---"]
    intro = []
    if ttl_minutes and expires_at:
        intro.append(t["oss_note_notice"].format(ttl=ttl_minutes, expires_at=expires_at))
    if not is_oss and same and proj.get("id") != "inbox" and proj.get("path"):
        intro.append(t["folder"].format(path=proj["path"]))
    if is_oss:
        # Cloud-hosted notes omit machine-local paths and python/items.py commands that remote agents cannot run.
        intro.append(t["mcp"])
    else:
        # the fallback names the item when there is one (nothing to fill in), and asks the agent for its name so the
        # report says who claims the fix
        uid = items[0]["uid"] if len(items) == 1 else "<uid>"
        who = t["your_name"]
        cmd = items_command()
        start = f"{cmd} state {uid} --state in_progress --agent {who}"
        end = f"{cmd} state {uid} --state to_verify --claim fixed --note \"…\" --agent {who}"
        intro += [t["mcp"], t["nomcp"].format(start=start, end=end)]
    body = [f"# {title}", "\n".join(intro)] + [
        render_item(n, it, lang, show_project=not same, url_map=url_map) for n, it in enumerate(items, 1)
    ]
    return "\n".join(fm) + "\n" + "\n\n".join(body) + "\n"


def _q(s: str) -> str:
    """Quote a path for the agent's shell."""
    if os.name == "nt":
        return '"' + s.replace('"', '\\"') + '"'
    return "'" + s.replace("'", "'\\''") + "'"


def _python() -> str:
    """This interpreter, minus any venv (`uv run --script` puts scripts in a cache env that can disappear; items.py
    only needs the standard library)."""
    base = getattr(sys, "_base_executable", None)
    return base if base and os.path.exists(base) else sys.executable


def items_command() -> str:
    """How an agent runs items.py without the MCP server: this interpreter (outside any venv), not `uv run` — a
    sandboxed agent (Codex) has to ask before it may touch uv's cache."""
    return f"{_q(_python())} {_q(str(ITEMS_PY))}"


def handoff_dir() -> Path:
    d = jobs.home() / "handoff"
    d.mkdir(parents=True, exist_ok=True)
    return d


def next_id() -> str:
    d = handoff_dir()
    with jobs.file_lock(d / ".seq.lock"):
        try:
            n = int((d / ".seq").read_text(encoding="utf-8").strip() or 0)
        except (OSError, ValueError):
            n = 0
        n += 1
        while (d / f"H-{n:04d}.md").exists():  # a lost .seq never reuses an id
            n += 1
        tmp = d / f".seq.{os.getpid()}.tmp"
        tmp.write_text(str(n), encoding="utf-8")
        replace_atomic(tmp, d / ".seq")
    return f"H-{n:04d}"


def strip_front_matter(text: str) -> str:
    if text.startswith("---\n"):
        end = text.find("\n---\n", 4)
        if end != -1:
            return text[end + 5:].lstrip("\n")
    return text


def front_matter(text: str) -> dict:
    out = {}
    if not text.startswith("---\n"):
        return out
    end = text.find("\n---\n", 4)
    for line in text[4:end if end != -1 else 0].splitlines():
        k, sep, v = line.partition(":")
        if not sep:
            continue
        v = v.strip()
        try:
            out[k.strip()] = json.loads(v)
        except ValueError:
            out[k.strip()] = v
    return out


def _referenced_files(items: list[dict]) -> list[Path]:
    paths = {}
    for it in items:
        item_voice = _item_voice_path(it)
        if item_voice is not None:
            paths[real(item_voice)] = None
        for path, f in frames_of(it, include_archived=True):
            paths[real(path)] = None
            vref = f.get("voice")
            if isinstance(vref, str) and vref.strip():
                vp = Path(vref)
                if not vp.is_absolute() and it.get("store"):
                    vp = Path(it["store"]) / vp
                paths[real(vp)] = None
        clip_ref = it.get("clip")
        if isinstance(clip_ref, str) and clip_ref:
            cp = Path(clip_ref)
            if not cp.is_absolute() and it.get("store"):
                cp = Path(it["store"]) / cp
            paths[real(cp)] = None
        for path in it.get("attachments") or []:
            if isinstance(path, str) and path:
                paths[real(path)] = None
    return list(paths)


def _secret_file_name(service: str, account: str) -> str:
    """Same name as the Mac app's SecretFile.fileName: [A-Za-z0-9-] kept, every other byte as _XX."""
    def part(text: str) -> str:
        return "".join(chr(b) if (chr(b).isascii() and (chr(b).isalnum() or chr(b) == "-")) else f"_{b:02X}"
                       for b in text.encode("utf-8"))
    name = f"{part(service)}.{part(account)}"
    if len(name.encode("utf-8")) > 200:
        digest = hashlib.sha256(f"{service}\x00{account}".encode("utf-8")).hexdigest()
        return f"h-{digest}"
    return name


def _read_secret_file(service: str, account: str) -> str:
    """Read one of the Mac app's owner-only secret files; refuse symlinks, non-regular files and loose permissions."""
    secrets_dir = Path.home() / "Library/Application Support/dev.easyagentteam.yapper/secrets"
    dir_flags = (os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_NOFOLLOW", 0)
                 | getattr(os, "O_CLOEXEC", 0))
    file_flags = (os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
                  | getattr(os, "O_CLOEXEC", 0))
    dfd = -1
    fd = -1
    try:
        dfd = os.open(secrets_dir, dir_flags)
        dst = os.fstat(dfd)
        if not stat.S_ISDIR(dst.st_mode) or dst.st_uid != os.getuid() or dst.st_mode & 0o077:
            return ""
        fd = os.open(_secret_file_name(service, account), file_flags, dir_fd=dfd)
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o077:
            return ""
        with os.fdopen(fd, "rb") as fh:
            fd = -1
            return fh.read().decode("utf-8").rstrip("\n")
    except (OSError, UnicodeDecodeError):
        return ""
    finally:
        if fd >= 0:
            os.close(fd)
        if dfd >= 0:
            os.close(dfd)


def _read_keychain_pair(slot: str) -> dict:
    """Read only for a user-requested external handoff. Secrets stay in this process.
    The Mac app keeps them in owner-only files (SecretFile, service "Yapper Cloud Storage")."""
    def read(account):
        return _read_secret_file("Yapper Cloud Storage", account)
    try:
        if slot:
            pair = json.loads(read(slot) or "null")
            return pair if isinstance(pair, dict) else {}
        return {name: read(name) for name in ("access_key_id", "access_key_secret")}
    except ValueError:
        return {}


def create(refs: list[str], lang: str | None = None, to: str = "external", mark: bool = False,
           items: list[dict] | None = None, oss_override: dict | None = None, *, local_only: bool = False) -> dict:
    """Write a note for these items. `items` = already-fetched items, else each REF is looked up."""
    lang = ui_lang(lang)
    its = items if items is not None else [item(r) for r in refs]
    if not its:
        raise CliError("bad_args", "no items")
    seen, uniq = set(), []
    for it in its:
        if it["uid"] not in seen:
            seen.add(it["uid"])
            uniq.append(it)
    pids = {it.get("project") for it in uniq}
    proj = project(next(iter(pids))) if len(pids) == 1 else None
    if len(pids) != 1:
        reg = projects()
        rows = {p["id"]: p for p in reg.get("projects", [])}
        if reg.get("inbox"):
            rows["inbox"] = reg["inbox"]
        for it in uniq:
            it["_project"] = rows.get(it.get("project")) or {"name": it.get("project")}
    hid = next_id()
    note = handoff_dir() / f"{hid}.md"
    created_iso = jobs.now_iso()
    text = render(hid, created_iso, uniq, proj, lang, to)
    tmp = note.with_name(f".{note.name}.tmp")
    tmp.write_text(text, encoding="utf-8")
    replace_atomic(tmp, note)

    mark_uids = [it["uid"] for it in uniq if mark and it.get("state") in ("new", "todo", "handed_off")]
    try:
        cfg = oss_sync.load_oss_config(oss_override)
        if not local_only and cfg.enabled:
            if (oss_override is None and sys.platform == "darwin" and os.environ.get("BLURT_TEST_COMMANDS") != "1" and
                    not (cfg.access_key_id and cfg.access_key_secret)):
                raw = (oss_sync.global_config().get("storage") or {}).get("oss") or {}
                pair = _read_keychain_pair(raw.get("credential_slot", ""))
                cfg.access_key_id = pair.get("access_key_id", "")
                cfg.access_key_secret = pair.get("access_key_secret", "")
            client = oss_sync.ObjectStorageClient(cfg)
            keys = oss_sync.ensure_archived(client, _referenced_files(uniq))
            ttl_minutes = cfg.link_ttl_minutes
            def publish():
                now = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0)
                expires = now + datetime.timedelta(minutes=ttl_minutes)
                expires_at = expires.astimezone().isoformat(timespec="seconds")
                urls = {p: client.presign_get(k, ttl_minutes * 60, now) for p, k in keys.items()}
                cloud_text = render(hid, created_iso, uniq, proj, lang, to, url_map=urls,
                                    ttl_minutes=ttl_minutes, expires_at=expires_at)
                key = oss_sync._join_key(oss_sync.source_prefix(cfg), "shares", uuid.uuid4().hex, note.name)
                client.put_bytes(key, cloud_text.encode(), "text/markdown; charset=utf-8")
                oss_sync.record_published_note(cfg)
                result = describe(hid, cloud_text, url=client.presign_get(key, ttl_minutes * 60, now),
                                  ttl_minutes=ttl_minutes, expires_at=expires_at)
                return result, expires

            result, expires = publish()
            with _cloud_handoff_state(hid, mark_uids):
                # Lock waits and item/index writes can exhaust even a freshly published note.
                margin = datetime.timedelta(seconds=2)
                if datetime.datetime.now(datetime.timezone.utc) + margin >= expires:
                    result, expires = publish()
                cfg.check_active()
                if datetime.datetime.now(datetime.timezone.utc) + margin >= expires:
                    raise oss_sync.OSSError("oss_timeout", "Links expired while preparing the instruction")
                return result
    except oss_sync.OSSError as e:
        raise CliError(e.code, str(e), e.missing_files) from None
    except item_storage.ItemsError as e:
        raise CliError(e.code, str(e)) from None
    except TimeoutError as e:
        raise CliError("locked", str(e)) from None
    except OSError as e:
        raise CliError("oss_upload_failed", str(e)) from None

    mark_external(hid, mark_uids)
    return describe(hid, text)


@contextlib.contextmanager
def _cloud_handoff_state(hid: str, uids: list[str]):
    """Serialize state changes through delivery and roll them back if the note cannot be delivered."""
    paths = []
    for uid in uids:
        path, _, merged = item_storage.locate(None, uid)
        if path is None and not merged:
            raise CliError("no_item", f"no item {uid}")
        if path and not merged:
            paths.append(path)
    stores = {s.root: s for s in (item_storage.st.store_of_item(path) for path in paths)}
    originals = {}
    with contextlib.ExitStack() as locks:
        for root in sorted(stores):
            locks.enter_context(stores[root].lock())
        try:
            for path in paths:
                it = item_storage.load(path)
                if item_storage.state_of(it) not in ("new", "todo", "handed_off"):
                    continue
                originals[path] = path.read_text(encoding="utf-8")
                item_storage.set_state(it, "handed_off", {"to": "external", "handoff": hid}, "user")
                it["updated"] = item_storage.now_iso()
                item_storage.st.write_item(path, it)
                item_storage.touch_batch(it)
            item_storage.reindex_paths(originals)
            yield
        except BaseException:
            for path, original in originals.items():
                item_storage.write_text_atomic(path, original)
            item_storage.reindex_paths(originals)
            raise


def mark_external(hid: str, uids: list[str]) -> None:
    if uids:
        set_work(uids, "handed_off", to="external", handoff=hid, by="user")


def describe(
    hid: str,
    text: str | None = None,
    *,
    url: str | None = None,
    ttl_minutes: int | None = None,
    expires_at: str | None = None,
) -> dict:
    note = handoff_dir() / f"{hid}.md"
    if text is None:
        try:
            text = note.read_text(encoding="utf-8")
        except FileNotFoundError:
            raise CliError("no_handoff", f"no hand-off note {hid}") from None
    fm = front_matter(text)
    uids = fm.get("items") or []
    body = strip_front_matter(text)
    ids = re.findall(r"^## \d+\. (\S+) · ", body, re.M) or uids
    lang = fm.get("lang") if fm.get("lang") in T else "en"
    out = {
        "ok": True,
        "id": hid,
        "path": str(note),
        "instruction": instruction(lang, ids, note, url=url, expires_at=expires_at),
        "full": body,
        "items": uids,
    }
    if url:
        out["url"] = url
        out["ttl_minutes"] = ttl_minutes
        out["expires_at"] = expires_at
    return out


def emit(obj: dict) -> None:
    print(json.dumps(obj, ensure_ascii=False), flush=True)


def fail(code: str, msg: str, exit_code: int = 1):
    emit({"ok": False, "error": msg, "code": code})
    print(f"ERROR: {msg}", file=sys.stderr, flush=True)
    sys.exit(exit_code)


class _Parser(argparse.ArgumentParser):
    def error(self, message):
        fail("bad_args", message)


def create_team(refs: list[str], team_in: dict, lang: str | None = None, mark: bool = False) -> dict:
    """Create a cloud hand-off via Team Server POST /api/v1/handoff (presigned OSS URLs only, zero local paths)."""
    import team_client  # noqa: PLC0415

    server_url = str(team_in.get("server_url") or os.environ.get("YAPPER_TEAM_SERVER_URL")
                     or os.environ.get("BLURT_TEAM_SERVER_URL") or "").strip()
    access_token = str(team_in.get("access_token") or os.environ.get("YAPPER_TEAM_TOKEN")
                       or os.environ.get("BLURT_TEAM_TOKEN") or "").strip()
    if not server_url or not access_token:
        raise CliError("auth", "team_stdin requires server_url and access_token")
    uids: list[str] = []
    seen: set[str] = set()
    for r in refs:
        uid = r.strip()
        if not re.fullmatch(r"[0-9A-HJKMNP-TV-Z]{26}", uid):
            uid = str(item(r)["uid"])
        if uid not in seen:
            seen.add(uid)
            uids.append(uid)
    if not uids:
        raise CliError("bad_args", "no items")
    ttl = team_in.get("ttl_minutes")
    try:
        client = team_client.TeamClient(server_url, access_token, timeout=60.0)
        res = client.create_handoff(uids, lang=ui_lang(lang), mark=mark,
                                    ttl_minutes=int(ttl) if ttl else None)
    except team_client.TeamError as e:
        raise CliError(e.code, str(e)) from None
    res.setdefault("ok", True)
    res.setdefault("path", res.get("url") or "")
    return res


def main(argv: list[str] | None = None) -> None:
    p = _Parser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True, parser_class=_Parser)
    s = sub.add_parser("create")
    s.add_argument("--items", nargs="+", required=True, metavar="REF")
    s.add_argument("--lang", choices=["en", "zh", "zh-Hans"])
    s.add_argument("--to", choices=["external"], default="external", help="(the only one; accepted for old callers)")
    s.add_argument("--mark", action="store_true")
    s.add_argument("--oss-stdin", action="store_true", help="Read OSS credentials JSON from stdin")
    s.add_argument("--team-stdin", action="store_true", help="Read Team Server credentials JSON from stdin")
    s = sub.add_parser("get")
    s.add_argument("id")
    a = p.parse_args(argv)
    try:
        if a.cmd == "create":
            if a.team_stdin:
                raw = read_stdin_utf8().strip()
                team_in = {}
                if raw:
                    try:
                        team_in = json.loads(raw)
                    except ValueError as e:
                        fail("bad_args", f"invalid Team stdin JSON: {e}")
                emit(create_team(a.items, team_in if isinstance(team_in, dict) else {}, a.lang, a.mark))
                return
            oss_override = None
            if a.oss_stdin:
                raw = read_stdin_utf8().strip()
                if raw:
                    try:
                        oss_override = json.loads(raw)
                    except ValueError as e:
                        fail("bad_args", f"invalid OSS stdin JSON: {e}")
            emit(create(a.items, a.lang, a.to, a.mark, oss_override=oss_override))
        else:
            if not re.fullmatch(r"H-\d{4,}", a.id):
                fail("bad_args", "a hand-off id looks like H-0012")
            emit(describe(a.id))
    except CliError as e:
        fail(e.code, str(e), 3 if e.code == "locked" else 1)
    except jobs.JobError as e:
        fail(e.code, str(e), 3 if e.code == "locked" else 1)


if __name__ == "__main__":
    main()
