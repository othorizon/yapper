# Cloud Storage (OSS / S3)

Optional one-way cloud storage for Blurt: syncs local user data to an Alibaba Cloud OSS bucket or any S3-compatible object store, and issues short-lived presigned links when copying instructions for an agent.

## Goals

- Keep Blurt local-first: capturing, indexing (`index.db`), previewing and offline work stay on local disk with zero blocking on network I/O.
- Support generic S3-compatible storage (AWS Signature Version 4, virtual-hosted or path-style) with a quick preset for Alibaba Cloud OSS (native OSS V4 signature `OSS4-HMAC-SHA256`, virtual-hosted style).
- Sync all user-generated data: items and sessions (`~/Blurt/inbox`, `<project>/.blurt`, legacy `~/Blurt/recordings`), hand-off sheets (`~/.blurt/handoff`), dictation history and audio (`~/.blurt/dictation`), screen-text history (`~/.blurt/screen-text`), and cards (`*-shots`).
- Exclude runtime caches and machine-bound artifacts: `models/`, `index.db*`, `cache/`, `python/`, `run/`, `tmp/`, `logs/`, `skill/`, `build/`, `secrets/`, and live recording chunks (`live/`). Python and macOS write a per-session `.recording-pending` marker before capture and remove it only after saving the final metadata. Discarded and interrupted recordings stay out of the archive. Legacy timestamped video sessions require final recording metadata. A named dictation take starts uploading after its history entry keeps the audio. Streaming pieces stay local.
- Clean up generated handoff notes, saved dictation audio, item media and session recordings/screenshots under their managed roots. A dropped file stays at its original location. Cleanup checks local ownership, age, file metadata and the SHA-256 of the actual uploaded bytes, then compares the current remote size and ETag with the upload receipt before removing a local file. An unavailable or changed archive leaves the local file in place.
- When copying an agent instruction (`handoff.py create`), ensure every referenced screenshot and attachment is uploaded, replace all embedded paths with fresh presigned URLs, upload the rendered hand-off Markdown note, and return a presigned URL with an explicit link-expiry and download-first instruction (default 10 minutes, configurable from 1 minute to 7 days).

## Architecture

### Shared Python Core (`skills/blurt/scripts/oss_sync.py`, `handoff.py`)

- Pure Python standard library (`urllib`, `hmac`, `hashlib`, `xml.etree.ElementTree`, `concurrent.futures`) — zero extra dependencies.
- Non-secret configuration stored in `$BLURT_HOME/config.json` under `storage.oss`:
  - `enabled`, `preset` (`"aliyun"` | `"s3"`), `region`, `endpoint`, `bucket`, `prefix`, `path_style`, `link_ttl_minutes` (default `10`, clamped `1..10080`), `cleanup_days` (`0` = never).
- Each Blurt home gets a persistent random ID in `oss-source.json`. Its archive keys start at `<prefix>/sources/<id>/`. Devices can share a bucket and prefix. A published note uses `shares/<uuid>/H-….md` within the source, so later archive syncs and shares preserve its contents.
- Each confirmed file is checkpointed atomically in `oss-state.json` under `.oss-state.lock`. Every upload attempt gets a new key under `versions/<uuid>/`, including retries. Receipts record the store identity (project ID and relative path for project files), object key, size, mtime, ETag and SHA-256 of the bytes sent. Incremental sync compares the digest even when size and mtime match. Full sync, cleanup and signing recheck the path under its lock. A new local version invalidates the older receipt before starting a transfer. A full scan leaves cloud-only receipts intact. A successful repair clears that file’s archive error. Item frame numbering keeps a high-water mark under the asset directory after cleanup and undo, and respects old item references.
- Targets include the provider, endpoint, bucket, prefix, region and addressing style. Old flat keys are left in the bucket. Local files with old receipts are uploaded to the new namespace. A known cloud-only file can use an old receipt at the same destination. Before sharing it, the client downloads that version using If-Match, checks its length and response ETag, and uploads the bytes to a fresh immutable key. A project relocation finds receipts by project ID and relative path, including old keys. Old ledgers with both sync and cleanup history still indicate possible cloud copies after their file map has been emptied. Data removed before the old ledger preserved a mapping cannot be identified reliably.
- Files over 16 MiB use multipart upload with 8 MiB parts. The final XML must identify a successful completion. A missing ETag requires a HEAD with the expected length, unique upload metadata and an ETag. A connection test writes a unique probe, downloads it via a signed GET, compares the bytes, then attempts to delete it. Read/write access remains usable if deletion is denied, and the form reports that the test file remains. Automatic tests during Save keep that warning on screen until the user accepts it with Save. Cancelling the form invalidates a pending save before it reaches the Keychain, config or sync.
- External handoff first resolves every referenced file. It reuses verified archives or uploads available local copies. Missing files prevent the state change. Once files are ready, all links use one signing time. The copied instruction gives the absolute expiry, and marking and delivery share the item store locks. If a lock wait or slow write uses the remaining lifetime, the handoff signs all links again in a fresh note. An unsuccessful renewal restores the previous item states. Browser and Mac check the response again at delivery. The web page lists missing file paths in the user’s language. Internal agent jobs use local notes.
- macOS pipes credentials over stdin. Browser handoff reads them from the login Keychain on demand. Existing two-account credentials remain readable. Saving stages the whole pair in a fresh Keychain account and verifies it before atomically selecting that account in config. Only its identifier is stored on disk.
- Changing the destination, pausing or removing the configuration revokes its transfer processes. Each Python request and checkpoint checks the saved revision. The desktop bridge resolves Python with uv and owns the interpreter process directly for cancellation. Desktop transfers use a 120-second idle timeout, with progress after object requests and multipart chunks. macOS cleanup uses Foundation to move files to the Trash. Platforms without system Trash support return an error for `--trash`.

