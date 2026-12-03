# Yapper macOS Release & Stable Code Signing

Repeatable macOS release packaging for **Yapper** (`dev.easyagentteam.yapper`, `You yap. We type.`).

## Quick Build (Option 1 — Persistent 10-Year Local Code Signing)

Run on the macOS build host from the repo root:

```sh
DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer \
YAPPER_VERSION=1.2.2 \
YAPPER_BUILD_NUMBER=2026120301 \
YAPPER_DEFAULT_SERVER_URL=https://yapper.example.com \
scripts/macos-release/build.sh --out "$PWD/dist/macos"
```

Optional local build defaults (gitignored, auto-loaded by `build.sh` when present):
- `.private/macos-build.env` — set team-specific defaults such as `YAPPER_DEFAULT_SERVER_URL` (written into `Info.plist` as `YapperDefaultServerURL`, never hardcoded in source) and `YAPPER_ARCH`
- `.private/release-runbook.md` — optional team-local build host & distribution SOP

Outputs (gitignored):
- `dist/macos/Yapper-<version>-<build>-universal.dmg`
- `dist/macos/Yapper-<version>-<build>-universal.dmg.sha256`

Private signing backups (gitignored, chmod `600`, never committed or logged):
- `.private/apple-signing/yapper-local-signing.p12`
- `.private/apple-signing/yapper-local-signing.pass`
- `.private/apple-signing/yapper-local-signing.cer` / `.pem` / `.meta.json`

## Switching to Apple Developer ID + Notarization (Zero Code Changes)

Create `.private/apple-signing/signing.env` (chmod `600`) with `YAPPER_SIGN_MODE=developer-id`, `YAPPER_SIGN_IDENTITY`, and notarytool credentials. See [docs/release/private-data.md](../../docs/release/private-data.md) for the full schema and restore instructions.
