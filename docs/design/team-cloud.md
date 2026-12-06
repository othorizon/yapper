# Yapper — Team Cloud Edition

> **You yap. We type.**

Architecture and contracts for **Yapper** (the pure cloud-managed team edition: `server/`, `web/apps/admin/`, `skills/blurt/scripts/`, `apps/desktop/`, `web/apps/desktop/`, and `skills/blurt/recorder/macos/`).

## 0. Brand & Local Isolation

- **Product Name**: `Yapper` (slug: `yapper`, slogan: `You yap. We type.`)
- **Apple Bundle ID / Tauri Identifier**: `dev.easyagentteam.yapper`
- **URL Schemes**: `yapper://`, `yapper-app://`
- **Spotlight Domain**: `dev.easyagentteam.yapper.items`
- **Local Runtime & Data Directories**: `~/.yapper/`, `~/Yapper/`, `~/Downloads/Yapper/`, `~/Library/Caches/dev.easyagentteam.yapper/hotkeys`
- **Secrets (macOS)**: owner-only files in `~/Library/Application Support/dev.easyagentteam.yapper/secrets/` (0700 folder, 0600 files), one per former Keychain item, named after its service and account: `Yapper Team Auth`, `Yapper Cloud Polish`, `Yapper Cloud Speech`, `Yapper Cloud Storage`, `Yapper iPhone Remote`, `Yapper Remote Viewer`. Each item moves out of the login Keychain on its first read (desktop-app.md §3, Secrets; updates.md). Windows keeps Credential Manager; iOS keeps its Keychain.
- **Coexistence**: `Yapper.app` coexists cleanly alongside open-source `Blurt.app` (`dev.blurt.recorder`, `~/.blurt/`) and `Blurt Dev.app` (`dev.blurt.recorder.dev`, `~/.blurt-dev/`) with zero config, Keychain, Spotlight, or data collision.

## 1. Goals & Product Boundaries

- **Pure Team Cloud Mode**: Desktop clients (macOS native Swift `Yapper.app` and Windows/Linux Tauri `yapper`) require signing in to a Team Server. Local personal mode, manual upstream API key entry, local OSS AK/SK configuration, and local offline ASR/LLM model downloads are removed from active client workflows. On both macOS and Windows/Linux Tauri, signed-out state gates the main window (centered login view with 180 s OIDC loopback timeout and cancel action), global capture shortcuts, dictation trigger, and tray/menu bar items (only Sign In and Quit); `TeamAuthStore` / `team_auth.rs` proactively refreshes the 15-minute access token (with single-flight lock, window focus recovery, single-retry `401` refresh, and speech server credential invalidation). First-run onboarding runs only after sign-in and skips local model download (3 steps: features → permissions/dictation → try it).
- **Single-Team Self-Hosted Server**: One Go server instance (`server/`) backed by PostgreSQL serves one company/team. All authenticated users belong to the same team directory and can share projects and items with one another.
- **Zero Media Proxy Bottleneck**: Voice memos, screenshots, item attachments, and screen recordings are uploaded directly from the client to Alibaba Cloud OSS via server-issued short-lived presigned URLs (single PUT for ≤ 16 MiB, multipart presigned PUTs for > 16 MiB). Each user is strictly isolated under `users/{user_id}/...`.
- **Enterprise Voice Asset Archival**: Every voice input proxied through the server (`dictation`, `voice_memo`, `recording`) is archived asynchronously into `voice_assets` (`user_id`, `timestamp`, `audio_path`, `raw_text`, `polished_text`, `corrected_text`, `source_type`, `metadata`, `memory_status = 'pending'`) for downstream Hindsight enterprise memory ingestion.
- **Cloud-Native Collaboration & Agent Access**: Projects and items live in PostgreSQL with two-level ACL (Project + Item, private by default, `read` / `write` sharing). Organizing captures and recordings runs asynchronously on the server via Alibaba Cloud Bailian (Vision + DeepSeek). Remote agents can handle handed-off items **without MCP** using per-handoff scoped temporary tokens (`blt_ho_...`) against `/api/v1/agent/*`; personal Streamable HTTP MCP (`/mcp`) remains available for cross-project search and creation.

