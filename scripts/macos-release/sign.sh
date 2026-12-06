#!/usr/bin/env bash
# Prepare, reuse, or apply the Yapper macOS signing identity.
#
# Modes (controlled via env or .private/apple-signing/signing.env):
#   YAPPER_SIGN_MODE=local (default, Option 1):
#     Uses a dedicated 10-year RSA 3072 self-signed identity stored in an owner-only
#     keychain under ~/Library/Application Support/Yapper Signing/ without touching
#     the system root trust store or user login keychain search list.
#     Exports an encrypted .p12 backup + public .cer/.pem/metadata into
#     .private/apple-signing/ (never printed to stdout/stderr).
#   YAPPER_SIGN_MODE=developer-id (Option 2):
#     Signs with an official Apple Developer ID Application certificate, Hardened Runtime,
#     and secure timestamp, and optionally notarizes + staples DMGs via notarytool.
#
# Usage:
#   scripts/macos-release/sign.sh                  # ensure identity exists; print public SHA-1
#   scripts/macos-release/sign.sh --info           # print public fingerprint/subject/expiry JSON
#   scripts/macos-release/sign.sh <path/to/Yapper.app|*.dmg>
#
# An app with Sparkle (Contents/Frameworks/Sparkle.framework) has its nested code signed first, innermost first and
# with the same identity: XPC services (if any), Versions/B/Autoupdate, Versions/B/Updater.app, then the framework.
# A self-signed app also gets com.apple.security.cs.disable-library-validation: library validation compares Team IDs,
# and a self-signed certificate has none (docs/design/updates.md). Developer ID builds don't need it.
set -euo pipefail
set +x
umask 077

HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)

SIGN_ENV="${YAPPER_SIGN_ENV:-$ROOT/.private/apple-signing/signing.env}"
if [ -f "$SIGN_ENV" ]; then
    # shellcheck disable=SC1090
    source "$SIGN_ENV"
fi

MODE="${YAPPER_SIGN_MODE:-local}"
BUNDLE_ID="${YAPPER_BUNDLE_ID:-dev.easyagentteam.yapper}"
DMG_ID="${BUNDLE_ID}.dmg"
EXPORT_DIR="${YAPPER_SIGN_EXPORT_DIR:-$ROOT/.private/apple-signing}"
RESTORE_DIR="${YAPPER_SIGN_RESTORE_DIR:-}"
KEYCHAIN_DIR="${YAPPER_SIGN_KEYCHAIN_DIR:-$HOME/Library/Application Support/Yapper Signing}"
KC="$KEYCHAIN_DIR/signing.keychain-db"

write_public_meta() {
    local cert_pem="$1"
    local out_dir="$2"
    mkdir -p "$out_dir"
    chmod 700 "$out_dir"
    cp "$cert_pem" "$out_dir/yapper-local-signing.pem"
    chmod 644 "$out_dir/yapper-local-signing.pem"
    openssl x509 -in "$cert_pem" -outform DER -out "$out_dir/yapper-local-signing.cer"
    chmod 644 "$out_dir/yapper-local-signing.cer"
    local sha1 sha256 subj not_before not_after
    sha1=$(openssl x509 -in "$cert_pem" -noout -fingerprint -sha1 | cut -d= -f2 | tr -d :)
    sha256=$(openssl x509 -in "$cert_pem" -noout -fingerprint -sha256 | cut -d= -f2 | tr -d :)
    subj=$(openssl x509 -in "$cert_pem" -noout -subject | sed 's/^subject=//')
    not_before=$(openssl x509 -in "$cert_pem" -noout -startdate | cut -d= -f2-)
    not_after=$(openssl x509 -in "$cert_pem" -noout -enddate | cut -d= -f2-)
    python3 - "$out_dir/yapper-local-signing.meta.json" "$sha1" "$sha256" "$subj" "$not_before" "$not_after" "$BUNDLE_ID" <<'PY'
import json, sys
from pathlib import Path
dest, sha1, sha256, subj, nb, na, bid = sys.argv[1:]
Path(dest).write_text(json.dumps({
    "mode": "local",
    "bundle_id": bid,
    "subject": subj.strip(),
    "sha1": sha1,
    "sha256": sha256,
    "not_before": nb,
    "not_after": na,
    "app_requirement": f'identifier "{bid}" and certificate leaf = H"{sha1}"',
    "dmg_requirement": f'identifier "{bid}.dmg" and certificate leaf = H"{sha1}"',
}, indent=2) + "\n", encoding="utf-8")
PY
    chmod 644 "$out_dir/yapper-local-signing.meta.json"
}

run_openssl_pkcs12() {
    local help_out
    help_out=$(openssl pkcs12 -help 2>&1 || true)
    case "$help_out" in
        *-legacy*) openssl pkcs12 -legacy "$@" ;;
        *) openssl pkcs12 "$@" ;;
    esac
}

