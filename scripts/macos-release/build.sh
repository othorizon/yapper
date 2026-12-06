#!/usr/bin/env bash
# Build and sign a continuous-release Yapper.app (with Sparkle) and Yapper-<version>-<build>-<arch>.dmg.
#
# Usage:
#   scripts/macos-release/build.sh [--version X.Y.Z] [--build YYYYMMDDHHMM] [--out DIR] [--arch universal|host]
#                                  [--server-url URL] [--channel stable|dev] [--sparkle-public-key BASE64]
#
# Environment overrides (also auto-loaded from .private/macos-build.env and .private/apple-signing/signing.env if present):
#   YAPPER_VERSION             CFBundleShortVersionString (default: Info.plist version)
#   YAPPER_BUILD_NUMBER        12-digit CFBundleVersion, the build Sparkle compares (default: UTC YYYYMMDDHHMM)
#   YAPPER_OUT_DIR             Output directory (default: <repo>/dist/macos)
#   YAPPER_ARCH                universal (default, arm64+x86_64) or host
#   YAPPER_DEFAULT_SERVER_URL  Optional default Team Server URL written into Info.plist (YapperDefaultServerURL)
#   YAPPER_UPDATE_CHANNEL      Update channel written into Info.plist (YapperUpdateChannel): stable (default) or dev
#   YAPPER_SIGN_MODE           local (default, persistent 10-year RSA 3072) or developer-id
#   SPARKLE_ED_KEY_FILE        Base64 32-byte Ed25519 seed (Sparkle's `generate_keys -x` format). When set, the DMG is
#                              signed with Sparkle's sign_update and its edSignature written to <dmg>.sparkle-sig
#   YAPPER_SPARKLE_PUBLIC_KEY  Tests only: replaces Info.plist SUPublicEDKey (the committed key is the real one)
#   YAPPER_SPARKLE=0           Leave Sparkle out (no updater; default 1)
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)

# Preserve explicit caller env overrides before sourcing optional local config files
_CALLER_VERSION="${YAPPER_VERSION-}"
_CALLER_BUILD_NUM="${YAPPER_BUILD_NUMBER-}"
_CALLER_OUT_DIR="${YAPPER_OUT_DIR-}"
_CALLER_ARCH="${YAPPER_ARCH-}"
_CALLER_SERVER_URL="${YAPPER_DEFAULT_SERVER_URL-}"
_CALLER_CHANNEL="${YAPPER_UPDATE_CHANNEL-}"
_CALLER_SPARKLE="${YAPPER_SPARKLE-}"
_CALLER_SPARKLE_PUBLIC_KEY="${YAPPER_SPARKLE_PUBLIC_KEY-}"
_CALLER_SPARKLE_KEY_FILE="${SPARKLE_ED_KEY_FILE-}"

BUILD_ENV="${YAPPER_BUILD_ENV:-$ROOT/.private/macos-build.env}"
if [ -f "$BUILD_ENV" ]; then
    # shellcheck disable=SC1090
    source "$BUILD_ENV"
fi

SIGN_ENV="${YAPPER_SIGN_ENV:-$ROOT/.private/apple-signing/signing.env}"
if [ -f "$SIGN_ENV" ]; then
    # shellcheck disable=SC1090
    source "$SIGN_ENV"
fi

VERSION="${_CALLER_VERSION:-${YAPPER_VERSION:-}}"
BUILD_NUM="${_CALLER_BUILD_NUM:-${YAPPER_BUILD_NUMBER:-$(date -u +%Y%m%d%H%M)}}"
OUT_DIR="${_CALLER_OUT_DIR:-${YAPPER_OUT_DIR:-$ROOT/dist/macos}}"
ARCH_MODE="${_CALLER_ARCH:-${YAPPER_ARCH:-universal}}"
DEFAULT_SERVER_URL="${_CALLER_SERVER_URL:-${YAPPER_DEFAULT_SERVER_URL:-}}"
CHANNEL="${_CALLER_CHANNEL:-${YAPPER_UPDATE_CHANNEL:-stable}}"
SPARKLE_ENABLED="${_CALLER_SPARKLE:-${YAPPER_SPARKLE:-1}}"
SPARKLE_PUBLIC_KEY="${_CALLER_SPARKLE_PUBLIC_KEY:-${YAPPER_SPARKLE_PUBLIC_KEY:-}}"
SPARKLE_KEY_FILE="${_CALLER_SPARKLE_KEY_FILE:-${SPARKLE_ED_KEY_FILE:-}}"