## 2. Authentication (EAT Portal OIDC + Desktop PKCE Relay)

EAT Portal uses Casdoor with a single registered `redirectUri` (`https://<domain>/auth/callback`) and `clientType: "confidential"` (`requiresApproval: false` by default).

### Flow
1. **Portal / Web Login**: Browser opens `GET /auth/login`. Server creates an ephemeral `state`, `nonce`, and upstream PKCE S256 `verifier` stored in a short-lived HttpOnly cookie-bound auth session, then redirects (`302`) to Casdoor's authorization endpoint (`scope=openid profile email`, `redirect_uri={PUBLIC_BASE_URL}/auth/callback`).
2. **Desktop Login**: Desktop client binds a loopback listener on `http://127.0.0.1:<port>/callback`, generates client PKCE (`desktop_verifier`, `desktop_challenge`) and `desktop_state`, and opens system browser to `GET /auth/login?desktop_callback=http://127.0.0.1:<port>/callback&desktop_challenge=<S256>&desktop_state=<opaque>`. Server validates loopback host strictly (`127.0.0.1` or `localhost`) and follows the same single Casdoor callback.
3. **Callback (`GET /auth/callback`)**: Server verifies `state`, exchanges code with `client_secret` + upstream PKCE verifier, validates ID Token signature, `iss`, `aud`, `exp`, and `nonce`, and upserts the local user by **`(oidc_issuer, oidc_sub)`**.
   - Web sessions use an HttpOnly, SameSite=Lax cookie (Secure on HTTPS). PostgreSQL stores its hash and expiry. The browser session uses the configured refresh lifetime (30 days by default). An authenticated portal request in the second half of that lifetime renews the cookie and its database expiry. Each request checks the current account status and role. Logout revokes the session. Desktop bearer tokens keep their short access lifetime.
   - Desktop logins receive a 60-second single-use `desktop_code` bound to `desktop_challenge`, redirected to `http://127.0.0.1:<port>/callback?code=...&state=...`.
4. **Desktop Exchange (`POST /api/v1/auth/desktop/exchange`)**: Client presents `{code, code_verifier}` and receives a 15-minute JWT `access_token` plus a 30-day rotating `refresh_token`, stored in an owner-only file on macOS (`Yapper Team Auth`, see Secrets above) and in Credential Manager on Windows.
5. **Dev / Emergency Login**: `POST /api/v1/auth/dev-login` returns `404` unless `DEV_LOCAL_AUTH_ENABLED=true`.
6. **Admin Assignment**: Users matching `INITIAL_ADMIN_EMAILS` or `INITIAL_ADMIN_SUBS` are promoted to `admin` on sign-in; admins can promote/demote other members in the Admin Portal.

## 3. Model Proxy & Native Usage Metering (Alibaba Cloud Bailian)

The server exclusively stores the DashScope API key (AES-256-GCM encrypted in `provider_configs`, bootstrapped from env).

### Default Model Catalog
| Role | Default Model | Usage Unit |
|---|---|---|
| Speech Recognition (ASR) | `qwen3-asr-flash` | `asr_seconds` (DashScope `usage.seconds`, WAV header fallback) |
| Polish / Translate / Text | `deepseek-v4.1-flash` | `tokens` (`usage.total_tokens`) |
| Vision / Screen Text / Organize | `qwen3.6-flash` | `tokens` (`usage.total_tokens`) |