ensure_local_identity() {
    mkdir -p "$KEYCHAIN_DIR"
    [ -O "$KEYCHAIN_DIR" ] && [ ! -L "$KEYCHAIN_DIR" ] || {
        echo "Unsafe signing directory: $KEYCHAIN_DIR" >&2
        exit 1
    }
    chmod 700 "$KEYCHAIN_DIR"
    local helper="$KEYCHAIN_DIR/signer"
    if [ -e "$KC" ]; then
        [ -x "$helper" ] && cmp -s "$HERE/signer.m" "$KEYCHAIN_DIR/signer.m" || {
            echo "Restore the original local signing helper to use this identity." >&2
            exit 1
        }
    elif [ ! -x "$helper" ] || ! cmp -s "$HERE/signer.m" "$KEYCHAIN_DIR/signer.m"; then
        local candidate
        candidate=$(mktemp "$KEYCHAIN_DIR/signer.XXXXXXXX")
        xcrun clang -fobjc-arc -Wno-deprecated-declarations -framework Foundation -framework Security \
            "$HERE/signer.m" -o "$candidate"
        chmod 700 "$candidate"
        mv "$candidate" "$helper"
        cp "$HERE/signer.m" "$KEYCHAIN_DIR/signer.m"
    fi

    if [ ! -e "$KC" ]; then
        mkdir "$KEYCHAIN_DIR/initializing"
        local tmp
        tmp=$(mktemp -d "$KEYCHAIN_DIR/initializing/material.XXXXXXXX")
        trap 'rm -rf "$tmp"; rmdir "$KEYCHAIN_DIR/initializing" 2>/dev/null || true' EXIT
        [ ! -e "$KEYCHAIN_DIR/certificate.pem" ] && [ ! -e "$KEYCHAIN_DIR/unlock" ] || {
            echo "Incomplete signing state in $KEYCHAIN_DIR; refusing to overwrite." >&2
            exit 1
        }

        local src_restore=""
        if [ -n "$RESTORE_DIR" ] && [ -f "$RESTORE_DIR/yapper-local-signing.p12" ]; then
            src_restore="$RESTORE_DIR"
        elif [ -f "$EXPORT_DIR/yapper-local-signing.p12" ] && [ -f "$EXPORT_DIR/yapper-local-signing.pass" ]; then
            src_restore="$EXPORT_DIR"
        fi

        openssl rand -hex 32 > "$KEYCHAIN_DIR/unlock"
        chmod 600 "$KEYCHAIN_DIR/unlock"

        if [ -n "$src_restore" ]; then
            local p12_in="$src_restore/yapper-local-signing.p12"
            local pass_in="$src_restore/yapper-local-signing.pass"
            [ -f "$pass_in" ] || { echo "Missing passphrase file for restore: $pass_in" >&2; exit 1; }
            if [ -f "$src_restore/yapper-local-signing.pem" ]; then
                cp "$src_restore/yapper-local-signing.pem" "$KEYCHAIN_DIR/certificate.pem"
            else
                run_openssl_pkcs12 -in "$p12_in" -passin "file:$pass_in" -clcerts -nokeys -out "$KEYCHAIN_DIR/certificate.pem"
            fi
            security create-keychain -p "$(cat "$KEYCHAIN_DIR/unlock")" "$KC"
            security unlock-keychain -p "$(cat "$KEYCHAIN_DIR/unlock")" "$KC"
            security import "$p12_in" -k "$KC" -P "$(cat "$pass_in")" -x -T "$helper" >/dev/null
        else
            openssl req -new -newkey rsa:3072 -x509 -sha256 -days 3650 \
                -subj '/CN=Yapper Local Code Signing/O=EasyAgentTeam/' \
                -addext 'basicConstraints=critical,CA:FALSE' \
                -addext 'keyUsage=critical,digitalSignature' \
                -addext 'extendedKeyUsage=critical,codeSigning' \
                -passout "file:$KEYCHAIN_DIR/unlock" \
                -keyout "$tmp/key.pem" \
                -out "$KEYCHAIN_DIR/certificate.pem" 2>/dev/null
            openssl rand -hex 32 > "$tmp/backup-pass"
            chmod 600 "$tmp/backup-pass"
            run_openssl_pkcs12 -export \
                -in "$KEYCHAIN_DIR/certificate.pem" \
                -inkey "$tmp/key.pem" \
                -name "Yapper Local Code Signing" \
                -passin "file:$KEYCHAIN_DIR/unlock" \
                -passout "file:$tmp/backup-pass" \
                -out "$tmp/backup.p12"

            security create-keychain -p "$(cat "$KEYCHAIN_DIR/unlock")" "$KC"
            security unlock-keychain -p "$(cat "$KEYCHAIN_DIR/unlock")" "$KC"
            security import "$tmp/backup.p12" -k "$KC" -P "$(cat "$tmp/backup-pass")" -x -T "$helper" >/dev/null

            mkdir -p "$EXPORT_DIR"
            chmod 700 "$EXPORT_DIR"
            cp "$tmp/backup.p12" "$EXPORT_DIR/yapper-local-signing.p12"
            cp "$tmp/backup-pass" "$EXPORT_DIR/yapper-local-signing.pass"
            chmod 600 "$EXPORT_DIR/yapper-local-signing.p12" "$EXPORT_DIR/yapper-local-signing.pass"
        fi
        write_public_meta "$KEYCHAIN_DIR/certificate.pem" "$EXPORT_DIR"
        rm -rf "$tmp"
        rmdir "$KEYCHAIN_DIR/initializing" 2>/dev/null || true
        trap - EXIT
    elif [ ! -f "$EXPORT_DIR/yapper-local-signing.meta.json" ]; then
        write_public_meta "$KEYCHAIN_DIR/certificate.pem" "$EXPORT_DIR"
    fi
}