while [ $# -gt 0 ]; do
    case "$1" in
        --version) VERSION="$2"; shift ;;
        --build) BUILD_NUM="$2"; shift ;;
        --out) OUT_DIR="$2"; shift ;;
        --arch) ARCH_MODE="$2"; shift ;;
        --server-url) DEFAULT_SERVER_URL="$2"; shift ;;
        --channel) CHANNEL="$2"; shift ;;
        --sparkle-public-key) SPARKLE_PUBLIC_KEY="$2"; shift ;;
        -h|--help) sed -n '2,23p' "$0"; exit 0 ;;
        *) echo "Unknown argument: $1" >&2; exit 2 ;;
    esac
    shift
done

# the build is what Sparkle and the team server compare (docs/design/updates.md): a UTC timestamp, YYYYMMDDHHMM
[[ "$BUILD_NUM" =~ ^[0-9]{12}$ ]] || { echo "YAPPER_BUILD_NUMBER must be 12 digits (UTC YYYYMMDDHHMM): $BUILD_NUM" >&2; exit 2; }
case "$ARCH_MODE" in
    universal|host) ;;
    *) echo "Unsupported --arch: $ARCH_MODE (expected universal or host)" >&2; exit 2 ;;
esac
case "$CHANNEL" in
    stable|dev) ;;
    *) echo "Unsupported --channel: $CHANNEL (expected stable or dev)" >&2; exit 2 ;;
esac
case "$SPARKLE_ENABLED" in
    0|1) ;;
    *) echo "YAPPER_SPARKLE must be 0 or 1: $SPARKLE_ENABLED" >&2; exit 2 ;;
esac
is_ed25519_32() {   # base64 of exactly 32 bytes (a public key or a private seed); never prints the value
    [ "$(printf '%s' "$1" | tr -d ' \n\r\t' | base64 -D 2>/dev/null | wc -c | tr -d ' ')" = 32 ]
}
if [ -n "$SPARKLE_PUBLIC_KEY" ] && ! is_ed25519_32 "$SPARKLE_PUBLIC_KEY"; then
    echo "--sparkle-public-key must be the base64 of a 32-byte Ed25519 public key" >&2; exit 2
fi
if [ -n "$SPARKLE_KEY_FILE" ]; then
    [ "$SPARKLE_ENABLED" = 1 ] || { echo "SPARKLE_ED_KEY_FILE needs a build with Sparkle (YAPPER_SPARKLE=1)" >&2; exit 2; }
    [ -f "$SPARKLE_KEY_FILE" ] || { echo "SPARKLE_ED_KEY_FILE not found: $SPARKLE_KEY_FILE" >&2; exit 2; }
    is_ed25519_32 "$(cat "$SPARKLE_KEY_FILE")" || {
        echo "SPARKLE_ED_KEY_FILE must hold the base64 of a 32-byte Ed25519 seed (generate_keys -x format)" >&2; exit 2
    }
fi

WORK=$(mktemp -d "${TMPDIR:-/tmp}/yapper-release-build.XXXXXXXX")
TMP_DMG=""
cleanup() {
    rm -rf "$WORK"
    if [ -n "$TMP_DMG" ]; then
        rm -f "$TMP_DMG"
    fi
}
trap cleanup EXIT

export YAPPER_HOME="$WORK/home"
export YAPPER_WORKSPACE="$WORK/workspace"
export BLURT_HOME="$YAPPER_HOME"
export BLURT_WORKSPACE="$YAPPER_WORKSPACE"
export YAPPER_SPARKLE="$SPARKLE_ENABLED" BLURT_SPARKLE="$SPARKLE_ENABLED"
export YAPPER_TEST_HOOKS=0 BLURT_TEST_HOOKS=0
export PYTHONDONTWRITEBYTECODE=1
if [ "$ARCH_MODE" = "universal" ]; then
    export YAPPER_UNIVERSAL=1 BLURT_UNIVERSAL=1
else
    unset YAPPER_UNIVERSAL BLURT_UNIVERSAL
fi

