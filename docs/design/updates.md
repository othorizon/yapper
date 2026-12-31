# Desktop app updates

How the Mac app and the Windows app learn about a new version, download it and install it. Decided 2026-12-06 with the founder.

## Decisions and why

- **The team server is the only entry point; OSS stores the files; no database.** Each team server already has an OSS bucket
  (`server/internal/storage/oss_v4.go`). Release files and small JSON manifests live under one prefix in that bucket. The server reads the
  manifests to answer update checks and web download requests. Publishing is "upload files, then the manifest, then the pointer", so a broken
  publish never reaches clients.
- **Sign-in required.** Yapper is internal. Every release endpoint needs a signed-in user (Bearer access token or the web session cookie). The
  sign-in page has no download card any more. The one exception is the download link itself, which also accepts a signed ticket (below) because
  Sparkle may download hours after the check, when the 15-minute access token has expired.
- **Use the mature frameworks already wired in, not a home-made installer.** Mac: Sparkle 2 (`App/Updater.swift`). Windows: the Tauri updater
  plugin (`housekeeping.rs`). Both verify an Ed25519 signature over the download with a public key built into the app, then install and relaunch.
  The DMG and the NSIS `-setup.exe` are the update archives, so web downloads and updates use the same files.
- **Self-signed Mac builds work with Sparkle.** Spike on a cloud Mac, 2026-12-06: v1 → v2 updated through a DMG archive; the designated
  requirement and the microphone grant survived. Two changes are required: sign Sparkle's nested code (Autoupdate, Updater.app, XPC services,
  the framework) with the same identity before the app, and give the app `com.apple.security.cs.disable-library-validation`, because library
  validation compares Team IDs and a self-signed certificate has none (`mapping process and mapped file (non-platform) have different Team IDs`,
  reproduced with both binaries signed by the same certificate). Not yet verified: the macOS 13+ App Management prompt on a Mac with SIP on
  (the cloud Mac had SIP and Gatekeeper off). Check it with the first dev-channel update on a real Mac.
  End to end with the client, 2026-12-06 (macOS 26.6.2, SIP off): a scheduled check while signed out made no request; signed in, the feed
  request carried the Bearer, neither download hop did, 1.3.0 → 1.3.1 installed and relaunched, and the designated requirement was unchanged.
