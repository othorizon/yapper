# Install paths and agents (2026-10-31)

How people get Blurt, how it gets into their agents, how they start it there, and what needs a restart. Checked on
this Mac (Claude Code 2.1.259, Codex 0.165.0, Kimi Code 0.36.0, OpenCode 1.1.56, Grok 1.0.70, WorkBuddy 5.5.1, Cursor
installed; Gemini CLI and CodeBuddy Code not installed) with every install and connect run in a scratch `HOME`
(plus `CLAUDE_CONFIG_DIR`, `CODEX_HOME`, `KIMI_CODE_HOME`); the user's own agent configs were not touched.

## The three paths

| Path | Who | Command | What it installs | Checked |
|---|---|---|---|---|
| A. App | people | [Blurt.dmg](https://github.com/AGIHunt/blurt/releases/latest/download/Blurt.dmg) → drag to Applications | the app; its skill copy goes to `~/.blurt/skill` at launch | dmg = the release `install.sh` downloads |
| B. Agent or terminal | anyone with a shell | `curl -fsSL https://blurt.work/install.sh \| sh` | same as A, then opens it | `BLURT_INSTALL_DIR=<scratch>`: downloaded 1.0.6, `spctl` passed, copied with its bundled skill; deployed script = repo script |
| C. Source, no app | developers | `npx skills add AGIHunt/blurt -g` or Claude Code `/plugin marketplace add AGIHunt/blurt` + `/plugin install blurt@blurt` | the skill (the plugin also the MCP server and a SessionEnd hook); the first "start blurt" builds the app into `~/Applications` | both run in a scratch HOME |

After A or B, connecting an agent is a separate step: *Settings → Agents → Connect…* (preview, then apply), or the
agent runs `uv run ~/.blurt/skill/scripts/agents.py install <id> [--dry-run]` (the steps are in `site/llms.txt`).

Findings that changed the docs:
- `npx skills add AGIHunt/blurt` without `-g` installs into the **current project** (`./.agents/skills`,
  `./.claude/skills`), not for the user. Run by an agent, it also picks every agent it knows. `-g -y` without `-a`
  wrote the skill into 55 agent folders in an empty HOME. The docs now say `-g`, and `-a claude-code -a codex` to choose.
- `/plugin marketplace add` alone installs nothing: `/plugin install blurt@blurt` is the second step (CLI:
  `claude plugin marketplace add AGIHunt/blurt` and `claude plugin install blurt@blurt`, both checked;
  `claude plugin validate` passes on the repo, with one warning: the marketplace has no description).
- llms.txt called the download "the v1.0.0 release"; it is the latest release.
- Nothing told the user that a connected agent needs a new session. The Connect sheet now says so after it connects
  (`install.next`).

## Which agent, how it is connected

| Agent | Skill folder | MCP server | Connect from the app | Headless organizing |
|---|---|---|---|---|
| Claude Code | `~/.claude/skills/blurt` | `claude mcp add --scope user` | yes (run) | yes |
| Codex | `~/.agents/skills/blurt` | `codex mcp add` → `$CODEX_HOME/config.toml` | yes (run) | yes |
| Gemini CLI | `~/.agents/skills/blurt` (alias of `~/.gemini/skills`) | `gemini mcp add --scope user` | yes (docs) | yes |
| Kimi Code | `~/.agents/skills/blurt` | `$KIMI_CODE_HOME/mcp.json` | yes (run) | yes |
| OpenCode | `~/.config/opencode/skills/blurt` | `~/.config/opencode/opencode.json` | yes (run) | yes |
| Grok | `~/.agents/skills/blurt` | `grok mcp add` | yes (run) | yes |
| CodeBuddy Code (new) | `~/.codebuddy/skills/blurt` | `~/.codebuddy/mcp.json` | yes (docs; CLI not installed here) | no (connect only) |
| WorkBuddy (new) | `~/.workbuddy/skills/blurt` | `~/.workbuddy/mcp.json`, uv by full path | yes (paths read from the app) | no (desktop app) |
| Cursor (new) | `~/.agents/skills/blurt` (Cursor also reads `~/.claude/skills`) | `~/.cursor/mcp.json`, uv by full path | yes (docs) | no (desktop app) |
| ZCode | — | — | by hand in ZCode's settings | no |
| Others (Qoder, Trae, Windsurf, Cline, Qwen Code…) | `npx skills add AGIHunt/blurt -g -a <agent>` | the agent's own MCP settings: `uv run --script ~/.blurt/skill/scripts/mcp_server.py` | no | no |

"run" = connected for real in a scratch HOME with the real CLI (`agents.py install <id>`, twice: the second run
reports everything as already there). "docs" = paths from the agent's documentation. WorkBuddy's paths come from
its app bundle (`~/.workbuddy/skills/<name>/SKILL.md`, `~/.workbuddy/mcp.json` with `mcpServers`, a file watcher on
it); whether it follows a symlinked skill folder is not verified.

Every MCP entry names uv by its absolute path (`{uv}` in agents.json; `agents.py uv_path`: PATH, else
`$BLURT_HOME/bin/uv`). The agent starts the server itself: desktop apps (Cursor, WorkBuddy) without the login shell's
PATH, and on Windows / Linux the app installs uv into `$BLURT_HOME/bin` (setup.rs `install_uv`), which is on the app's
PATH only — a Windows user's Codex could not start a `uv` entry. Connect checks what is registered (`codex mcp get
blurt --json`, `claude mcp get blurt`) and writes an entry again when it doesn't name this uv and this
`mcp_server.py` (codex `mcp add` overwrites; claude needs `mcp remove` first); JSON configs are compared as before.
Checked 2026-11-11 with Codex 0.165.0 and Claude Code on this Mac, scratch homes: a bare-`uv` entry is rewritten,
the second Connect reports "exists". The headless codex run passes the same path (`{uv_json}`, a TOML string, so a
Windows path's backslashes survive `-c`).

### Codex on another model provider

A user who points Codex at another provider in `$CODEX_HOME/config.toml` (`model_provider = "<id>"` with
`[model_providers.<id>]`, as cc-switch and similar tools write it; or in the `[profiles.<name>]` a top-level
`profile` selects) has no ChatGPT login: `codex login status` prints "Not logged in" and exits 1 (Codex 0.165.0,
checked). Blurt used to show "not logged in · run codex login" and skip Codex. agents.json `status.provider_toml` now
makes any provider other than `openai` "configured" (usable, can't verify the key), and hides Codex's
`models_cache.json` (OpenAI's list) so a cards run keeps the config's model instead of OpenAI's cheap one.

### Windows

- Skill folder: a directory junction, not a symlink. `symlink_to` needs Developer Mode or admin (WinError 1314);
  `_winapi.CreateJunction` needs neither. Where no junction can be made, a copy marked `.blurt-skill-copy`, brought
  up to date by every later Connect. A junction to this skill counts as installed; to anything else, a conflict.
  Connect reports it as `symlink` with `kind: junction | copy`.
- MCP: uv by its full path (above).
- npm shims: `unshim()` swaps a `.cmd` shim for the native program it runs (`"%dp0%\…\claude.exe" %*`). A
  JavaScript CLI's shim (Codex's) also names a `"%dp0%\node.exe"`, which it uses when Node's global folder holds
  node.exe (portable Node, nvm-windows); that node.exe was taken for codex, so every probe and `mcp add` ran Node.
  Only a `.exe` the shim hands `%*` to counts now.

Checked 2026-11-11 on a GCP Windows Server 2022 VM (deleted after): portable Node 22.12 + Codex 0.165.0 from npm, uv
only in `$BLURT_HOME\bin` (not on PATH), the SSH user an admin. `tests/test_agents_windows.py` passes (junction,
copy fallback, a junction to another folder = conflict); `codex login status` prints "Not logged in" with or without
a DeepSeek `model_provider`, and `agents.py detect` gives `logged_out` without it and `configured` with it; a
bare-`uv` entry from `codex mcp add` is rewritten by Connect to `C:\…\bh\bin\uv.exe`, the second Connect reports
both parts "exists", `dir` shows `<JUNCTION> blurt`, and the registered command answers an MCP `initialize`. Not
checked there: a non-admin user without Developer Mode (the junction is used either way), Claude Code's or other
agents' Connect, and a real organising run.

## Starting a recording: path × agent

| | Claude Code | Codex | Others with skills |
|---|---|---|---|
| Natural language ("start blurt", "开始口喷", "录屏提 bug") | yes: the skill's description lists them | yes: implicit skill use by description | yes where the agent reads skills |
| Slash command | `/blurt` (personal skill, from A/B Connect or `npx -g`); `/blurt:blurt` from the plugin (newer Claude Code also takes the bare `/blurt`) | no: `/blurt` gives "Unrecognized command" (codex-rs `chat_composer.rs`); use `$blurt` or `/skills` | Cursor: `/blurt`; Gemini: `/skills` |
| What records | with the app: the app (`open blurt://record`, one click in the notch, the app's own Screen Recording); without: `record.py start` as a child of the agent's terminal | same; Codex's sandbox may ask before running `open` or `record.py` (not checked) | same |

## What needs a restart

| Change | Takes effect |
|---|---|
| Microphone, Accessibility, Input Monitoring for Blurt | right away |
| Screen Recording for Blurt | after Blurt restarts; Settings has *Restart Blurt* |
| Connect… (skill + MCP) | the agent's next session. Claude Code: a new MCP server loads at session start; a skill folder added mid-session needs `/reload-skills` or a new session (edits to an existing skill reload live). Codex: skills are detected live, MCP servers (config.toml) at start. Others: at session start |
| Blurt itself after Connect | never: the app runs `agents.py` each time |
| Claude Code plugin | `/plugin` in the session activates it when you close the menu; from another terminal, `/reload-plugins` or a new session |
| Recording via `record.py start` (no app) | Screen Recording goes to the terminal app hosting the agent, which must restart after it is allowed — this ends the agent session. With the app installed the skill now starts the recording in the app instead |

## Choices

- **One primary way per audience.** People: the Download button. An agent: the `curl … | sh` line. It is the same
  for every agent, needs no web fetch, and also works pasted into a terminal. The site and README stay with it.
  llms.txt carries the full agent steps (check the Mac, run it, hand permissions to the user, connect with the user's
  OK, ask for a new session). install.sh's last lines point the agent there. A natural-language line ("Install Blurt:
  follow https://blurt.work/llms.txt") works in agents that can fetch a URL (Claude Code, Codex with network); a bare
  "安装口喷鸡" doesn't, since the agent doesn't know Blurt yet.
- **Recording from an agent goes through the app when there is one.** Before, the skill always ran `record.py
  start`. On a Mac with the app, that runs the app's recorder binary as a child of Terminal, iTerm or Codex. macOS
  then asks for Screen Recording for that host, and it only works after the host restarts. `blurt://record` already
  existed with a one-click confirmation, so SKILL.md §1 now uses it when the app is installed.
- **New agents are connect-only.** CodeBuddy Code's CLI mirrors Claude Code's flags (`-p`, `--permission-mode`,
  `--allowedTools`). A least-privilege headless run, like Claude's, could be added once it is checked on a real install.

## Blurt Dev on macOS

Install the separately signed `Blurt Dev.app` in Applications. Its bundle ID is
`dev.blurt.recorder.dev`. Launch Services can open `blurt-dev://open` and
`blurt-dev-app://` for this app. Its bundle declares neither the release document types nor a
Services menu entry. Sparkle is omitted. Recording start and review notifications target the Dev
namespace, Spotlight uses `dev.blurt.items.dev`, and the helper process is named `blurt-dev-rec`.
Login, phone remote, dictation and global shortcuts start off. Enabling the phone remote advertises
`_blurt-dev._tcp`. Screen capture, microphone and other macOS permissions belong to the Dev app.

| Location or setting | Blurt Dev default |
| --- | --- |
| App settings, index, model downloads, job state, sockets and installed skill | `~/.blurt-dev` |
| Inbox and unassigned recordings | `~/Blurt Dev` |
| Project store, including a project also used by Blurt | `<project>/.blurt-dev` |
| Model and package caches | `~/.blurt-dev/cache` including `huggingface/hub`, `torch` and `uv` |
| Preferences and hotkey registry | `dev.blurt.recorder.dev`, `~/Library/Caches/dev.blurt.recorder.dev/hotkeys` |
| Received downloads | `~/Downloads/Blurt Dev` |
| External agent registration | Skill and MCP server named `blurt-dev` |
| Keychain services | `Blurt Dev Cloud Polish`, `Blurt Dev Cloud Speech`, `Blurt Dev Cloud Storage`, `Blurt Dev iPhone Remote`, `Blurt Dev Remote Viewer` |
| OSS | Off initially, prefix defaults to `blurt-dev` |

The app and bundled Python CLIs use `BLURT_DEV_HOME` and `BLURT_DEV_WORKSPACE` for explicit path
overrides. Keep overrides, manual exports and any configured OSS destination separate. Both editions
may select the same source project. Each writes its own hidden store. External agent programs still
use their own user accounts and settings files. Connecting an agent adds the Dev entry there.

A fresh Dev configuration starts with no cloud connections and skips the release legacy
credential migration. Home refresh and Settings connection state use readiness or noninteractive
Keychain metadata. Reading the secret is reserved for operations that use it. A closed Home
window stops its timer. An idle, disabled OSS store and unrelated script launches have no reason
to load speech keys. Real cloud tasks can request access to their own Dev service.

### Rebuild and sign

On the existing `macos-build` machine as its normal build user, run this from the complete
checkout, including its working changes. Use an unused numeric build number for each delivery.
The build needs Xcode, Python 3.10 or newer, OpenSSL 3 and the macOS disk image tools.

```sh
DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer \
BLURT_BUILD_NUMBER=1430 scripts/macos-dev/build.sh "$PWD/dist/macos"
```

The entry copies tracked and nonignored untracked skill files into a temporary Dev tree, builds
both release architectures via `record.py build`, then calls `scripts/dmg/make-dmg.sh`. For a
git-less export, copy the same files at their relative paths and set `BLURT_SOURCE_MANIFEST`
to the absolute path of the NUL-delimited output of `git ls-files -co --exclude-standard -z`.
The final file is created without replacing any existing file. The release packaging entry stays
available under its usual name.

The fixed local identity is **Blurt Dev Local Code Signing**. Public SHA-256 fingerprint
`9C3852457ED06001A36FD3F2D651A1845C495434F601DA291E0CE4950BF714A8`. SHA-1 for the macOS
certificate requirement is `42356A1548A0BF01DDE63E5983F823CF2F595421`. The app's designated
requirement pins its identifier and this leaf certificate. The DMG uses `dev.blurt.recorder.dev.dmg`
and pins the same leaf. The certificate expires on 2036-11-29 UTC.

The signing script reuses the build user's owner-only `~/Library/Application Support/Blurt Dev Signing/`.
The nonextractable key resides in its dedicated keychain. The local signing helper receives that
specific identity through Security.framework. Keep the directory, helper and access files on that
machine. Losing the identity requires creating a new identity and receiving new authorizations.
Running `scripts/macos-dev/sign.sh` on the initialized host prints the public SHA-1 fingerprint.
Signing or verification errors stop the build. Neither a trust installation nor an Apple account
is used. [Apple Security.framework signing interface](https://github.com/apple-oss-distributions/Security/blob/main/OSX/libsecurity_codesigning/lib/SecCodeSigner.h)

A private self-signed build has no Developer ID or Apple notarization. Check the delivered SHA-256
before installing it. When Gatekeeper blocks a verified download, use macOS's per-app Open Anyway
control in Privacy & Security if that control is available under your device policy.