- `GET /api/v1/bootstrap` delivers the active catalog, defaults, user quotas, OSS direct-upload policy, and `/mcp` URL. Clients bind these defaults automatically.
- Both desktop clients use the team route for polish, structured dictation and translation, including retries from dictation history. The setup endpoint reports the assigned models and returns no personal provider or model download actions.
- Automatic recording organization and manual retry use the same team job. The desktop sends speech, sampled frames and attached cards. A full-video attachment refers to a video already archived by the user. The local session remembers the job so retries can resume polling.
- Proxy routes:
  - `POST /api/v1/proxy/chat/completions` (OpenAI-compatible JSON & SSE; injects `enable_thinking: false` for DashScope low-latency polish/translate; enforces quota pre-check and atomic ledger deduction).
  - `POST /api/v1/proxy/asr/chat/completions` & `POST /api/v1/proxy/asr/native` (compatible with `skills/blurt/scripts/transcribe.py` `DashScope` backend).
- Default per-user caps: `DEFAULT_TOKEN_LIMIT = 50,000,000` tokens, `DEFAULT_ASR_SECONDS_LIMIT = 360,000` seconds (100 hours). Exceeding quota returns HTTP `402` (`quota_exceeded`).

## 4. Enterprise Voice Asset Pipeline (`voice_assets`)

- Clients attach `X-Blurt-Take-Id`, `X-Blurt-Source-Type` (`dictation` | `voice_memo` | `recording`), and `X-Blurt-Stage` (`window` | `final`) to ASR and polish requests.
- Server returns ASR/polish results immediately without blocking on storage I/O. An async worker pool archives raw WAV bytes to OSS at `users/{user_id}/asr-audio/{YYYY}/{MM}/{DD}/{take_id}.wav` and upserts `voice_assets` by `take_id`.
- Clients call `POST /api/v1/assets/voice/finalize` on take completion (for multi-chunk stitching and context metadata) or manual user correction (`corrected_text`).
- Archival is mandatory and independent of client local disk cleanup settings.
- Signed-in clients read `GET /api/v1/vocab/words` and submit only changed entries with `PATCH`. A rename that changes the word key sends both entries in the same transaction. An optional `if_revision` rejects stale edits with HTTP 409. Each installation can import a legacy file through `POST /api/v1/vocab/import`. The server preserves newer member edits across repeated imports and legacy snapshot uploads.
- Deploy the server and its migrations before upgrading clients. Updated ASR and polish clients send `X-Yapper-Vocabulary: cloud-v1`. The proxy resolves vocabulary from the authenticated account on each marked request. Older clients continue to send their own hints and can use the existing sync endpoint.
- Every take carries the client's current project (`X-Blurt-Project-Id` on ASR/polish, `project_id` on finalize); the server stores it as `voice_assets.project_id` when the speaker can write to that project, and as Unassigned (`NULL`) otherwise. How the current project is chosen, what reaches project memory, project daily reports and overviews, cloud dictation history sync/move/delete, two-tier auto-vocabulary and the memory MCP tools are specified in [hindsight-memory.md](hindsight-memory.md); why there is no team pool any more is in [ADR 0001](../adr/0001-project-centric-memory.md).

## 5. OSS Presigned Direct Upload

- `POST /api/v1/storage/presign-upload`: Server validates user, checks `(user_id, sha256)` deduplication, generates a server-controlled key `users/{user_id}/{category}/{YYYY}/{MM}/{ulid}{ext}`, and signs either a single OSS V4 Presigned PUT URL (`<= 16 MiB`) or initiates an OSS Multipart Upload and returns presigned `uploadPart` URLs (`8 MiB` parts).
- A single PUT sends the `Content-Type` returned with its presigned URL. For multipart uploads, the server sets the object's media type when it initiates the upload. Each part PUT omits `Content-Type` to match its signature.
- `POST /api/v1/storage/commit`: Completes multipart upload if applicable, verifies/records `etag` and `size_bytes`, and transitions `user_files.status` to `committed`.
- `GET /api/v1/storage/presign-download?file_id=...`: Validates that the caller owns the file or holds `read`/`write` access to a project/item referencing the file, then returns a short-lived OSS V4 Presigned GET URL.