notarize_dmg_if_configured() {
    local dmg="$1"
    local args=()
    if [ -n "${YAPPER_NOTARY_PROFILE:-}" ]; then
        args=(--keychain-profile "$YAPPER_NOTARY_PROFILE")
    elif [ -n "${YAPPER_NOTARY_KEY_PATH:-}" ] && [ -n "${YAPPER_NOTARY_KEY_ID:-}" ] && [ -n "${YAPPER_NOTARY_ISSUER_ID:-}" ]; then
        args=(--key "$YAPPER_NOTARY_KEY_PATH" --key-id "$YAPPER_NOTARY_KEY_ID" --issuer "$YAPPER_NOTARY_ISSUER_ID")
    else
        return 0
    fi
    xcrun notarytool submit "$dmg" "${args[@]}" --wait
    xcrun stapler staple "$dmg"
    xcrun stapler validate "$dmg"
}

# write_entitlements FILE [library-validation-off]: the app's entitlements (microphone; plus, for a self-signed app with
# Sparkle, loading the framework it ships)
write_entitlements() {
    local extra=""
    if [ "${2:-}" = "library-validation-off" ]; then
        extra='    <key>com.apple.security.cs.disable-library-validation</key>
    <true/>'
    fi
    cat > "$1" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>com.apple.security.device.audio-input</key>
    <true/>
$extra
</dict>
</plist>
PLIST
}

# sign_sparkle_nested APP SIGN-FUNCTION: calls SIGN-FUNCTION PATH IDENTIFIER for each piece of Sparkle's code, innermost
# first; nothing when the app has no Sparkle
sign_sparkle_nested() {
    local fw="$1/Contents/Frameworks/Sparkle.framework" sign="$2"
    [ -d "$fw" ] || return 0
    local ver="$fw/Versions/B" item
    if [ -d "$ver/XPCServices" ]; then
        for item in "$ver/XPCServices"/*.xpc; do
            [ -d "$item" ] || continue
            "$sign" "$item" "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$item/Contents/Info.plist")"
        done
    fi
    if [ -f "$ver/Autoupdate" ]; then
        "$sign" "$ver/Autoupdate" "org.sparkle-project.Sparkle.Autoupdate"
    fi
    if [ -d "$ver/Updater.app" ]; then
        "$sign" "$ver/Updater.app" "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$ver/Updater.app/Contents/Info.plist")"
    fi
    "$sign" "$fw" "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$ver/Resources/Info.plist")"
}

if [ "$MODE" = "developer-id" ]; then
    IDENTITY="${YAPPER_SIGN_IDENTITY:?Set YAPPER_SIGN_IDENTITY for YAPPER_SIGN_MODE=developer-id}"
    TEAM_ID="${YAPPER_TEAM_ID:-}"
    if [ -z "$TEAM_ID" ]; then
        TEAM_ID=$(printf '%s' "$IDENTITY" | sed -n 's/.*(\([A-Z0-9]\{10\}\)).*/\1/p')
    fi
    if [ "$#" = 0 ]; then
        echo "$IDENTITY"
        exit 0
    fi
    if [ "$1" = "--info" ]; then
        printf '{"mode":"developer-id","bundle_id":"%s","identity":"%s","team_id":"%s"}\n' \
            "$BUNDLE_ID" "$IDENTITY" "$TEAM_ID"
        exit 0
    fi
    TARGET="$1"
    case "$TARGET" in
        *.dmg)
            codesign --force --options runtime --timestamp \
                --sign "$IDENTITY" --identifier "$DMG_ID" "$TARGET"
            codesign --verify --strict --verbose=2 "$TARGET"
            notarize_dmg_if_configured "$TARGET"
            ;;
        *)
            ENT=$(mktemp "${TMPDIR:-/tmp}/yapper-entitlements.XXXXXXXX.plist")
            trap 'rm -f "$ENT"' EXIT
            # same Team ID on the app and Sparkle: library validation passes, so no exception for it
            write_entitlements "$ENT"
            devid_sign_nested() {
                codesign --force --options runtime --timestamp --sign "$IDENTITY" --identifier "$2" "$1"
            }
            sign_sparkle_nested "$TARGET" devid_sign_nested
            SIGN_ARGS=(--force --options runtime --timestamp --entitlements "$ENT"
                       --sign "$IDENTITY" --identifier "$BUNDLE_ID")
            if [ -n "$TEAM_ID" ]; then
                REQ="designated => anchor apple generic and identifier \"$BUNDLE_ID\" and (certificate leaf[field.1.2.840.113635.100.6.1.9] /* exists */ or certificate 1[field.1.2.840.113635.100.6.2.6] /* exists */ and certificate leaf[field.1.2.840.113635.100.6.1.13] /* exists */ and certificate leaf[subject.OU] = \"$TEAM_ID\")"
                SIGN_ARGS+=(-r="$REQ")
            fi
            codesign "${SIGN_ARGS[@]}" "$TARGET"
            codesign --verify --all-architectures --deep --strict --verbose=2 "$TARGET"
            ;;
    esac
    exit 0
