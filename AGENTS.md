# Working on Yapper

- **User-facing copy** follows [the copy guide](docs/design/copy.md) on every platform and in every language.
  Give anyone writing strings the guide and the agreed terms. Run `python3 tools/copy-check.py` with the
  [base for the change](docs/design/copy.md#choosing-the-review-scope) and read every line it prints.
- **Copy review** before a PR that adds or rewords strings and before a release follows
  [the judge workflow](docs/design/copy.md#the-judge). Give an independent [Copy Judge](.claude/agents/copy-judge.md)
  the user's task and the strings in context. Only serious findings trigger re-review. Run engineering checks in parallel.
- **Design docs** in docs/design say why things are the way they are, with measurements. Read the one for the area you change, and update it.
- **The phone ↔ computer wire** has three implementations kept in sync by `tests/remote-vectors/vectors.json`
  ([docs/design/remote-protocol.md](docs/design/remote-protocol.md)).
- **Branching, dev builds & releases** ([docs/release/workflow.md](docs/release/workflow.md)):
  - Day-to-day development happens on the `dev` branch.
  - Always build testable macOS / Windows installers via GitHub Actions `.github/workflows/dev-build.yml` (never use a separate macOS instabox/build host; does not publish a Release):
    - macOS (default `host`/arm64 DMG): `gh workflow run dev-build.yml --ref dev` (add `-f macos_arch=universal` for Universal DMG)
    - Windows (NSIS + MSI): `gh workflow run dev-build.yml --ref dev -f platform=windows`
    - Both platforms: `gh workflow run dev-build.yml --ref dev -f platform=all`
  - Open a PR from `dev` to `main` to run CI and E2E verification; once merged into `main`, cut a `v*` tag (or trigger
    `.github/workflows/release.yml` with `publish_release=true`) to publish the official release.
  - macOS builds use [scripts/macos-release/build.sh](scripts/macos-release/build.sh) (not `scripts/release-mac.sh`);
    see [scripts/macos-release/README.md](scripts/macos-release/README.md).

## Agent skills

### Test sandboxes

For Windows, macOS, or iOS Simulator testing, see the [sandbox guide](.private/sandboxes.md).

### Issue tracker

Issues live in GitHub Issues for othorizon/yapper, managed with the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

The five default labels: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` and `docs/adr/` at the repo root. See `docs/agents/domain.md`.