## 6. Cloud Projects, Items & Two-Level ACL

- A project's owner picks its visibility: `public` (every member reads and writes), `invite_only` (owner plus the members in `project_shares`, each `read` or `write`) or `private` (owner only); the default is `private`. Visibility is no longer derived from whether shares exist; `project_shares` rows are kept when the project leaves `invite_only` and apply again when it returns. Items not in a project are Unassigned and private to their owner. Widening the visibility answers `409 confirm_required` with `affected` (the entries more people would see) until the owner resends with `confirm: true`. The owner changes it in the web portal's project dialog and, on macOS and Windows/Linux, in the project's Share sheet, which lists members only while the project is invite-only. Details, including what changing visibility does to existing content, are in [hindsight-memory.md §1](hindsight-memory.md).
- `item_shares` grants `read` or `write` on one item to specific members, whatever project it is in (a direct share).
- Moving an item to another project or to Unassigned needs the item's owner or the project's owner, plus write access to the target project; other writers can edit but not move.
- These rules apply to every member surface, admins included. Only the admin console (`/api/v1/admin/*`) sees all data.
- Effective access for `(user, item)` is `max(item_owner, project_owner, project_access, item_share)`, where `project_access` is `write` for a public project, the member's `project_shares` row for an invite-only one, and nothing for a private one:
  - `owner`: full control (edit, state change, delete, move, manage shares).
  - `write`: edit content/metadata, transition K3 state, attach files, call MCP write tools (`update_item`, `mark_fixed`).
  - `read`: view item, presign-download attachments, and generate cloud hand-off instructions (without mutating state); all mutations return `403`.
- Optimistic concurrency: `PATCH /api/v1/items/{id}` accepts `expected_version` and returns `409 Conflict` on mismatch.
- Client-supplied ULID alignment: `POST /api/v1/items` accepts an optional 26-character Crockford Base32 `id` (idempotent per `(id, owner_id)`) so local item `uid` equals cloud `items.id`. `GET /api/v1/items?include_discarded=true` supports full local mirror synchronization including discarded state.

## 7. Unified Local-First Cloud Mirror, Sync Copy Gate & Cloud Handoff

- **No Separate Workspace Page or Local Folder Projects**: On both macOS (`Yapper.app` via `TeamSyncStore`) and Windows/Linux Tauri (`yapper` via `team_sync.rs`), the main sidebar's Items (`Inbox`, `In Progress`, `Unassigned`, `Shared with Me`, `All Items`), `Projects`, and `Teammates’ Projects` (other members' public projects and invite-only projects you were invited to; was `Shared Projects`) are backed directly by Team Cloud. All local "Open Folder…" entry points are replaced with Cloud "New Project…" (`⇧⌘N` / `Ctrl+Shift+N`), and account/quota/MCP token management lives in `Settings → Account`.
- **Instant Capture + Background Cloud Sync**: Voice notes (`⌥V`) and snaps (`⌥A`) with no current project selected file directly into `Unassigned` (`inbox`) and enter `TeamSyncStore`'s upload queue immediately (frames, compressed item video `clip` (`kind: "clip"`), voice `.wav`, and attachments upload directly to OSS via presigned PUT + commit, followed by `POST /api/v1/items` or `PATCH /api/v1/items/{id}`). `TeamSyncStore` also pulls remote projects (`projects.py sync-cloud`) and items (`items.py cloud-mirror`, including `local_clip`, `time`, and owner-only `source_video_file_id`) into `$BLURT_HOME/cloud/` every 20 s, on sign-in, on window activation, and on network recovery.
- **Per-Take Split Mode & Two-Layer Recording Privacy**:
  - Recordings default to single-item mode (`record.split_items = false`); users can toggle "Split into multiple items" (`拆成多条事项`) mid-recording on the island for that take only (written to `meta.json` → `organize.split`), or change the default in Settings → Recording.
  - Both local Agent runs (`organize_prompt.json`) and Cloud Organize (`JobInput.split_items`) enforce single-item vs. split-items output and populate per-item `time: {start, end}`. `items.py ingest`/`done` automatically cuts a compressed, size-capped `clip.mp4` (`frames.py clip`, 1280p H.264 `+faststart`, ≤ 20 MB) for every recording item.
  - **Item Layer (`items.attachments`, `kind: "frame" | "clip" | "voice" | "file"`)** is shareable via two-level Project/Item ACL, rendered in Cloud Handoff (`POST /api/v1/handoff`) and exposed in MCP (`get_item`, `bundle_items`). Frame attachments (`kind: "frame"`) also carry optional per-screenshot `text` (typed remark), `note` (voice memo transcript), and `voice_file_id` (OSS voice audio ID, authorized in `CanUserAccessSharedFile`, presigned in Cloud Handoff / Agent API, and mirrored locally into `assets/<uid>/` via `items.py cloud-mirror`).
  - **Session Layer (`items.source_meta.source_video_file_id` + `session_id` + `time`)** holds the deduplicated full `recording.mp4` reference and is strictly **owner-only**: `CanUserAccessSharedFile` only inspects `items.attachments`, `GetItem`/`ListItems` strip `source_video_file_id` for non-owners, and `@blurt/review` renders the collapsible Original Recording & Session Timeline bar only for the owner (with presigned cloud fallback when local `recording.mp4` was cleaned up).
