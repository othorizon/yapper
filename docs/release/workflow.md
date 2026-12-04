# Development, Dev Builds & Release Workflow

## Branch Model

- **`dev`**: primary day-to-day development branch. All regular feature work and bug fixes land on `dev` first.
- **`main`**: release-ready branch. Changes enter `main` via Pull Request from `dev`, gated by CI and E2E verification.

## 1. Day-to-Day Development (`dev`)

1. Work on `dev` (or short-lived topic branches merged into `dev`).
2. Run relevant local unit tests (Python / Rust / Go / Web) and `python3 tools/copy-check.py` before pushing.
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
```

Or run it in GitHub Actions UI: **Actions → Dev Build → Run workflow → Branch: `dev`**.

- Downloads appear as workflow **Artifacts** (`Yapper-macOS-dev-<sha>` / `Yapper-Windows-dev-<sha>`, retained 14 days).
- Uses the repository's configured macOS signing secrets (`YAPPER_APPLE_CERT_P12` or `YAPPER_LOCAL_SIGNING_P12`) when present so macOS permissions (Screen Recording, Microphone, Accessibility) persist across test installs.
- Never creates a GitHub Release, never tags the repo, and never pushes Docker images.

> Note: GitHub Actions requires `dev-build.yml` to exist on the default branch (`main`) before `workflow_dispatch` can invoke it on `dev`.

## 3. Merging to `main` (PR + CI + E2E)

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
- **Manual dispatch**: Run **Actions → Release → Run workflow** on `main` with `publish_release = true` (and optional `version`).

This builds and publishes:
- macOS Universal DMG + `.sha256` to GitHub Releases
- Windows NSIS (`.exe`) + MSI (`.msi`) + `.sha256` to GitHub Releases
- Server Docker image to `ghcr.io/<owner>/yapper-server`

## Signing Secrets (GitHub Actions)

Configure in **Settings → Secrets and variables → Actions**:
- **Persistent local signing (Option 1)**: `YAPPER_LOCAL_SIGNING_P12` (base64 `.p12`), `YAPPER_LOCAL_SIGNING_PASS`.
- **Apple Developer ID + Notarization (Option 2)**: `YAPPER_APPLE_CERT_P12`, `YAPPER_APPLE_CERT_PASSWORD`, `YAPPER_SIGN_IDENTITY`, `YAPPER_TEAM_ID`, plus `NOTARY_APPLE_ID`, `NOTARY_TEAM_ID`, `NOTARY_PASSWORD`.