# Sparkle's sign_update, from the same checksum-pinned release as Package.swift (fetched before the long build, so a
# network problem fails fast)
SIGN_UPDATE=""
if [ -n "$SPARKLE_KEY_FILE" ]; then
    MAC_PKG="$ROOT/skills/blurt/recorder/macos/Package.swift"
    SPARKLE_VERSION=$(sed -n 's/^let sparkleVersion = "\([^"]*\)".*/\1/p' "$MAC_PKG")
    SPARKLE_SHA=$(sed -n 's/^let sparkleChecksum = "\([^"]*\)".*/\1/p' "$MAC_PKG")
    [ -n "$SPARKLE_VERSION" ] && [ -n "$SPARKLE_SHA" ] || { echo "Can't read the Sparkle version from $MAC_PKG" >&2; exit 1; }
    CACHE="${XDG_CACHE_HOME:-$HOME/Library/Caches}/yapper-release"
    mkdir -p "$CACHE"
    ZIP="$CACHE/Sparkle-$SPARKLE_VERSION-spm.zip"
    if [ ! -f "$ZIP" ] || [ "$(shasum -a 256 "$ZIP" | cut -d' ' -f1)" != "$SPARKLE_SHA" ]; then
        curl -fsSL --retry 3 -o "$ZIP" \
            "https://github.com/sparkle-project/Sparkle/releases/download/$SPARKLE_VERSION/Sparkle-for-Swift-Package-Manager.zip"
    fi
    [ "$(shasum -a 256 "$ZIP" | cut -d' ' -f1)" = "$SPARKLE_SHA" ] || { echo "Sparkle zip checksum mismatch: $ZIP" >&2; exit 1; }
    unzip -q -o "$ZIP" 'bin/*' -d "$WORK/sparkle"
    SIGN_UPDATE="$WORK/sparkle/bin/sign_update"
    [ -x "$SIGN_UPDATE" ] || { echo "sign_update missing from $ZIP" >&2; exit 1; }
fi

python3 "$ROOT/skills/blurt/scripts/record.py" build

APP="$YAPPER_HOME/Yapper.app"
EXE="$APP/Contents/MacOS/yapper-recorder"
[ -x "$EXE" ] || { echo "Expected executable missing: $EXE" >&2; exit 1; }

if [ "$SPARKLE_ENABLED" = 1 ]; then
    [ -d "$APP/Contents/Frameworks/Sparkle.framework" ] || { echo "Sparkle.framework missing from $APP" >&2; exit 1; }
fi

if [ "$ARCH_MODE" = "universal" ]; then
    case "$(lipo -archs "$EXE")" in
        "arm64 x86_64"|"x86_64 arm64") ;;
        *) echo "Expected universal arm64 + x86_64 executable, got: $(lipo -archs "$EXE")" >&2; exit 1 ;;
    esac
fi

# Bundle runtime skill without Swift source or Python bytecode caches
SKILL_DEST="$APP/Contents/Resources/skill"
mkdir -p "$SKILL_DEST"
rsync -a --exclude=/recorder --exclude=__pycache__ --exclude='*.pyc' "$ROOT/skills/blurt/" "$SKILL_DEST/"
cp "$ROOT/LICENSE" "$ROOT/NOTICE" "$APP/Contents/Resources/"
rm -f "$APP/Contents/Resources/source.sha"

PLIST="$APP/Contents/Info.plist"
if [ -z "$VERSION" ]; then
    VERSION=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$PLIST")
else
    /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $VERSION" "$PLIST"
fi
/usr/libexec/PlistBuddy -c "Set :CFBundleVersion $BUILD_NUM" "$PLIST"

DEFAULT_SERVER_URL="${DEFAULT_SERVER_URL%/}"
if [ -n "$DEFAULT_SERVER_URL" ]; then
    case "$DEFAULT_SERVER_URL" in
        http://*|https://*) ;;
        *) echo "YAPPER_DEFAULT_SERVER_URL must start with http:// or https://: $DEFAULT_SERVER_URL" >&2; exit 2 ;;
    esac
    /usr/libexec/PlistBuddy -c "Delete :YapperDefaultServerURL" "$PLIST" 2>/dev/null || true
    /usr/libexec/PlistBuddy -c "Add :YapperDefaultServerURL string $DEFAULT_SERVER_URL" "$PLIST"
fi

/usr/libexec/PlistBuddy -c "Delete :YapperUpdateChannel" "$PLIST" 2>/dev/null || true
/usr/libexec/PlistBuddy -c "Add :YapperUpdateChannel string $CHANNEL" "$PLIST"
if [ -n "$SPARKLE_PUBLIC_KEY" ]; then
    echo "Using the test Sparkle public key from --sparkle-public-key / YAPPER_SPARKLE_PUBLIC_KEY" >&2
    /usr/libexec/PlistBuddy -c "Delete :SUPublicEDKey" "$PLIST" 2>/dev/null || true
    /usr/libexec/PlistBuddy -c "Add :SUPublicEDKey string $SPARKLE_PUBLIC_KEY" "$PLIST"
