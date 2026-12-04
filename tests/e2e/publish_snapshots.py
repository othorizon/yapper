#!/usr/bin/env python3
"""Collect E2E screenshots from CI artifacts, render README.md, push to the
snapshot repository, and write a rich GitHub Actions Job Summary.

Uses only the Python standard library so it runs with zero install overhead.
"""

from __future__ import annotations

import argparse
import dataclasses
import html
import json
import os
import re
import shutil
import struct
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path
from typing import Iterable
from urllib.parse import quote


IMAGE_EXTENSIONS = {".png", ".jpg", ".jpeg", ".webp", ".gif"}


@dataclasses.dataclass(frozen=True)
class PlatformSpec:
    key: str
    artifact_name: str
    label: str
    short_label: str


PLATFORMS: tuple[PlatformSpec, ...] = (
    PlatformSpec(
        key="admin",
        artifact_name="e2e-admin-screenshots",
        label="Admin & Cloud API (Ubuntu)",
        short_label="admin",
    ),
    PlatformSpec(
        key="windows",
        artifact_name="e2e-windows-screenshots",
        label="Desktop (Windows)",
        short_label="win",
    ),
    PlatformSpec(
        key="macos",
        artifact_name="e2e-macos-screenshots",
        label="Desktop (macOS)",
        short_label="mac",
    ),
)


@dataclasses.dataclass
class ScreenshotItem:
    file: str
    description: str
    source_path: Path
    size_bytes: int
    width: int | None = None
    height: int | None = None
    from_manifest: bool = True


@dataclasses.dataclass
class PlatformReport:
    spec: PlatformSpec
    job_result: str
    manifest_found: bool
    manifest_ok: bool | None
    screenshots: list[ScreenshotItem]
    manifest_source: Path | None = None


@dataclasses.dataclass
class RunMetadata:
    source_repo: str
    snapshot_repo: str
    server_url: str
    run_id: str
    run_number: str
    run_attempt: str
    sha: str
    ref_name: str
    event_name: str
    pr_number: str
    actor: str
    generated_at: str
    snapshot_branch: str = "main"

    @property
    def short_sha(self) -> str:
        return self.sha[:7] if self.sha else "unknown"

    @property
    def run_url(self) -> str:
        if not (self.server_url and self.source_repo and self.run_id):
            return ""
        base = f"{self.server_url.rstrip('/')}/{self.source_repo}/actions/runs/{self.run_id}"
        if self.run_attempt:
            return f"{base}/attempts/{self.run_attempt}"
        return base

    @property
    def commit_url(self) -> str:
        if not (self.server_url and self.source_repo and self.sha):
            return ""
        return f"{self.server_url.rstrip('/')}/{self.source_repo}/commit/{self.sha}"

    @property
    def pr_url(self) -> str:
        if not (self.server_url and self.source_repo and self.pr_number):
            return ""
        return f"{self.server_url.rstrip('/')}/{self.source_repo}/pull/{self.pr_number}"


def read_image_dimensions(path: Path) -> tuple[int | None, int | None]:
    """Read PNG width/height from the IHDR header without external dependencies."""
    try:
        with path.open("rb") as fh:
            header = fh.read(24)
    except OSError:
        return None, None
    if len(header) >= 24 and header[:8] == b"\x89PNG\r\n\x1a\n" and header[12:16] == b"IHDR":
        width, height = struct.unpack(">II", header[16:24])
        return width, height
    return None, None


def format_size(size_bytes: int) -> str:
    if size_bytes >= 1024 * 1024:
        return f"{size_bytes / (1024 * 1024):.1f} MB"
    if size_bytes >= 1024:
        return f"{size_bytes / 1024:.0f} KB"
    return f"{size_bytes} B"


def humanize_filename(filename: str) -> str:
    stem = Path(filename).stem
    cleaned = re.sub(r"[-_]+", " ", stem).strip()
    return cleaned or filename


def status_badge(result: str) -> str:
    normalized = (result or "unknown").lower()
    mapping = {
        "success": "✅ Passed",
        "failure": "❌ Failed",
        "cancelled": "⚪ Cancelled",
        "skipped": "⏭️ Skipped",
    }
    return mapping.get(normalized, f"❔ {normalized}")


def short_status(result: str) -> str:
    normalized = (result or "unknown").lower()
    mapping = {
        "success": "ok",
        "failure": "fail",
        "cancelled": "cancel",
        "skipped": "skip",
    }
    return mapping.get(normalized, normalized)