fi

if [ "$MODE" != "local" ]; then
    echo "Unknown YAPPER_SIGN_MODE: $MODE (expected 'local' or 'developer-id')" >&2
    exit 2
fi

ensure_local_identity
security unlock-keychain -p "$(cat "$KEYCHAIN_DIR/unlock")" "$KC"
FINGERPRINT=$(openssl x509 -in "$KEYCHAIN_DIR/certificate.pem" -noout -fingerprint -sha1 | cut -d= -f2 | tr -d :)
[[ "$FINGERPRINT" =~ ^[0-9A-Fa-f]{40}$ ]] || { echo "Failed to parse signing certificate SHA-1 fingerprint" >&2; exit 1; }

if [ "$#" = 0 ]; then
    echo "$FINGERPRINT"
    exit 0
fi

if [ "$1" = "--info" ]; then
    cat "$EXPORT_DIR/yapper-local-signing.meta.json"
    exit 0
fi

TARGET="$1"
case "$TARGET" in
    *.dmg) ID="$DMG_ID" ;;
    *) ID="$BUNDLE_ID" ;;
esac

HELPER="$KEYCHAIN_DIR/signer"
HELPER_HASH=$(codesign -dvvv "$HELPER" 2>&1 | sed -n 's/^CDHash=//p')
[[ "$HELPER_HASH" =~ ^[0-9A-Fa-f]{40}$ ]] || { echo "Failed to read signing helper CDHash from $HELPER" >&2; exit 1; }
security set-key-partition-list -S "cdhash:$HELPER_HASH" -s -k "$(cat "$KEYCHAIN_DIR/unlock")" "$KC" >/dev/null
REQ="identifier \"$ID\" and certificate leaf = H\"$FINGERPRINT\""

case "$TARGET" in
    *.dmg)
        "$HELPER" "$KC" "$TARGET" "$ID" "$FINGERPRINT"
        codesign --verify --deep --strict -R="$REQ" "$TARGET"
        ;;
    *)
        local_sign_nested() { "$HELPER" "$KC" "$1" "$2" "$FINGERPRINT"; }
        sign_sparkle_nested "$TARGET" local_sign_nested
        ENT=$(mktemp "${TMPDIR:-/tmp}/yapper-entitlements.XXXXXXXX.plist")
        trap 'rm -f "$ENT"' EXIT
        if [ -d "$TARGET/Contents/Frameworks/Sparkle.framework" ]; then
            write_entitlements "$ENT" library-validation-off
        else
            write_entitlements "$ENT"
        fi
        "$HELPER" "$KC" "$TARGET" "$ID" "$FINGERPRINT" "$ENT"
        codesign --verify --all-architectures --deep --strict -R="$REQ" "$TARGET"
        # TCC (microphone, screen recording) keys its grants to this exact requirement: an update must keep it
        GOT_REQ=$(codesign -d -r- "$TARGET" 2>&1 | sed -n 's/^designated => //p')
        [ "$(printf '%s' "$GOT_REQ" | tr '[:upper:]' '[:lower:]')" = "$(printf '%s' "$REQ" | tr '[:upper:]' '[:lower:]')" ] || { echo "Unexpected designated requirement: $GOT_REQ (expected $REQ)" >&2; exit 1; }
        ;;
esac