fi
# the feed comes from the signed-in team server (Updater.swift), never from a static URL
/usr/libexec/PlistBuddy -c "Delete :SUFeedURL" "$PLIST" 2>/dev/null || true

# Sanity-check bundle identity and icon before signing
GOT_ID=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$PLIST")
GOT_NAME=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleDisplayName' "$PLIST")
[ "$GOT_ID" = "dev.easyagentteam.yapper" ] || { echo "Unexpected CFBundleIdentifier: $GOT_ID" >&2; exit 1; }
[ "$GOT_NAME" = "Yapper" ] || { echo "Unexpected CFBundleDisplayName: $GOT_NAME" >&2; exit 1; }
[ -f "$APP/Contents/Resources/AppIcon.icns" ] || { echo "Missing AppIcon.icns in bundle" >&2; exit 1; }

# Sign Yapper.app
"$HERE/sign.sh" "$APP"

# Package DMG
"$ROOT/scripts/dmg/make-dmg.sh" \
    --app "$APP" \
    --version "$VERSION" \
    --out "$WORK/dmg" \
    --volname "Yapper $VERSION"

RAW_DMG="$WORK/dmg/Yapper-$VERSION.dmg"
[ -f "$RAW_DMG" ] || { echo "Expected DMG not produced: $RAW_DMG" >&2; exit 1; }

# Sign (and optionally notarize + staple in developer-id mode) DMG
"$HERE/sign.sh" "$RAW_DMG"
hdiutil verify "$RAW_DMG"

ARCH_LABEL=$([ "$ARCH_MODE" = "universal" ] && echo "universal" || uname -m)
mkdir -p "$OUT_DIR"
DEST="$OUT_DIR/Yapper-$VERSION-$BUILD_NUM-$ARCH_LABEL.dmg"
if [ -e "$DEST" ]; then
    echo "Refusing to overwrite existing release artifact: $DEST (bump --build / YAPPER_BUILD_NUMBER)" >&2
    exit 1
fi

TMP_DMG=$(mktemp "$OUT_DIR/.yapper-dmg.XXXXXXXX")
cp "$RAW_DMG" "$TMP_DMG"
chmod 644 "$TMP_DMG"
ln "$TMP_DMG" "$DEST"
rm -f "$TMP_DMG"
TMP_DMG=""

SHA_LINE=$(shasum -a 256 "$DEST")
printf '%s\n' "$SHA_LINE" > "$DEST.sha256"
echo "$SHA_LINE"

# Sparkle's EdDSA signature of the DMG (the update archive): <dmg>.sparkle-sig holds the base64 edSignature alone, which
# server/cmd/releases-publish puts into release.json. Checked against the SUPublicEDKey in the app before it is kept.
if [ -n "$SIGN_UPDATE" ]; then
    # a DMG that can't be offered as an update isn't kept (the next run may reuse its build number)
    sig_failed() { echo "$1" >&2; rm -f "$DEST" "$DEST.sha256" "$DEST.sparkle-sig"; exit 1; }
    SIG=$("$SIGN_UPDATE" --ed-key-file "$SPARKLE_KEY_FILE" -p "$DEST") || sig_failed "sign_update failed for $DEST"
    SIG=$(printf '%s' "$SIG" | tr -d ' \n\r\t')
    [ "$(printf '%s' "$SIG" | base64 -D 2>/dev/null | wc -c | tr -d ' ')" = 64 ] || sig_failed "sign_update gave no signature for $DEST"
    APP_KEY=$(/usr/libexec/PlistBuddy -c 'Print :SUPublicEDKey' "$PLIST")
    xcrun swift "$HERE/verify-ed25519.swift" "$APP_KEY" "$SIG" "$DEST" ||
        sig_failed "The DMG's Sparkle signature doesn't match SUPublicEDKey in the app: wrong SPARKLE_ED_KEY_FILE?"
    printf '%s' "$SIG" > "$DEST.sparkle-sig"
    chmod 644 "$DEST.sparkle-sig"
    echo "Sparkle signature: $DEST.sparkle-sig"
fi
echo "Built: $DEST"
echo "Next release command:"
echo "  DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer YAPPER_VERSION=$VERSION YAPPER_BUILD_NUMBER=$(date -u +%Y%m%d%H%M) scripts/macos-release/build.sh --channel $CHANNEL --out \"$OUT_DIR\""
