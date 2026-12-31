# Development, Dev Builds & Release Workflow

## Branch Model

- **`dev`**: primary day-to-day development branch. All regular feature work and bug fixes land on `dev` first.
- **`main`**: release-ready branch. Product changes enter `main` via Pull Request from `dev`, gated by CI and E2E verification.

## 1. Day-to-Day Development (`dev`)

1. Work on `dev` (or short-lived topic branches merged into `dev`).
2. Run relevant local unit tests (Python / Rust / Go / Web) and `python3 tools/copy-check.py` with the [base for the change](../design/copy.md#choosing-the-review-scope) before pushing.
3. Push commits to `origin/dev`.

## 2. On-Demand Dev Test Builds (No Release)

When you want an installable desktop app from `dev` for manual testing (typically macOS), trigger the **`Dev Build`** workflow (`.github/workflows/dev-build.yml`) manually:

```bash
# Default: macOS Apple Silicon (host) DMG artifact only
gh workflow run dev-build.yml --ref dev

# Optional: build macOS Universal DMG, Windows installers, or both
gh workflow run dev-build.yml --ref dev -f platform=macos -f macos_arch=universal
gh workflow run dev-build.yml --ref dev -f platform=windows
gh workflow run dev-build.yml --ref dev -f platform=all

# Optional: publish a dev-channel test update to OSS (fails if update/OSS secrets are missing)
gh workflow run dev-build.yml --ref dev -f platform=macos -f publish_updates=true
gh workflow run dev-build.yml --ref dev -f platform=all -f macos_arch=universal -f publish_updates=true
```

Or run it in GitHub Actions UI: **Actions → Dev Build → Run workflow → Branch: `dev`**.

- Downloads appear as workflow **Artifacts** (`Yapper-macOS-dev-<sha>` / `Yapper-Windows-dev-<sha>`, retained 14 days), including update signature sidecars (`.sparkle-sig` / `.exe.sig`) when signing secrets are configured.
- Every dev build uses channel `dev` (even when `publish_updates=false`) and shares one UTC `YYYYMMDDHHMM` build number across platforms per run, so a dev build never offers itself `stable` updates.
- When `publish_updates=true`, the `publish-updates` job publishes the built platform(s) to the `dev` channel in OSS via `server/cmd/releases-publish`. Single-platform runs update only that platform's pointer in `dev/latest.json`. If required signing or OSS secrets are missing, the publish job fails.
- **Testing a dev-channel auto-update**: install a `dev`-channel build from workflow artifacts (or an earlier published `dev` build), sign in to the team server, then run `dev-build.yml` again with `-f publish_updates=true` (at least one minute later so the UTC `YYYYMMDDHHMM` build number is higher) and trigger Check for Updates in the app.
- Uses the repository's configured macOS signing secrets (`YAPPER_APPLE_CERT_P12` or `YAPPER_LOCAL_SIGNING_P12`) when present so macOS permissions (Screen Recording, Microphone, Accessibility) persist across test installs.
- Checks the built app's designated requirement against [`scripts/macos-release/expected-requirement.txt`](../../scripts/macos-release/expected-requirement.txt) (see [Pinned macOS signing identity](#pinned-macos-signing-identity)). On a mismatch the run fails when `publish_updates=true`; otherwise it warns and drops the `.sparkle-sig` sidecar, so the DMG is still downloadable for manual testing but can't be published as an update.
- Dev-channel publishes run one at a time (concurrency group `releases-publish-dev`), and stable publishes likewise (`releases-publish-stable`), so two runs never rewrite `latest.json` at once. GitHub keeps only one waiting job per group: if a third run arrives, the older waiting one is cancelled and must be re-run.
- Never creates a GitHub Release, never tags the repo, and never pushes Docker images.

> Note: GitHub Actions requires `dev-build.yml` to exist on the default branch (`main`) before `workflow_dispatch` can invoke it on `dev`.

## 3. Merging to `main` (PR + CI + E2E)

Both workflows skip PRs and pushes that change only `site/`. The landing page is
[tested and published manually](../../site/README.md). Mixed changes still run the product checks.

1. Open a Pull Request from `dev` to `main`.
2. GitHub Actions automatically runs:
   - **[`ci.yml`](../../.github/workflows/ci.yml)**: Go vet/tests/Docker build, Web typecheck/unit tests/build, and `tools/copy-check.py`.
   - **[`e2e.yml`](../../.github/workflows/e2e.yml)**: Offline E2E verification across Ubuntu (Admin & Cloud API), macOS (native `Yapper.app`), and Windows (Tauri `yapper.exe`), publishing screenshot reports.
3. Merge the PR into `main` after checks pass.

## 4. Official Releases (`main`)

After merging into `main`, publish an official release via **[`release.yml`](../../.github/workflows/release.yml)**:

- **Tag trigger (standard)**:
  ```bash
  git checkout main && git pull
  git tag v1.3.0
  git push origin v1.3.0
  ```
- **Manual dispatch**: Run **Actions → Release → Run workflow** on `main`. Choose `platform`, enter the new version and set
  `publish_release = true`. Leave it off to build artifacts without publishing.

| Trigger | Desktop installers and stable updates | Server image |
|---|---|---|
| Push a `v*` tag or select `all` (default) | macOS and Windows | Yes |
| Select `windows` | Windows NSIS and MSI | No |
| Select `macos` | macOS Universal DMG | No |

For a Windows-only patch, dispatch the workflow directly on the merged commit via `main`.
Use an unused version. Pushing a tag yourself would start a full release.

```bash
gh workflow run release.yml --ref main -f platform=windows -f version=1.9.1 -f publish_release=true
```

The workflow creates the GitHub Release at the selected commit. For a single platform, only its artifacts are
downloaded for publication, only its update signature is required, and the other platform keeps its previous
`stable/latest.json` build. Check the GitHub assets and the publisher's final line in the OSS job.

A full release uses one shared UTC `YYYYMMDDHHMM` build number per run on channel `stable` and publishes:
- macOS Universal DMG + `.sha256` to GitHub Releases
- Windows NSIS (`.exe`) + MSI (`.msi`) + `.sha256` to GitHub Releases
- Server Docker image to `ghcr.io/<owner>/yapper-server`
- Signed desktop update archives and manifests (`release.json`, `latest.json`) to the `stable` channel in OSS via `server/cmd/releases-publish` (when the update signing and OSS secrets are configured; if any are missing, `publish-updates` logs a warning and skips without failing the GitHub Release). Annotated tag messages (`git tag -a v1.3.0 -m "..."`) are forwarded as `--notes-file`.
- If the macOS app's designated requirement doesn't match [`scripts/macos-release/expected-requirement.txt`](../../scripts/macos-release/expected-requirement.txt), the macOS job fails, so neither the GitHub Release nor the update is published.

### Rollback (No Downgrades)

Desktop auto-updates never downgrade: Sparkle refuses a lower `CFBundleVersion`, and the team server only offers a strictly higher `YYYYMMDDHHMM` build number (see [docs/design/updates.md](../design/updates.md)). To roll back a bad release, revert or check out the known-good commit and publish a **new build** (new tag or manual `release.yml` dispatch with `publish_release=true`, or `dev-build.yml` with `publish_updates=true` on `dev`) so it gets a higher build number.

## Signing & Update Publishing Secrets (GitHub Actions)

Configure in **Settings → Secrets and variables → Actions**:

### macOS App Code Signing
- **Persistent local signing (Option 1)**: `YAPPER_LOCAL_SIGNING_P12` (base64 `.p12`), `YAPPER_LOCAL_SIGNING_PASS`.
- **Apple Developer ID + Notarization (Option 2)**: `YAPPER_APPLE_CERT_P12`, `YAPPER_APPLE_CERT_PASSWORD`, `YAPPER_SIGN_IDENTITY`, `YAPPER_TEAM_ID`, plus `NOTARY_APPLE_ID`, `NOTARY_TEAM_ID`, `NOTARY_PASSWORD`.

### Pinned macOS signing identity

macOS keys each user's Microphone, Screen Recording and Accessibility grants to the app's **designated requirement**, which comes from the signing certificate. An update signed by a different identity silently wipes those grants for everyone who installs it. That can happen by accident: if both the Developer ID and the `YAPPER_LOCAL_SIGNING_*` secrets are unavailable, `sign.sh` creates a brand-new self-signed certificate for that run.

So the expected requirement is pinned in [`scripts/macos-release/expected-requirement.txt`](../../scripts/macos-release/expected-requirement.txt) (currently the persistent local identity, `CN=Yapper Local Code Signing`, SHA-1 `48B0A5D5…D2E1`). After `build.sh`, both `release.yml` and `dev-build.yml` mount the DMG read-only and compare `codesign -d -r-` of `Yapper.app` with that line (whitespace and case ignored). The result is the macOS job's `identity_ok` output, and `publish-updates` requires it to be `true`.

**Changing the signing identity is a deliberate, reviewed edit to that file**, never a side effect of changing secrets. Before doing it (for example moving to Developer ID), accept that every existing user will have to grant the permissions again after the update, and say so in the release notes. Then update the file in the same PR as the secrets change; read the new line from `codesign -d -r- Yapper.app` on a build signed with the new identity and strip its leading `designated => ` prefix.

### Desktop Auto-Update Signing
Public keys are committed in the repo (`SUPublicEDKey` in `skills/blurt/recorder/macos/Info.plist` for macOS; `plugins.updater.pubkey` in `apps/desktop/src-tauri/tauri.conf.json` for Windows). Keep the matching private keys in GitHub Actions secrets:
- `SPARKLE_ED_PRIVATE_KEY`: base64-encoded Ed25519 private seed passed via a temporary `0600` file (`SPARKLE_ED_KEY_FILE`) to `scripts/macos-release/build.sh` so Sparkle's `sign_update` writes `<dmg>.sparkle-sig`.
- `TAURI_SIGNING_PRIVATE_KEY`: Tauri minisign private key content used during `pnpm tauri build` (with `--config` enabling `bundle.createUpdaterArtifacts`) to write `<installer>-setup.exe.sig`.
- `TAURI_SIGNING_PRIVATE_KEY_PASSWORD`: password for `TAURI_SIGNING_PRIVATE_KEY` (optional / empty string if the key has no password).

When a signing secret is absent, the platform build still succeeds without a `.sparkle-sig` / `.exe.sig` sidecar and emits a workflow warning that updates cannot be published.

### OSS Release Publishing
Used by `server/cmd/releases-publish` in `release.yml` (`stable`) and `dev-build.yml` (`dev` when `publish_updates=true`):
- `RELEASES_OSS_REGION` (optional): OSS region (for example `cn-hangzhou`); derived from the endpoint when empty.
- `RELEASES_OSS_ENDPOINT`: OSS endpoint URL (for example `https://oss-cn-hangzhou.aliyuncs.com`).
- `RELEASES_OSS_BUCKET`: OSS bucket storing release archives and JSON manifests.
- `RELEASES_OSS_ACCESS_KEY_ID`: AccessKey ID with read/write access to the releases prefix.
- `RELEASES_OSS_ACCESS_KEY_SECRET`: AccessKey Secret paired with `RELEASES_OSS_ACCESS_KEY_ID`.
- `RELEASES_OSS_PREFIX` (required): full key prefix matching `OSS_RELEASES_PREFIX` on the team server (for example `releases` or `<OSS_PREFIX>/releases`).