- **Sync Status & Copy Gate**: Each item tracks `.syncing`, `.synced`, or `.failed(error)` in `$BLURT_HOME/team-sync.json`, surfaced in the item list row, detail banner (with Retry), and `@blurt/review` inspector (`_sync`). **Copy Instruction (`⌘↩`) and Copy Full Text (`⇧⌘C`) are disabled until the item is `.synced`**, preventing local file paths from ever leaking into agent prompts.
- **Cloud Handoff (`POST /api/v1/handoff`)**: Once synced, handoff executes on the Team Server (`server/internal/collab/handoff.go`). The server checks 2-level ACL (`read` / `write` / `owner`), verifies every attachment is `committed` (HTTP `409 attachments_not_ready` otherwise), mints a scoped temporary Agent API token (`blt_ho_...`, SHA-256 hashed in `handoff_tokens`, default 24 h via `HANDOFF_TOKEN_TTL_HOURS`, bounded 1 min..7 days, scoped strictly to `item_ids` and read/write permission), signs unified-window presigned GET URLs for all attachments, renders `zh`/`en` cloud-only hand-off Markdown (zero local paths, expiry notice, self-contained Agent HTTP API usage with no MCP dependency), uploads a token-redacted copy (`<HANDOFF_TOKEN>`) to `users/{uid}/handoff/YYYY/MM/{handoffID}.md`, returns its presigned URL + `instruction` + `full` (carrying the live scoped token for clipboard copy) + `token` / `token_id` / `token_expires_at` / `api_base_url` / `allow_write`, and marks writable `new`/`todo` items as `handed_off` when `mark: true`. Read-only shared items mint a read-only handoff token (`allow_write: false`) without mutating item state.

## 8. Cloud Organize, Scoped Agent HTTP API & Streamable HTTP MCP