- **The Mac app keeps its secrets in owner-only files, not the Keychain** (founder's decision, 2026-12-06). macOS keys a Keychain item's
  access ("partition list") to the Team ID of the app that created it, or, with no Team ID, to that build's CDHash. After an update the
  refresh token (service `Yapper Team Auth`) belonged to the old CDHash, so the new build got "Yapper wants to access key … enter the login
  keychain password" at launch, once per item; Deny lost the session. Seen on the cloud Mac: partition list `apple-tool:, cdhash:<v1>`,
  running v2. A Developer ID build wouldn't have this, but there is none yet. Now every Keychain user in the Mac app goes through
  `BlurtCore.SecretFile`: `~/Library/Application Support/dev.easyagentteam.yapper/secrets/`, folder 0700, files 0600, written atomically,
  excluded from backups. The first read of each item moves it out of the Keychain: at most one prompt per item, on the first launch of the
  first build with the change, and none after it. Details and the trade-off: [desktop-app.md](desktop-app.md) §3, Secrets.
  Verified on the cloud Mac, 2026-12-06 (macOS 26.6.2, self-signed, `tests/macos-updates/mock_team_server.py`, which now also stands in
  for the browser sign-in): a build from before the change (101de836) signed in and saved the token itself (partition list
  `cdhash:<old build>`). The new build installed over it asked once; Allow kept the session (refresh 200 with the moved token), the
  Keychain item was gone, and the next launch asked nothing. Deny signed out, the next launch asked nothing, and Sign Out removed the
  leftover item without a prompt. Then 1.3.1 → 1.3.2 through Sparkle: new CDHash, no prompt, the session restored from the file.
- **No downgrades.** Sparkle refuses to install a lower `CFBundleVersion`, and the server only offers a higher build. To roll back, publish the
  old code again as a new build.

## Versions, builds and channels

- `version` is the marketing version (`1.3.0`), from the tag or `Info.plist`.
- `build` is a 12-digit UTC timestamp `YYYYMMDDHHMM`, computed **once per workflow run** and shared by every platform in that run. It is the
  only thing compared: a higher build is newer. Mac: `CFBundleVersion = build`. Windows: compiled in as `YAPPER_BUILD_NUMBER`
  (`option_env!`), since an MSI version can't carry it.
- `channel` is `stable` (published by `release.yml`) or `dev` (published by `dev-build.yml` when asked). The channel is fixed at build time:
  Mac `Info.plist` key `YapperUpdateChannel`, Windows `option_env!("YAPPER_UPDATE_CHANNEL")`; both default to `stable`. A build only ever
  sees its own channel.
- `arch`: Mac `arm64`, `x86_64` or `universal`; Windows `x86_64`. A Mac client gets the artifact whose arch equals its own, else `universal`.

## OSS layout

Prefix `R` = env `OSS_RELEASES_PREFIX` on the server, default `<OSS_PREFIX>/releases` (or `releases` when `OSS_PREFIX` is empty). Leading
and trailing slashes are trimmed.

```text
R/<channel>/latest.json
R/<channel>/builds/<build>/release.json
R/<channel>/builds/<build>/<file>        # Yapper-1.3.0-202612061200-universal.dmg, Yapper_1.3.0_x64-setup.exe, …
```

`latest.json` points each platform at a build (platforms can be published by different runs):

```json
{ "schema": 1, "channel": "stable", "updated_at": "2026-12-06T12:00:00Z",
  "platforms": { "macos": "202612061200", "windows": "202612061200" } }
```

`release.json` describes one build:

```json
{
  "schema": 1, "channel": "stable", "version": "1.3.0", "build": "202612061200",
  "commit": "acde6ca", "published_at": "2026-12-06T12:00:00Z", "notes": "optional plain text",
  "artifacts": [
    { "platform": "macos", "arch": "universal", "kind": "dmg", "file": "Yapper-1.3.0-202612061200-universal.dmg",
      "size": 18977211, "sha256": "<hex>", "sparkle_signature": "<base64 sparkle:edSignature>" },
    { "platform": "windows", "arch": "x86_64", "kind": "nsis", "file": "Yapper_1.3.0_x64-setup.exe",
      "size": 0, "sha256": "<hex>", "tauri_signature": "<contents of the .sig file>" },
    { "platform": "windows", "arch": "x86_64", "kind": "msi", "file": "Yapper_1.3.0_x64_en-US.msi", "size": 0, "sha256": "<hex>" }
  ]
}
```

Rules: `file` is a bare file name (no `/`, `\`, `..`, `"` or control characters; at most 255 bytes); `build` matches `^[0-9]{12}$`;
`channel` is `stable` or `dev`; `version` is semver `MAJOR.MINOR.PATCH[-pre][+meta]` (the Tauri updater parses it); `sha256` is 64 lowercase
hex characters; `platform`/`arch`/`kind` are `macos`/`arm64|x86_64|universal`/`dmg` or `windows`/`x86_64`/`nsis|msi`. A `dmg` needs
`sparkle_signature` and an `nsis` needs `tauri_signature`; an `msi` has none. A build has at most one artifact per platform + arch + kind.
`commit` and `notes` may be omitted. The server serves only files listed in a `release.json`. Publish order: artifact files → `release.json` →
read-modify-write `latest.json` (only the platforms this run published). Concurrent publishes to one channel are not supported.
Both manifests are defined once, in `server/internal/releases/manifest.go`; the publisher and the server share that code.

## Server endpoints

All in package `server/internal/releases`. Manifests are cached in memory for 60 s. Absolute URLs use `PUBLIC_BASE_URL`.

| Endpoint | Auth | Answer |
|---|---|---|
| `GET /api/v1/releases/latest?channel=stable` | user | Web download page. `{"channel", "platforms": {"macos": {"version","build","published_at","notes","artifacts":[{"arch","kind","file","size","sha256","download_url"}]}, "windows": {…}}}`. `platforms` is `{}` when nothing is published. `download_url` is the relative download path (the cookie covers it). |
| `GET /api/v1/releases/appcast.xml?channel=&arch=` | user | Sparkle appcast with at most one item: the channel's latest macOS build that has an artifact for `arch` (or `universal`). `sparkle:version` = build, `sparkle:shortVersionString` = version, `sparkle:minimumSystemVersion` 13.0, enclosure `url` = absolute download URL **with ticket**, `length`, `sparkle:edSignature`, `<description>` = notes. Sparkle compares versions itself. |
| `GET /api/v1/releases/tauri?channel=&arch=x86_64&build=<client build>` | user | Tauri dynamic-server answer. `204` unless the channel's latest Windows build is higher than `build` (missing or invalid `build` counts as 0). `200`: `{"version","notes","pub_date","url","signature"}` with `url` = absolute download URL with ticket for the NSIS artifact. The client overrides Tauri's version comparison to accept the server's answer. |
| `GET /api/v1/releases/download/{channel}/{build}/{file}` | user **or** `?t=` ticket | `302` to a presigned OSS GET (TTL `OSS_PRESIGN_TTL_SECONDS`) with `response-content-disposition: attachment; filename="<file>"`. `404` when the file isn't listed in that build's `release.json`. A valid ticket wins even if a stale `Authorization` header is also sent. |

**Ticket:** `t = <exp unix>.<user uuid>.<base64url HMAC-SHA256>`, MAC over `"yapper-release-download\n" + exp + "\n" + uid + "\n" + channel + "\n" + build + "\n" + file`,
key = HMAC-SHA256(`JWT_SIGNING_KEY`, `"yapper-release-download-key-v1"`). base64url has no padding. Valid for 7 days, bound to the exact file.
Minted only by the authenticated appcast and tauri endpoints. On download the ticket's user must still exist and be active. Rotating
`JWT_SIGNING_KEY` invalidates outstanding tickets; the next check mints new ones.

**Details the clients and the web page rely on** (`server/internal/releases`):

- `channel` defaults to `stable` when omitted; anything else but `stable`/`dev` is `400 invalid_channel`.
- `arch` is required by the appcast and defaults to `x86_64` for tauri. Values other than `arm64`, `x86_64`, `universal` are
  `400 invalid_arch`.
- Nothing published (no `latest.json`, the platform missing from it, or OSS not configured on the server): `latest` answers
  `{"channel":"stable","platforms":{}}`, the appcast is a valid feed with no `<item>`, tauri answers `204`, download answers `404`.
- `latest`: `notes` is always present (`""` when there are none). A platform appears only when its build lists at least one artifact for it.
  Signatures are not included.
- Appcast: `Content-Type: application/xml; charset=utf-8`. The prefixed `sparkle:` names are written literally and declared on `<rss>`.
  Notes go in `<description sparkle:format="plain-text">` (omitted when empty); `<pubDate>` is RFC 1123 with a numeric zone.
- Tauri also answers `204` when the newer build has no `nsis` artifact for `arch`. The appcast does not fall back to an older build when the
  latest one has no artifact for `arch`.
- All answers carry `Cache-Control: no-store`; they hold per-user tickets.
- Download checks credentials before anything else, so a caller without them gets `401` whether or not the file exists. Error codes:
  no credentials `401 unauthorized`; a ticket that is invalid, expired or for another file, with no valid session either,
  `401 invalid_ticket`; an expired Bearer/cookie with no ticket `401 auth_expired`; a disabled user `403 account_disabled`; unknown
  channel, build or file `404 not_found`. Errors use the server's usual body `{"ok":false,"code":"…","error":"…"}`.
- Manifest read failures (other than "not found") answer `500 releases_unavailable`. Missing manifests are cached for 60 s like present ones,
  so a new publish shows up within a minute.

**Never send a Bearer token to OSS.** reqwest drops `Authorization` on a cross-host redirect. Sparkle attaches `httpHeaders` to downloads too,
so the Mac client removes `Authorization` from the download request (the ticket already authorizes it); OSS rejects a request that carries both a
header signature and a query signature.

## Publishing

`server/cmd/releases-publish` (Go, reuses `storage.OSSV4Client` and the `releases` manifest types):

```text
go run ./cmd/releases-publish --channel stable --version 1.3.0 --build 202612061200 --commit <sha> \
    [--notes-file notes.txt] [--dry-run] <dir>
```

It scans `<dir>` (not recursively): `*.dmg` → macOS (arch from the `-universal`/`-arm64`/`-x86_64` suffix; signature from
`<file>.sparkle-sig`), `*-setup.exe` → Windows NSIS (arch `x64` → `x86_64`; signature from `<file>.sig`), `*.msi` → Windows MSI. Other files
are skipped with a note on stderr. It computes size and sha256, uploads, writes `release.json`, then updates `latest.json`. A DMG without
`.sparkle-sig` or a setup.exe without `.sig` is an error. Credentials come from env: `RELEASES_OSS_REGION`, `RELEASES_OSS_ENDPOINT`,
`RELEASES_OSS_BUCKET`, `RELEASES_OSS_ACCESS_KEY_ID`, `RELEASES_OSS_ACCESS_KEY_SECRET`, `RELEASES_OSS_PREFIX` (the full `R`).

- Signature sidecars are trimmed of whitespace. `.sparkle-sig` holds the bare base64 signature (`sign_update -p`); sign_update's default
  output `sparkle:edSignature="…" length="…"` is accepted too. `.sig` is Tauri's file as written.
- `--version`, `--build`, `--channel` and `--commit` are required and validated with the manifest rules above.
- `RELEASES_OSS_REGION` may be empty (derived from the endpoint). `RELEASES_OSS_PREFIX` is required and must equal the server's
  `OSS_RELEASES_PREFIX` (or its default).
- `--dry-run` prints the upload list, `release.json` and `latest.json` and uploads nothing. With credentials it reads the current
  `latest.json` to show the real merge; without them it assumes nothing is published.
- `latest.json` never moves backwards: if it already points a platform of this run at a higher build, the run fails before uploading
  anything. The same build again (a re-run) is fine and overwrites its files.
- Files over 32 MiB are uploaded in 16 MiB parts; each request is retried 3 times; a failed multipart upload is aborted. Exit code is
  non-zero on any failure (`2` for bad usage), and `latest.json` is untouched unless every earlier step succeeded.

CI (GitHub Actions secrets):

- `SPARKLE_ED_PRIVATE_KEY`: base64 Ed25519 private key for Sparkle's `sign_update --ed-key-file`. The public key is committed in `Info.plist`
  (`SUPublicEDKey`).
- `TAURI_SIGNING_PRIVATE_KEY`, `TAURI_SIGNING_PRIVATE_KEY_PASSWORD`: Tauri's minisign key. The public key is committed in `tauri.conf.json`
  (`plugins.updater.pubkey`). `bundle.createUpdaterArtifacts` stays `false` in the committed `tauri.conf.json` so local and E2E `tauri build`
  runs succeed without the private key; CI turns it on via `--config '{"bundle":{"createUpdaterArtifacts":true}}'` when the key is set.
- The `RELEASES_OSS_*` values above.

`release.yml` publishes both desktop platforms to `stable` on `v*` tag pushes. A manual run with `publish_release=true` selects
`all` (default), `windows` or `macos`. A single-platform run skips Docker and passes only that platform's artifacts to the publisher,
so the other platform's pointer stays unchanged. Missing OSS credentials or any selected platform's update signature cause a warning
and skip the OSS upload. `dev-build.yml` always builds apps on channel `dev` so dev builds never offer themselves `stable` updates,
and publishes to `dev` only when `publish_updates=true` (failing if required secrets are missing).
Both refuse to publish a Mac build whose designated requirement differs from `scripts/macos-release/expected-requirement.txt` ([workflow](../release/workflow.md#pinned-macos-signing-identity)).

## Clients

- **Mac** (`App/Updater.swift`, URL building in `BlurtCore/UpdateFeed.swift`): Sparkle starts only when `SUPublicEDKey` is valid. The feed URL
  comes from the delegate (`feedURLString(for:)`): `<team server>/api/v1/releases/appcast.xml?channel=<channel>&arch=<arch>`, `arch` being
  the running process's (`arm64`, or `x86_64` also under Rosetta). `Info.plist` has no `SUFeedURL`. Signed out or without a server, no check
  runs: "Check for Updates…" greys out, and `updater(_:mayPerform:)` refuses a scheduled check (Sparkle keeps its daily schedule) and runs it
  once the session is back. Before each check, `updater(_:mayPerform:)` sets `httpHeaders` to `Authorization: Bearer <access token>`
  (Sparkle 2.10 asks the delegate before it reads `httpHeaders` for the feed request); the menu refreshes the token first, and a scheduled
  check with under a minute left on the token refreshes it and runs again. `updater(_:willDownloadUpdate:with:)` removes `Authorization`
  from the download request (it is the request Sparkle then downloads). Checks once a day (`SUScheduledCheckInterval` 86400,
  `SUEnableAutomaticChecks` on) and from the menu.
- **Mac builds** (`scripts/macos-release/build.sh`, [README](../../scripts/macos-release/README.md)): `--channel stable|dev`,
  `--build` exactly 12 digits; with `SPARKLE_ED_KEY_FILE` (base64 32-byte seed, the `generate_keys -x` format) it writes
  `<dmg>.sparkle-sig` (the base64 `edSignature` alone, no newline) after checking it against the app's `SUPublicEDKey`.
- **Windows** (`housekeeping.rs`): the endpoint is `<team server>/api/v1/releases/tauri?channel=…&arch=x86_64&build=<YAPPER_BUILD_NUMBER>`
  with `.header("Authorization", "Bearer …")` from `team_auth`, and `.version_comparator(|_, _| true)`. `updates_configured()` needs the
  pubkey, a server URL and a signed-in user. Install mode stays `passive`.
- **Web** (`web/apps/admin`): the download section reads `/api/v1/releases/latest?channel=stable`. Nothing published yet: an empty state, no
  GitHub fallback. The sign-in page shows no download card.