def github_heading_anchor(title: str) -> str:
    """Compute the GitHub Markdown heading slug for in-document navigation."""
    lowered = title.strip().lower()
    cleaned = re.sub(r"[^\w\s-]", "", lowered)
    return cleaned.replace(" ", "-")


def collect_platform_report(
    artifacts_dir: Path,
    spec: PlatformSpec,
    job_result: str,
) -> PlatformReport:
    """Locate manifest.json and screenshot images recursively inside an artifact directory."""
    artifact_root = artifacts_dir / spec.artifact_name
    if not artifact_root.exists():
        # Also allow callers to pass a flat directory keyed by spec.key (e.g. admin/).
        alt_root = artifacts_dir / spec.key
        if alt_root.exists():
            artifact_root = alt_root
        else:
            return PlatformReport(
                spec=spec,
                job_result=job_result,
                manifest_found=False,
                manifest_ok=None,
                screenshots=[],
            )

    manifest_candidates = sorted(
        p for p in artifact_root.rglob("manifest.json") if p.is_file()
    )
    manifest_path = manifest_candidates[0] if manifest_candidates else None

    image_files: dict[str, Path] = {}
    for candidate in sorted(artifact_root.rglob("*")):
        if candidate.is_file() and candidate.suffix.lower() in IMAGE_EXTENSIONS:
            # Prefer shallowest / first deterministic match if duplicate names exist.
            image_files.setdefault(candidate.name, candidate)

    screenshots: list[ScreenshotItem] = []
    seen_files: set[str] = set()
    manifest_ok: bool | None = None

    if manifest_path is not None:
        try:
            payload = json.loads(manifest_path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            payload = None

        if isinstance(payload, dict):
            if "ok" in payload:
                manifest_ok = bool(payload["ok"])
            raw_entries = payload.get("screenshots")
            if isinstance(raw_entries, list):
                for entry in raw_entries:
                    if not isinstance(entry, dict):
                        continue
                    raw_file = str(entry.get("file", "")).strip()
                    if not raw_file:
                        continue
                    filename = Path(raw_file).name
                    img_path = manifest_path.parent / raw_file
                    if not img_path.is_file():
                        img_path = image_files.get(filename)
                    if img_path is None or not img_path.is_file():
                        continue
                    if filename in seen_files:
                        continue
                    seen_files.add(filename)
                    width, height = read_image_dimensions(img_path)
                    description = str(entry.get("description") or "").strip() or humanize_filename(filename)
                    screenshots.append(
                        ScreenshotItem(
                            file=filename,
                            description=description,
                            source_path=img_path,
                            size_bytes=img_path.stat().st_size,
                            width=width,
                            height=height,
                            from_manifest=True,
                        )
                    )

    # Also collect any screenshots not listed in manifest.json (e.g. partial runs or failure captures).
    for filename in sorted(image_files):
        if filename in seen_files:
            continue
        img_path = image_files[filename]
        width, height = read_image_dimensions(img_path)
        screenshots.append(
            ScreenshotItem(
                file=filename,
                description=humanize_filename(filename),
                source_path=img_path,
                size_bytes=img_path.stat().st_size,
                width=width,
                height=height,
                from_manifest=False,
            )
        )

    return PlatformReport(
        spec=spec,
        job_result=job_result,
        manifest_found=manifest_path is not None,
        manifest_ok=manifest_ok,
        screenshots=screenshots,
        manifest_source=manifest_path,
    )


def render_screenshot_grid(
    screenshots: list[ScreenshotItem],
    url_builder,
    columns: int = 2,
    img_width: int = 460,
) -> list[str]:
    """Render screenshots in a clean HTML table grid supported by GitHub README & Job Summary."""
    lines: list[str] = ["<table>"]
    for idx in range(0, len(screenshots), columns):
        row = screenshots[idx : idx + columns]
        lines.append("  <tr>")
        for shot in row:
            src = html.escape(url_builder(shot.file), quote=True)
            alt = html.escape(shot.description, quote=True)
            desc = html.escape(shot.description)
            fname = html.escape(shot.file)
            meta_parts = [f"<code>{fname}</code>"]
            if shot.width and shot.height:
                meta_parts.append(f"{shot.width}×{shot.height}")
            meta_parts.append(format_size(shot.size_bytes))
            if not shot.from_manifest:
                meta_parts.append("unlisted")
            meta_line = " · ".join(meta_parts)
            lines.append(
                f'    <td valign="top" width="50%">'
                f'<a href="{src}"><img src="{src}" alt="{alt}" width="{img_width}" /></a>'
                f"<br /><strong>{desc}</strong>"
                f"<br /><sub>{meta_line}</sub>"
                f"</td>"
            )
        if len(row) < columns:
            for _ in range(columns - len(row)):
                lines.append('    <td width="50%"></td>')
        lines.append("  </tr>")
    lines.append("</table>")
    return lines


def render_readme(reports: list[PlatformReport], meta: RunMetadata) -> str:
    total_shots = sum(len(r.screenshots) for r in reports)
    lines: list[str] = [
        "# Yapper E2E Verification Snapshots",
        "",
        "Automated visual snapshots captured by the E2E verification workflow in "
        f"[`{meta.source_repo}`]({meta.server_url.rstrip('/')}/{meta.source_repo}).",
        "",
        "## Run Info",
        "",
        "| Field | Value |",
        "| :--- | :--- |",
    ]

    if meta.commit_url:
        lines.append(f"| **Source Commit** | [`{meta.short_sha}`]({meta.commit_url}) (`{meta.sha}`) |")
    elif meta.sha:
        lines.append(f"| **Source Commit** | `{meta.sha}` |")

    ref_display = f"`{meta.ref_name}`" if meta.ref_name else "—"
    if meta.pr_url:
        ref_display = f"[PR #{meta.pr_number}]({meta.pr_url}) ({ref_display})"
    lines.append(f"| **Ref / PR** | {ref_display} |")

    if meta.run_url:
        run_label = f"#{meta.run_number}" if meta.run_number else meta.run_id
        lines.append(f"| **Workflow Run** | [{run_label} (`{meta.run_id}`)]({meta.run_url}) |")
    elif meta.run_id:
        lines.append(f"| **Workflow Run** | `{meta.run_id}` |")

    lines.append(f"| **Event / Actor** | `{meta.event_name or 'unknown'}` by `{meta.actor or 'unknown'}` |")
    lines.append(f"| **Captured At (UTC)** | `{meta.generated_at}` |")
    lines.append(f"| **Total Screenshots** | {total_shots} |")
    lines.append("")

    lines.extend(
        [
            "## Platform Overview",
            "",
            "| Platform | Job Result | Manifest | Screenshots |",
            "| :--- | :--- | :--- | ---: |",
        ]
    )
    for report in reports:
        anchor = github_heading_anchor(report.spec.label)
        manifest_text = "present" if report.manifest_found else "missing"
        lines.append(
            f"| [{report.spec.label}](#{anchor}) | {status_badge(report.job_result)} "
            f"| `{manifest_text}` | {len(report.screenshots)} |"
        )
    lines.append("")

    for report in reports:
        lines.append(f"## {report.spec.label}")
        lines.append("")
        status_line = f"**Status:** {status_badge(report.job_result)} · **Screenshots:** {len(report.screenshots)}"
        if not report.manifest_found and report.screenshots:
            status_line += " · *(partial capture: `manifest.json` was not written before the job ended)*"
        lines.append(status_line)
        lines.append("")
        if not report.screenshots:
            lines.append("_No screenshots captured for this platform in this run. Inspect the workflow artifact logs for details._")
            lines.append("")
            continue

        grid_lines = render_screenshot_grid(
            report.screenshots,
            url_builder=lambda fname, key=report.spec.key: f"./{key}/{quote(fname)}",
        )
        lines.extend(grid_lines)
        lines.append("")

    return "\n".join(lines).rstrip() + "\n"


def render_job_summary(
    reports: list[PlatformReport],
    meta: RunMetadata,
    snapshot_sha: str | None,
    skip_reason: str | None = None,
) -> str:
    total_shots = sum(len(r.screenshots) for r in reports)
    lines: list[str] = ["## E2E Visual Verification Report", ""]

    if snapshot_sha:
        repo_base = f"{meta.server_url.rstrip('/')}/{meta.snapshot_repo}"
        tree_url = f"{repo_base}/tree/{snapshot_sha}"
        commit_url = f"{repo_base}/commit/{snapshot_sha}"
        lines.extend(
            [
                f"- **Full Screenshot Report (README):** [{meta.snapshot_repo} @ `{snapshot_sha[:7]}`]({tree_url})",
                f"- **Visual Image Diff vs Previous CI:** [Compare commit `{snapshot_sha[:7]}`]({commit_url})",
                f"- **Total Screenshots Captured:** {total_shots}",
                "",
            ]
        )
    else:
        reason = skip_reason or "Snapshot repository publish was skipped."
        lines.extend(
            [
                f"> ℹ️ {reason}",
                f"> Total screenshots collected across artifacts: **{total_shots}** (available in the workflow Artifacts section below).",
                "",
            ]
        )

    lines.extend(
        [
            "| Platform | Job Result | Manifest | Screenshots |",
            "| :--- | :--- | :--- | ---: |",
        ]
    )
    for report in reports:
        manifest_text = "present" if report.manifest_found else "missing"
        lines.append(
            f"| {report.spec.label} | {status_badge(report.job_result)} | `{manifest_text}` | {len(report.screenshots)} |"
        )
    lines.append("")

    if snapshot_sha:
        raw_base = f"https://raw.githubusercontent.com/{meta.snapshot_repo}/{snapshot_sha}"
        for report in reports:
            if not report.screenshots:
                continue
            open_attr = " open" if report.job_result == "failure" or total_shots <= 18 else ""
            lines.append(
                f"<details{open_attr}><summary><strong>{html.escape(report.spec.label)}</strong> "
                f"({len(report.screenshots)} screenshots · {status_badge(report.job_result)})</summary>"
            )
            lines.append("")
            lines.extend(
                render_screenshot_grid(
                    report.screenshots,
                    url_builder=lambda fname, key=report.spec.key: f"{raw_base}/{key}/{quote(fname)}",
                    columns=2,
                    img_width=420,
                )
            )
            lines.append("")
            lines.append("</details>")
            lines.append("")
    else:
        for report in reports:
            if not report.screenshots:
                continue
            lines.append(f"### {report.spec.label}")
            for shot in report.screenshots:
                dims = f" ({shot.width}×{shot.height})" if shot.width and shot.height else ""
                lines.append(f"- `{shot.file}`{dims} — {shot.description}")
            lines.append("")

    return "\n".join(lines).rstrip() + "\n"


def write_snapshot_tree(
    target_repo_dir: Path,
    reports: list[PlatformReport],
    meta: RunMetadata,
) -> None:
    """Populate the snapshot repository working tree cleanly (replacing previous platform dirs)."""
    target_repo_dir.mkdir(parents=True, exist_ok=True)

    for report in reports:
        dest_dir = target_repo_dir / report.spec.key
        if dest_dir.exists():
            shutil.rmtree(dest_dir)
        dest_dir.mkdir(parents=True, exist_ok=True)

        if report.manifest_source is not None and report.manifest_source.is_file():
            shutil.copy2(report.manifest_source, dest_dir / "manifest.json")

        for shot in report.screenshots:
            shutil.copy2(shot.source_path, dest_dir / shot.file)

        # Keep empty platform directories tracked cleanly only if they have files; remove if empty.
        if not any(dest_dir.iterdir()):
            dest_dir.rmdir()

    readme_content = render_readme(reports, meta)
    (target_repo_dir / "README.md").write_text(readme_content, encoding="utf-8")

    metadata_payload = {
        "source_repo": meta.source_repo,
        "source_sha": meta.sha,
        "ref_name": meta.ref_name,
        "event_name": meta.event_name,
        "pr_number": meta.pr_number or None,
        "actor": meta.actor,
        "run_id": meta.run_id,
        "run_number": meta.run_number,
        "run_attempt": meta.run_attempt,
        "run_url": meta.run_url,
        "generated_at": meta.generated_at,
        "platforms": {
            r.spec.key: {
                "label": r.spec.label,
                "job_result": r.job_result,
                "manifest_found": r.manifest_found,
                "manifest_ok": r.manifest_ok,
                "screenshots": [
                    {
                        "file": s.file,
                        "description": s.description,
                        "size_bytes": s.size_bytes,
                        "width": s.width,
                        "height": s.height,
                        "from_manifest": s.from_manifest,
                    }
                    for s in r.screenshots
                ],
            }
            for r in reports
        },
    }
    (target_repo_dir / "metadata.json").write_text(
        json.dumps(metadata_payload, indent=2, ensure_ascii=False) + "\n",
        encoding="utf-8",
    )


def build_commit_message(reports: list[PlatformReport], meta: RunMetadata) -> str:
    total_shots = sum(len(r.screenshots) for r in reports)
    status_summary = " ".join(f"{r.spec.short_label}:{short_status(r.job_result)}" for r in reports)
    ref_part = f"PR #{meta.pr_number}" if meta.pr_number else (meta.ref_name or "detached")
    run_tag = f"run #{meta.run_number}" if meta.run_number else f"run {meta.run_id or 'local'}"
    subject = f"e2e: {run_tag} ({ref_part} @ {meta.short_sha}) [{status_summary}] ({total_shots} screenshots)"

    body_lines = [
        f"Source repo: {meta.source_repo}",
        f"Source commit: {meta.commit_url or meta.sha}",
        f"Ref: {meta.ref_name or 'unknown'}",
        f"Event: {meta.event_name or 'unknown'}",
        f"Actor: {meta.actor or 'unknown'}",
    ]
    if meta.pr_url:
        body_lines.append(f"Pull request: {meta.pr_url}")
    if meta.run_url:
        body_lines.append(f"Workflow run: {meta.run_url}")
    body_lines.append(
        "Results: " + ", ".join(f"{r.spec.key}={r.job_result}({len(r.screenshots)})" for r in reports)
    )
    return subject + "\n\n" + "\n".join(body_lines) + "\n"


def run_git(repo_dir: Path, args: list[str], check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", *args],
        cwd=str(repo_dir),
        text=True,
        capture_output=True,
        check=check,
    )


def commit_and_push_snapshots(
    target_repo_dir: Path,
    reports: list[PlatformReport],
    meta: RunMetadata,
    *,
    do_push: bool,
    max_retries: int = 3,
    git_user_name: str = "github-actions[bot]",
    git_user_email: str = "41898282+github-actions[bot]@users.noreply.github.com",
) -> str:
    """Write snapshot tree, commit it, and optionally push with conflict-free retry."""
    run_git(target_repo_dir, ["config", "user.name", git_user_name])
    run_git(target_repo_dir, ["config", "user.email", git_user_email])

    branch = meta.snapshot_branch
    commit_message = build_commit_message(reports, meta)

    last_error = ""
    attempts = max_retries if do_push else 1

    for attempt in range(1, attempts + 1):
        if attempt > 1:
            # Avoid binary PNG / README merge conflicts by resetting to latest remote HEAD
            # and re-materializing our snapshot tree cleanly on top of it.
            run_git(target_repo_dir, ["fetch", "--depth=1", "origin", branch])
            run_git(target_repo_dir, ["reset", "--hard", f"origin/{branch}"])
            run_git(target_repo_dir, ["clean", "-fd"])

        write_snapshot_tree(target_repo_dir, reports, meta)
        run_git(target_repo_dir, ["add", "-A"])

        status = run_git(target_repo_dir, ["status", "--porcelain"]).stdout.strip()
        if status:
            run_git(target_repo_dir, ["commit", "-m", commit_message])
        else:
            # Always record a commit even if files happen to be identical so git history tracks the run.
            run_git(target_repo_dir, ["commit", "--allow-empty", "-m", commit_message])

        commit_sha = run_git(target_repo_dir, ["rev-parse", "HEAD"]).stdout.strip()

        if not do_push:
            return commit_sha

        push_res = run_git(target_repo_dir, ["push", "origin", f"HEAD:{branch}"], check=False)
        if push_res.returncode == 0:
            return commit_sha

        last_error = (push_res.stderr or push_res.stdout).strip()
        print(
            f"[publish_snapshots] git push attempt {attempt}/{attempts} failed: {last_error}",
            file=sys.stderr,
        )

    raise RuntimeError(f"Failed to push snapshots after {attempts} attempts: {last_error}")


def parse_args(argv: Iterable[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Publish E2E screenshots to a GitHub snapshot repository.")
    parser.add_argument("--artifacts-dir", type=Path, required=True, help="Directory containing downloaded E2E artifacts")
    parser.add_argument("--target-repo-dir", type=Path, help="Local checkout of the snapshot repository")
    parser.add_argument("--summary-file", type=Path, default=None, help="Path to write GitHub Step Summary markdown")
    parser.add_argument("--push", action="store_true", help="Push commit to origin in --target-repo-dir")
    parser.add_argument("--commit-only", action="store_true", help="Commit locally to --target-repo-dir without pushing")
    parser.add_argument("--skip-reason", default="", help="Reason publishing was skipped (when no --target-repo-dir)")
    parser.add_argument("--max-retries", type=int, default=3, help="Max git push retry attempts on non-fast-forward")

    parser.add_argument("--source-repo", default=os.environ.get("GITHUB_REPOSITORY", "othorizon/yapper"))
    parser.add_argument("--snapshot-repo", default=os.environ.get("E2E_SNAPSHOT_REPO", "othorizon/yapper-e2e-snapshots"))
    parser.add_argument("--snapshot-branch", default=os.environ.get("E2E_SNAPSHOT_BRANCH", "main"))
    parser.add_argument("--server-url", default=os.environ.get("GITHUB_SERVER_URL", "https://github.com"))
    parser.add_argument("--run-id", default=os.environ.get("GITHUB_RUN_ID", ""))
    parser.add_argument("--run-number", default=os.environ.get("GITHUB_RUN_NUMBER", ""))
    parser.add_argument("--run-attempt", default=os.environ.get("GITHUB_RUN_ATTEMPT", ""))
    parser.add_argument("--sha", default=os.environ.get("GITHUB_SHA", ""))
    parser.add_argument("--ref-name", default=os.environ.get("GITHUB_REF_NAME", ""))
    parser.add_argument("--event-name", default=os.environ.get("GITHUB_EVENT_NAME", ""))
    parser.add_argument("--pr-number", default=os.environ.get("PR_NUMBER", ""))
    parser.add_argument("--actor", default=os.environ.get("GITHUB_ACTOR", ""))
    parser.add_argument("--admin-result", default=os.environ.get("E2E_ADMIN_RESULT", "unknown"))
    parser.add_argument("--windows-result", default=os.environ.get("E2E_WINDOWS_RESULT", "unknown"))
    parser.add_argument("--macos-result", default=os.environ.get("E2E_MACOS_RESULT", "unknown"))
    parser.add_argument("--generated-at", default="")
    return parser.parse_args(list(argv) if argv is not None else None)


def main(argv: Iterable[str] | None = None) -> int:
    args = parse_args(argv)
    generated_at = args.generated_at or datetime.now(timezone.utc).strftime("%Y-%m-%d %H:%M:%S UTC")

    meta = RunMetadata(
        source_repo=args.source_repo,
        snapshot_repo=args.snapshot_repo,
        server_url=args.server_url,
        run_id=args.run_id,
        run_number=args.run_number,
        run_attempt=args.run_attempt,
        sha=args.sha,
        ref_name=args.ref_name,
        event_name=args.event_name,
        pr_number=args.pr_number,
        actor=args.actor,
        generated_at=generated_at,
        snapshot_branch=args.snapshot_branch,
    )

    result_by_key = {
        "admin": args.admin_result,
        "windows": args.windows_result,
        "macos": args.macos_result,
    }
    reports = [
        collect_platform_report(args.artifacts_dir, spec, result_by_key[spec.key])
        for spec in PLATFORMS
    ]

    snapshot_sha: str | None = None
    skip_reason = args.skip_reason or None

    all_cancelled = all((r.job_result or "").lower() == "cancelled" for r in reports)
    total_shots = sum(len(r.screenshots) for r in reports)

    if args.target_repo_dir is not None and not skip_reason:
        if all_cancelled and total_shots == 0:
            skip_reason = "All upstream E2E jobs were cancelled with no screenshots; skipped pushing to snapshot repo."
        elif args.push or args.commit_only:
            snapshot_sha = commit_and_push_snapshots(
                args.target_repo_dir,
                reports,
                meta,
                do_push=bool(args.push),
                max_retries=args.max_retries,
            )
            print(f"[publish_snapshots] Committed snapshot {snapshot_sha} ({total_shots} screenshots)")
        else:
            write_snapshot_tree(args.target_repo_dir, reports, meta)
            print(f"[publish_snapshots] Wrote snapshot tree to {args.target_repo_dir} ({total_shots} screenshots)")

    summary_md = render_job_summary(reports, meta, snapshot_sha, skip_reason=skip_reason)
    summary_path = args.summary_file
    if summary_path is None and os.environ.get("GITHUB_STEP_SUMMARY"):
        summary_path = Path(os.environ["GITHUB_STEP_SUMMARY"])

    if summary_path is not None:
        summary_path.parent.mkdir(parents=True, exist_ok=True)
        with summary_path.open("a", encoding="utf-8") as fh:
            fh.write(summary_md)
        print(f"[publish_snapshots] Wrote summary to {summary_path}")
    else:
        print(summary_md)

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
