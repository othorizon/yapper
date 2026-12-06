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
YAPPER_BUILD_NUMBER=$(date -u +%Y%m%d%H%M) \
scripts/macos-release/build.sh --arch host --out "$PWD/dist/macos"
```

Common options / environment variables:
- `--build YYYYMMDDHHMM` (or `YAPPER_BUILD_NUMBER`) — the build: exactly 12 digits, a UTC timestamp, written as `CFBundleVersion`.
  Sparkle and the team server compare it (higher is newer), so CI computes it once per run and passes the same value to every platform
- `--arch host|universal` (or `YAPPER_ARCH`) — `host` builds native arch only; `universal` builds `arm64` + `x86_64`
- `--channel stable|dev` (or `YAPPER_UPDATE_CHANNEL`, default `stable`) — the update channel, written into `Info.plist` (`YapperUpdateChannel`)
- `--server-url URL` (or `YAPPER_DEFAULT_SERVER_URL`) — optional default Team Server URL written into `Info.plist` (`YapperDefaultServerURL`)
- `SPARKLE_ED_KEY_FILE=path` — sign the DMG for Sparkle (below)
- `YAPPER_SIGN_MODE=local|developer-id` — persistent local certificate (default) or Apple Developer ID + notarization
- `YAPPER_SPARKLE=0` — leave Sparkle out (an app with no updater). Default `1`
- `--sparkle-public-key BASE64` (or `YAPPER_SPARKLE_PUBLIC_KEY`) — **tests only**: replaces `SUPublicEDKey`, for builds signed with a throwaway key

Outputs (gitignored):
- `dist/macos/Yapper-<version>-<build>-<arch>.dmg` (`<arch>` = `universal`, or `arm64` / `x86_64` for `--arch host`)
- `dist/macos/Yapper-<version>-<build>-<arch>.dmg.sha256`
- `dist/macos/Yapper-<version>-<build>-<arch>.dmg.sparkle-sig` — only with `SPARKLE_ED_KEY_FILE`

## Updates (Sparkle)

The app updates itself with Sparkle 2 from the team server it is signed in to ([docs/design/updates.md](../../docs/design/updates.md)).
The DMG is the update archive. What a build needs:

- **Public key**: committed in `skills/blurt/recorder/macos/Info.plist` (`SUPublicEDKey`). Don't change it per build.
- **Private key**: the GitHub secret `SPARKLE_ED_PRIVATE_KEY`, the base64 of a 32-byte Ed25519 seed (the format of Sparkle's
  `generate_keys -x`, which `sign_update --ed-key-file` reads as is). Write it to a file only the job can read and pass the path:

  ```sh
  KEY="$RUNNER_TEMP/sparkle.key"; ( umask 077; printf '%s' "$SPARKLE_ED_PRIVATE_KEY" > "$KEY" )
  SPARKLE_ED_KEY_FILE="$KEY" scripts/macos-release/build.sh --version "$V" --build "$BUILD" --channel stable --arch universal --out dist/macos
  rm -f "$KEY"
  ```

  build.sh downloads `sign_update` from the same checksum-pinned Sparkle release as `Package.swift`, signs the finished DMG, checks
  the signature against the `SUPublicEDKey` inside the app, and writes the base64 `edSignature` alone (no newline) to
  `<dmg>.sparkle-sig`, which `server/cmd/releases-publish` reads. Any failure there fails the build and removes the DMG.
- A key pair for tests: `openssl genpkey -algorithm ed25519 -out k.pem; openssl pkey -in k.pem -outform DER | tail -c 32 | base64 > seed.b64`;
  public key: `openssl pkey -in k.pem -pubout -outform DER | tail -c 32 | base64`. Pass it with `--sparkle-public-key`.

Signing an app with Sparkle (`sign.sh`): Sparkle's nested code is signed first, innermost first, with the same identity
(XPC services if any, `Versions/B/Autoupdate`, `Versions/B/Updater.app`, the framework), then the app. A self-signed (`local`)
app also gets `com.apple.security.cs.disable-library-validation`: library validation compares Team IDs and a self-signed
certificate has none, so without it the app can't load its own Sparkle.framework. Developer ID builds don't get it (same Team ID).
The designated requirement stays `identifier "dev.easyagentteam.yapper" and certificate leaf = H"<sha1>"`; sign.sh checks it,
because the microphone and screen-recording grants depend on it.

### One-time step on a Mac that already has a local signing identity

`sign.sh` refuses to use an existing identity when `signer.m` has changed since the helper was built
(`Restore the original local signing helper to use this identity.`): the private keychain trusts only that helper. This change
updated `signer.m` (it now takes the entitlements as a file). On a build Mac set up before it, review the `signer.m` diff, then
restore the same identity into a fresh keychain, which builds and trusts the new helper:

```sh
D="$HOME/Library/Application Support/Yapper Signing"
B=.private/apple-signing                             # or $YAPPER_SIGN_EXPORT_DIR
ls "$B/yapper-local-signing.p12" "$B/yapper-local-signing.pass" || echo "STOP: no backup"
scripts/macos-release/sign.sh --info                 # note "sha1"
mv "$D" "$D.before-sparkle"                          # keep it until the new one is checked
scripts/macos-release/sign.sh                        # restores from .private/apple-signing/yapper-local-signing.p12 (+ .pass)
scripts/macos-release/sign.sh --info                 # the same "sha1": TCC grants and updates carry over
rm -rf "$D.before-sparkle"
```

Restore from elsewhere with `YAPPER_SIGN_RESTORE_DIR=<dir with yapper-local-signing.p12 and .pass>`. Check the backup first:
with none, `sign.sh` quietly makes a **new** identity. Without the backup the identity can't be recovered: a new one changes the designated requirement, and every user has to grant the microphone and
screen recording again. CI restores the identity from its secret into a new directory on every run, so it needs nothing.

## Apple Developer ID + Notarization

Pass `YAPPER_SIGN_MODE=developer-id`, `YAPPER_SIGN_IDENTITY`, and notary credentials (`YAPPER_NOTARY_PROFILE` or App Store Connect API key env vars), or configure the corresponding GitHub Actions Secrets documented in [docs/release/workflow.md](../../docs/release/workflow.md).
