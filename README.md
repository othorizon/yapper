<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/app-icon-dark.png">
    <img src="assets/brand/app-icon-paper.png" width="120" alt="Yapper">
  </picture>
</p>
<h1 align="center">Yapper</h1>
<p align="center">
  <b>You yap. We type.</b><br>
  Self-hosted Team Workspace for voice, screenshots, and screen recordings.<br>
  <a href="README.zh-CN.md">中文</a> ·
  <a href="https://github.com/othorizon/yapper/releases">Releases</a> ·
  <a href="docs/design/team-cloud.md">Architecture</a> ·
  <a href="scripts/macos-release/README.md">macOS Packaging</a>
</p>

---

Yapper organizes your voice, screenshots, and screen recordings into cloud-synced items for your teammates and coding agents such as Claude Code, Codex, and Cursor.

Evolved from open-source Blurt into a **Team Cloud** edition, Yapper includes:
- A **self-hosted Go + PostgreSQL Team Server** (`server/`) with a built-in **Web Portal** (`web/apps/admin/`) for admins and members
- Desktop clients for **macOS** (native Swift, `Yapper.app`) and **Windows** (Tauri + React, `yapper`)
- Team-managed speech and AI services, member quotas, cloud sync, project and item sharing, agent instructions, and **Streamable HTTP MCP** (`/mcp`)

## What It Does

| Feature | Shortcut (macOS / Windows) | Description |
|---|---|---|
| **Dictation** | `Fn` / `Right Alt` | Speak in any app. Your words are transcribed, polished, and typed at the cursor. |
| **Snap** | `⌥A` / `Alt+Shift+A` | Select part of the screen, draw on it, add a voice note, and sync it to your Team Workspace. |
| **Voice Note** | `⌥V` / `Alt+Shift+V` | Record a quick voice note into your current project or Unassigned. |
| **Copy / Translate Text from Screen** | `⌥C`, `⌥T` / `Alt+Shift+C`, `Alt+Shift+T` | Copy or translate text you can't select in a screenshot, video, or terminal. |
| **Recording & Items** | `⌥R` / `Alt+Shift+R` | Talk while recording your screen. The server organizes the recording into items. |
| **Copy Instruction for Agent** | `⌘↩` / `Ctrl+Enter` | Once an item finishes syncing, copy an instruction you can paste into your coding agent. |
| **MCP Access** | — | Connect coding agents over MCP to read and update items. |

## Architecture

| Component | Path | Stack |
|---|---|---|
| **Team Server** | [`server/`](server/) | Go 1.24, Chi, PostgreSQL 17 (`pgx`), OIDC (PKCE), Alibaba Cloud OSS V4 presigning, Model Studio (DashScope) proxy, Streamable HTTP MCP |
| **Web Portal** | [`web/apps/admin/`](web/apps/admin/) | React 19 + Vite (embedded into the `blurt-server` binary via `server/internal/webui`) |
| **macOS Desktop App** | [`skills/blurt/recorder/macos/`](skills/blurt/recorder/macos/) | Native Swift (`dev.easyagentteam.yapper`, `~/.yapper/`) |
| **Windows Desktop App** | [`apps/desktop/`](apps/desktop/) + [`web/apps/desktop/`](web/apps/desktop/) | Tauri 2 (Rust) + React 19 + shared [`@blurt/review`](web/packages/review/) UI |
| **Shared Capture & Sync Scripts** | [`skills/blurt/scripts/`](skills/blurt/scripts/) | Python helper scripts bundled inside the desktop apps |

### How Team Cloud Works
- **Team Sign-In Required**: Desktop clients sign in to your Team Server via OIDC SSO (loopback PKCE). Member machines need no local API keys, OSS secrets, or offline model downloads.
- **Direct OSS Uploads**: Screenshots, audio, and recordings upload directly from clients to Alibaba Cloud OSS via server-signed OSS V4 presigned PUT and multipart URLs, isolated per user under `users/{user_id}/...`.
- **Project & Item Sharing**: Projects and items are private by default and support per-teammate **Can View** or **Can Edit** permissions, enforced across the REST API, agent instructions, presigned downloads, and MCP tools.
- **Voice Archival**: Audio and transcripts processed through the server are saved in your team's cloud storage for later review and search.
- **Local Isolation**: Yapper uses bundle ID `dev.easyagentteam.yapper`, the `yapper://` URL scheme, and `~/.yapper/` and `~/Yapper/` directories so it runs alongside upstream Blurt.

See [docs/design/team-cloud.md](docs/design/team-cloud.md) for the complete protocol and API specification.

## Quick Start: Self-Host the Team Server

### 1. Run with Docker (GHCR)

Published server images are available at `ghcr.io/othorizon/yapper-server`:

```bash
docker pull ghcr.io/othorizon/yapper-server:latest
```

With PostgreSQL 17 running, start the server with your environment variables:

```bash
docker run -d --name yapper-server -p 8080:8080 \
  -e PUBLIC_BASE_URL="https://yapper.yourcompany.com" \
  -e DATABASE_URL="postgres://blurt:password@postgres:5432/blurt_team?sslmode=disable" \
  -e JWT_SIGNING_KEY="change-me-to-a-long-random-secret" \
  -e ENCRYPTION_KEY="change-me-to-a-32-byte-secret" \
  -e OIDC_ISSUER_URL="https://sso.yourcompany.com" \
  -e OIDC_CLIENT_ID="your-oidc-client-id" \
  -e OIDC_CLIENT_SECRET="your-oidc-client-secret" \
  -e INITIAL_ADMIN_EMAILS="admin@yourcompany.com" \
  -e DASHSCOPE_API_KEY="sk-..." \
  -e OSS_REGION="cn-hangzhou" \
  -e OSS_ENDPOINT="https://oss-cn-hangzhou.aliyuncs.com" \
  -e OSS_BUCKET="your-yapper-bucket" \
  -e OSS_ACCESS_KEY_ID="..." \
  -e OSS_ACCESS_KEY_SECRET="..." \
  ghcr.io/othorizon/yapper-server:latest
```