- **Cloud Organize (`POST /api/v1/organize/jobs`)**: Clients extract keyframes locally (`frames.py`), upload media directly to OSS, and submit `file_ids` + `take_ids`/transcripts + optional `split_items`/`session_id`/`video_file_id` (including hanging cards via `TeamSyncStore.organizeCards`). Server workers run Bailian `qwen3.6-flash` (vision) + `deepseek-v4.1-flash` (structured JSON) asynchronously to create/enrich items in PostgreSQL (coalescing to a single item when `split_items: false` and recording `time` and owner-verified `source_video_file_id` in `source_meta`).
- **Scoped Agent HTTP API (`/api/v1/agent/*`, no MCP required)**: Authenticated strictly via `Authorization: Bearer blt_ho_...` (never query parameters), managed by members via `GET /api/v1/auth/handoff-tokens` and `DELETE /api/v1/auth/handoff-tokens/{id}`. Every request enforces both the token's `item_ids` whitelist and the issuer's live 2-level ACL + active user status:
  - `GET /api/v1/agent/handoff` (JSON default, `?format=markdown` optional): returns latest in-scope items with fresh short-lived presigned attachment download URLs and per-item `can_write`.
  - `GET /api/v1/agent/items/{id}`: returns one in-scope item with fresh presigned attachment URLs.
  - `POST /api/v1/agent/items/{id}/report`: reports progress/completion (`status`: `fixing` → `in_progress`, `fixed` / `wontfix` → `to_verify`, `reopened` → `todo`, plus `note`, `commit`, `pr`, `agent`, optional `expected_version`). Rejects read-only tokens (`403 read_only_token`), human-only states (`400 invalid_status`), and items already closed as `done`/`discarded` (`409 item_closed`).
  - `PATCH /api/v1/agent/items/{id}`: updates `title`, `kind`, `body_md`, `severity`, `work_meta`, and agent-safe `state` (`in_progress` | `to_verify` | `todo`) with optimistic concurrency (`expected_version`). Rejects terminal/human-only states (`403 forbidden_state`) and closed items (`409 item_closed`).
- **Streamable HTTP MCP (`POST /mcp`)**: Kept alongside the Scoped Agent HTTP API for cross-project search and creation. Authenticated via personal long-lived Bearer tokens (`blt_mcp_...`, SHA-256 hashed in `mcp_tokens`, managed in `Settings → Account`). Implements MCP JSON-RPC 2.0 over Streamable HTTP with ACL-enforced tools: `list_projects`, `search_items`, `get_item`, `create_item`, `update_item`, `mark_fixed`, and `bundle_items`.

## 9. Windows & Linux Desktop Parity Notes

- **Pre-Auth & Session Recovery**: Unauthenticated launches open the sign-in gate window (`login_frame`) cleanly, defer OS autostart tray hiding until signed in or restoring a refresh token, flush stale `team-refresh-token` Credential Manager entries when switching server URLs, and fall back to OAuth loopback when custom deep links do not round-trip on Windows.
- **Team ASR, Polish & Vision TLS Alignment**: `team_asr`, `polish_cloud`, `dictation`, `oss_sync`, and `team_client` enable OS system trust-store certificates (`use_system_certs()`), normalize `YAPPER_TEAM_*` / `BLURT_TEAM_*` env vars, join multi-chunk transcripts cleanly across CJK/ASCII boundaries, and fall back gracefully between Windows Credential Manager and `0600` secret files.
- **Cloud Mirror, Handoff & Read-Only ACLs**: `team_sync.rs` and `oss_sync.py` include cloud project `sessions/`, merge `uploadedFiles` under lock, omit `project_id` on collaborator `PATCH`, preserve remote non-preview attachments (`voice`/`file`), normalize Windows paths and `\\?\` prefixes for source video archival lookup, route card AI sorting via `POST /api/v1/organize/jobs`, guard `_readonly` items and `read` projects across desktop UI and `@blurt/review`, and support Windows Recycle Bin cleanup (`SHFileOperationW`).
- **Windows Runtime & Packaging**: Scripts run with `PYTHONUTF8=1` and UTF-8-BOM-safe stdin decoding; PowerShell `ensure_ffmpeg` escapes single quotes; `setup::start` continues `ensure_ffmpeg` even if `uv` install fails and triggers initial scan/pull once `uv` finishes; Clipboard/COM helpers release `HGLOBAL`/`COM` on error; NSIS bitmaps and release version stamping keep Windows installers aligned with Yapper branding.
