#!/usr/bin/env bash
# Build and sign a continuous-release Yapper.app and Yapper-<version>-<build>-<arch>.dmg.
#
# Usage:
#   scripts/macos-release/build.sh [--version X.Y.Z] [--build N] [--out DIR] [--arch universal|host] [--server-url URL]
#
# Environment overrides (also auto-loaded from .private/macos-build.env and .private/apple-signing/signing.env if present):
#   YAPPER_VERSION             CFBundleShortVersionString (default: Info.plist version)
#   YAPPER_BUILD_NUMBER        Numeric CFBundleVersion (default: UTC YYYYMMDDHHMM)
#   YAPPER_OUT_DIR             Output directory (default: <repo>/dist/macos)
#   YAPPER_ARCH                universal (default, arm64+x86_64) or host
#   YAPPER_DEFAULT_SERVER_URL  Optional default Team Server URL written into Info.plist (YapperDefaultServerURL)
#   YAPPER_SIGN_MODE           local (default, persistent 10-year RSA 3072) or developer-id
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)

# Preserve explicit caller env overrides before sourcing optional local config files
_CALLER_VERSION="${YAPPER_VERSION-}"
_CALLER_BUILD_NUM="${YAPPER_BUILD_NUMBER-}"
_CALLER_OUT_DIR="${YAPPER_OUT_DIR-}"
_CALLER_ARCH="${YAPPER_ARCH-}"
_CALLER_SERVER_URL="${YAPPER_DEFAULT_SERVER_URL-}"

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

while [ $# -gt 0 ]; do
    case "$1" in
        --version) VERSION="$2"; shift ;;
        --build) BUILD_NUM="$2"; shift ;;
        --out) OUT_DIR="$2"; shift ;;
        --arch) ARCH_MODE="$2"; shift ;;
        --server-url) DEFAULT_SERVER_URL="$2"; shift ;;
        -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
        *) echo "Unknown argument: $1" >&2; exit 2 ;;
    esac
    shift
done

[[ "$BUILD_NUM" =~ ^[0-9]+$ ]] || { echo "YAPPER_BUILD_NUMBER must be numeric: $BUILD_NUM" >&2; exit 2; }
case "$ARCH_MODE" in
    universal|host) ;;
    *) echo "Unsupported --arch: $ARCH_MODE (expected universal or host)" >&2; exit 2 ;;
esac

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
export YAPPER_SPARKLE=0 BLURT_SPARKLE=0
export YAPPER_TEST_HOOKS=0 BLURT_TEST_HOOKS=0
export PYTHONDONTWRITEBYTECODE=1
if [ "$ARCH_MODE" = "universal" ]; then
    export YAPPER_UNIVERSAL=1 BLURT_UNIVERSAL=1
else
    unset YAPPER_UNIVERSAL BLURT_UNIVERSAL
fi

python3 "$ROOT/skills/blurt/scripts/record.py" build

APP="$YAPPER_HOME/Yapper.app"
EXE="$APP/Contents/MacOS/yapper-recorder"
[ -x "$EXE" ] || { echo "Expected executable missing: $EXE" >&2; exit 1; }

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
echo "Built: $DEST"
echo "Next release command:"
echo "  DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer YAPPER_VERSION=$VERSION YAPPER_BUILD_NUMBER=$((BUILD_NUM + 1)) scripts/macos-release/build.sh --out \"$OUT_DIR\""