> Configure your OIDC provider's callback URL as `https://yapper.yourcompany.com/auth/callback`. For local development without OIDC, set `DEV_LOCAL_AUTH_ENABLED=true`.
>
> Desktop app updates are read from `<OSS_PREFIX>/releases` in the same bucket (`releases` when `OSS_PREFIX` is empty). Set `OSS_RELEASES_PREFIX` to use another prefix. See [docs/design/updates.md](docs/design/updates.md).

### 2. Local Server Development

```bash
# Start local PostgreSQL 17 on port 54329
cd server && docker compose up -d postgres

# Build the embedded Web Portal
pnpm -C ../web install
pnpm -C ../web --filter @blurt/admin build
cp -r ../web/apps/admin/dist internal/webui/dist

# Run tests & start server
go test -race ./...
DEV_LOCAL_AUTH_ENABLED=true INITIAL_ADMIN_EMAILS=admin@example.com go run ./cmd/blurt-server
```

## Desktop Clients

### Install Prebuilt Releases

Download installers from [GitHub Releases](https://github.com/othorizon/yapper/releases):
- **macOS (13+, Universal Apple Silicon & Intel)**: `Yapper-<version>-<build>-universal.dmg`
- **Windows (10/11 x64)**: `Yapper_<version>_x64-setup.exe` or `.msi`

On first launch, enter your **Server Address** (such as `https://yapper.yourcompany.com`) and sign in to your team in the browser.

### Build from Source

**macOS**:
```bash
scripts/macos-release/build.sh --out "$PWD/dist/macos"
```
See [scripts/macos-release/README.md](scripts/macos-release/README.md) for code signing, Apple Developer ID notarization, and optional environment variables such as `YAPPER_DEFAULT_SERVER_URL`.

**Windows**:
```bash
pnpm -C web install
pnpm -C apps/desktop install
pnpm -C web --filter @blurt/overlays build
pnpm -C web --filter @blurt/desktop build
(cd crates/blurt-remote && cargo build --release --bin blurt-remote-service)
mkdir -p apps/desktop/src-tauri/binaries
cp crates/blurt-remote/target/release/blurt-remote-service.exe apps/desktop/src-tauri/binaries/
pnpm -C apps/desktop tauri build --bundles nsis,msi
```

## Connecting Coding Agents (Streamable HTTP MCP)

1. Open **Settings → Account → MCP Access** in the desktop app and click **New MCP Token** (or create an MCP token in the Web Portal).
2. Add the Streamable HTTP MCP server to your agent config (e.g. Claude Code, Cursor, Codex):

```json
{
  "mcpServers": {
    "yapper": {
      "type": "http",
      "url": "https://yapper.yourcompany.com/mcp",
      "headers": {
        "Authorization": "Bearer blt_mcp_your_token_here"
      }
    }
  }
}
```

Available tools (each respects project and item sharing permissions): `list_projects`, `search_items`, `get_item`, `create_item`, `update_item`, `mark_fixed`, `bundle_items`.

## CI, E2E Verification & Releases

PRs and pushes that change only [the landing page](site/) skip CI and E2E verification.
See [site/README.md](site/README.md) for local testing and manual deployment to Cloudflare.

GitHub Actions workflows under [`.github/workflows/`](.github/workflows/) (see [docs/release/workflow.md](docs/release/workflow.md) for the full `dev` → `main` → release workflow):

- **[`ci.yml`](.github/workflows/ci.yml)** — Runs on PRs and `main`: Go vet, race, and PostgreSQL 17 tests; server Docker image build; web typecheck, unit tests, and builds; and `tools/copy-check.py`.
- **[`e2e.yml`](.github/workflows/e2e.yml)** — Runs offline end-to-end verification with screenshot artifacts across 3 parallel jobs (`e2e-admin`, `e2e-windows`, `e2e-macos`) using [`server/cmd/ci-mock-services`](server/cmd/ci-mock-services/main.go) (local Mock OSS V4, Mock RS256 OIDC Provider, and Mock DashScope).
- **[`dev-build.yml`](.github/workflows/dev-build.yml)** — Manual dispatch (`gh workflow run dev-build.yml --ref dev`) for on-demand development test builds (defaults to macOS arm64 DMG artifact, optionally Windows or Universal) without creating a Release or pushing Docker images.
- **[`release.yml`](.github/workflows/release.yml)** — Triggered on `v*` tags (after PRs merge to `main`) or manual dispatch: builds and publishes macOS Universal DMG, Windows NSIS/MSI installers, and `.sha256` checksums to GitHub Releases, and pushes `ghcr.io/othorizon/yapper-server` to GHCR.
  - Optional macOS signing secrets (GitHub Actions Secrets): `YAPPER_LOCAL_SIGNING_P12` + `YAPPER_LOCAL_SIGNING_PASS` for persistent local signing, or `YAPPER_APPLE_CERT_P12` + `YAPPER_APPLE_CERT_PASSWORD` + `YAPPER_SIGN_IDENTITY` + `NOTARY_*` for Apple Developer ID and notarization.

## License & Credits

Apache License 2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
Built by EasyAgentTeam, evolved from open-source [Blurt](https://github.com/AGIHunt/blurt) (MIT License; original copyright and permission notice preserved in [NOTICE](NOTICE)).
