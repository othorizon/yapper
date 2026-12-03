# Private Release Data (`.private/`)

Sensitive release, signing, and deployment files for **Yapper** (`dev.easyagentteam.yapper`) live under the gitignored `.private/` directory at the repository root. Nothing under `.private/` is ever committed or pushed to the open-source repository.

## Directory Layout

```text
.private/
├── macos-build.env         # Optional team build defaults (e.g. YAPPER_DEFAULT_SERVER_URL, YAPPER_ARCH)
├── release-runbook.md      # Optional team-local build host & release SOP
├── apple-signing/          # macOS code-signing backups & optional signing.env
│   ├── yapper-local-signing.p12        # Encrypted PKCS#12 backup (Option 1)
│   ├── yapper-local-signing.pass       # chmod 600 passphrase for the .p12 backup
│   ├── yapper-local-signing.cer        # Public DER certificate
│   ├── yapper-local-signing.pem        # Public PEM certificate
│   ├── yapper-local-signing.meta.json  # Public SHA-1 / SHA-256 fingerprints & expiry
│   ├── signing.env                     # Optional overrides (e.g. Developer ID switch)
│   └── AuthKey_<KEYID>.p8              # Optional App Store Connect API key (Option 2)
├── eat-oidc/               # Local EAT Portal OIDC client credentials & env files
│   └── production.env                  # OIDC_CLIENT_ID / OIDC_CLIENT_SECRET / etc.
└── release/                # Local release staging & downloaded signed DMGs / checksums
```

## Git Ignore Guarantees

The repository `.gitignore` excludes:
- `.private/`
- `*.p12`, `*.p8`, `*.mobileprovision`
- `/dist/`
- `.yapper/` and `.blurt/`

Verify before any commit or push:

```sh
git check-ignore -v .private/apple-signing/test.p12
git status --ignored
```

## Signing Modes (`scripts/macos-release/`)

### Option 1 (Default): Persistent 10-Year Local Code Signing
`scripts/macos-release/sign.sh` creates or reuses a dedicated 10-year RSA 3072 code-signing identity (`Yapper Local Code Signing`) stored in an owner-only keychain on the macOS build host:

- Host keychain directory: `~/Library/Application Support/Yapper Signing/`
- Does **not** touch the system root trust store or the user login keychain search list.
- Pins designated requirements to both Bundle ID and leaf certificate SHA-1:
  - App: `identifier "dev.easyagentteam.yapper" and certificate leaf = H"<CERT_SHA1>"`
  - DMG: `identifier "dev.easyagentteam.yapper.dmg" and certificate leaf = H"<CERT_SHA1>"`
- Exports an encrypted `.p12` backup + public `.cer`/`.pem`/fingerprint metadata into `.private/apple-signing/` (or `YAPPER_SIGN_EXPORT_DIR`) so the exact same identity can be restored on another Mac without breaking macOS TCC permissions or Keychain ACL continuity across updates.

### Restoring the Option 1 Identity on a New Build Host

Copy `.private/apple-signing/yapper-local-signing.p12`, `yapper-local-signing.pass`, and `yapper-local-signing.pem` to the new build host, then run:

```sh
YAPPER_SIGN_RESTORE_DIR=/path/to/apple-signing scripts/macos-release/sign.sh
```

### Option 2 (Zero-Code-Change Upgrade): Apple Developer ID + Notarization

When ready to switch to an official Apple Developer ID certificate and Apple notarization, create `.private/apple-signing/signing.env` (chmod `600`) with:

```sh
YAPPER_SIGN_MODE=developer-id
YAPPER_SIGN_IDENTITY="Developer ID Application: EasyAgentTeam Inc. (TEAMID1234)"
YAPPER_TEAM_ID="TEAMID1234"

# Option A: notarytool keychain profile (created via `xcrun notarytool store-credentials`)
YAPPER_NOTARY_PROFILE="yapper-notary"

# Option B: App Store Connect API key in .private/apple-signing/
# YAPPER_NOTARY_KEY_PATH="$PWD/.private/apple-signing/AuthKey_XXXXXXXXXX.p8"
# YAPPER_NOTARY_KEY_ID="XXXXXXXXXX"
# YAPPER_NOTARY_ISSUER_ID="00000000-0000-0000-0000-000000000000"
```

No build script edits are needed: `scripts/macos-release/build.sh` and `scripts/macos-release/sign.sh` automatically source `.private/apple-signing/signing.env` when present, sign with Developer ID + secure timestamp + Hardened Runtime, submit to `xcrun notarytool submit --wait`, and run `xcrun stapler staple`.
