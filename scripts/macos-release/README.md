# Yapper macOS Release & Stable Code Signing

Repeatable macOS packaging for **Yapper** (`dev.easyagentteam.yapper`, `You yap. We type.`).

In normal development, builds run on GitHub Actions rather than a dedicated macOS build box (see [docs/release/workflow.md](../../docs/release/workflow.md)):
- **Dev test builds (`dev` branch)**: manually trigger `.github/workflows/dev-build.yml` (`gh workflow run dev-build.yml --ref dev`), which defaults to a fast Apple Silicon (`host`) DMG artifact.
- **Official releases (`main` branch)**: push a `v*` tag or run `.github/workflows/release.yml` with `publish_release=true` for a Universal (`arm64` + `x86_64`) DMG.

## Local Build (macOS)

Run on a macOS machine from the repo root:

```sh
DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer \
YAPPER_VERSION=1.2.2 \
YAPPER_BUILD_NUMBER=2026120301 \
scripts/macos-release/build.sh --arch host --out "$PWD/dist/macos"
```

Common options / environment variables:
- `--arch host|universal` (or `YAPPER_ARCH`) — `host` builds native arch only; `universal` builds `arm64` + `x86_64`
- `--server-url URL` (or `YAPPER_DEFAULT_SERVER_URL`) — optional default Team Server URL written into `Info.plist` (`YapperDefaultServerURL`)
- `YAPPER_SIGN_MODE=local|developer-id` — persistent local certificate (default) or Apple Developer ID + notarization

Outputs (gitignored):
- `dist/macos/Yapper-<version>-<build>-<arch>.dmg`
- `dist/macos/Yapper-<version>-<build>-<arch>.dmg.sha256`

## Apple Developer ID + Notarization

Pass `YAPPER_SIGN_MODE=developer-id`, `YAPPER_SIGN_IDENTITY`, and notary credentials (`YAPPER_NOTARY_PROFILE` or App Store Connect API key env vars), or configure the corresponding GitHub Actions Secrets documented in [docs/release/workflow.md](../../docs/release/workflow.md).