### macOS App (`skills/blurt/recorder/macos/`)

- `BlurtCore/CloudStorage.swift`: configuration model, Alibaba Cloud region presets, validation, TTL/cleanup bounds.
- `BlurtApp/App/OSSStore.swift`: login Keychain storage (`service = "Blurt Cloud Storage"`), status/sync/cleanup bridge to `oss_sync.py`, debounced sync triggered on store changes (`FixWatcher`), cards (`.blurtCardsChanged`), screen text (`.blurtScreenTextChanged`), dictation writes, plus a 5-minute periodic sync timer and daily cleanup timer.
- `BlurtApp/MainWindow/Scripts.swift`: `Scripts.handoff` pipes Keychain credentials via `--oss-stdin` when cloud storage is enabled.
- `BlurtApp/Settings/PrivacyStoragePanes.swift` & `CloudStorageSheet.swift`: Cloud Storage group at the top of Settings → Storage (status, enable switch, Sync Now, configuration sheet with Alibaba Cloud OSS quick setup / S3-compatible mode, Agent link expiry selector with custom minutes, and automatic cleanup selector).

## Team Cloud Presigned Mode

In Blurt Cloud Team Edition (`docs/design/team-cloud.md`), clients never hold Alibaba Cloud AK/SK credentials:

- `oss_sync.py` supports `--team-stdin` receiving `{"server_url", "access_token"}` and runs `TeamPresignedStorageClient`:
  - Requests upload authorization from `POST /api/v1/storage/presign-upload` with `category`, `filename`, `content_type`, `size_bytes`, and `sha256`.
  - Server enforces per-user prefix isolation (`users/{user_id}/{category}/{YYYY}/{MM}/{ulid}{ext}`) and supports SHA-256 deduplication per user.
  - Files `<= 16 MiB` upload directly to OSS via a single presigned `PUT` URL; files `> 16 MiB` (such as screen recordings) upload directly via presigned multipart `PUT` URLs (`8 MiB` chunks).
  - After direct upload completes, the client calls `POST /api/v1/storage/commit` to finalize multipart uploads and mark the `user_files` receipt as `committed`.
  - Download links are obtained via `GET /api/v1/storage/presign-download?file_id=...`, gated by file ownership or two-level Project/Item ACL.
- Local atomic ledger (`oss-state.json`), SHA-256 verification, and safe local cleanup (`cleanup --team-stdin --trash`) remain active; cleanup checks the server-confirmed `file_id` receipt before removing local files, and `_project_stores()` skips mirrored cloud project caches (`$BLURT_HOME/cloud/`) so teammates' files are never re-uploaded under the current user's prefix.
- Team mode routes agent hand-off (`Scripts.handoff` / `handoff.py create --team-stdin`) to `POST /api/v1/handoff`, which verifies all referenced `file_id`s are `committed`, issues unified-window presigned GET URLs for attachments and the rendered handoff note, and never emits local file paths.
- Team mode enables OSS direct upload automatically on sign-in and cannot be toggled off by members; server-side voice asset archival (`voice_assets`) is independent of local cleanup settings.
- **Layered Recording Media & Archive Controls**:
  - `storage.oss.archive_original_video` (default `true`, configurable in Settings → Storage) controls whether full raw session videos (`recording.mp4`, `recording.scan.npz`) are uploaded in the background. When turned off, item-level `frames` and compressed `clip.mp4` attachments still sync via Team Cloud.
  - When every item in a finalized organized session (`batch.json`, non-`video_only`) is `discarded`, `oss_sync.py` automatically skips (or cancels before the next part of) uploading that session's raw `recording.mp4`. Restoring any item re-enables archival on the next scan.
  - `oss_sync.py` shares its committed `sha256 -> file_id` receipts with `$BLURT_HOME/team-sync.json` (`uploadedFiles`) and supports schema-3 `projects/<pid>/...` receipts in `cleanup_team_synced`.
