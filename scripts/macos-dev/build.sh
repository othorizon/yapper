#!/bin/bash
# Build Blurt Dev from the current working tree. BLURT_SOURCE_MANIFEST is for a git-less export.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/blurt-dev-build.XXXXXXXX")
out=${1:-"$root/dist/macos"}
build=${BLURT_BUILD_NUMBER:-$(date -u +%Y%m%d%H%M)}
[[ "$build" =~ ^[0-9]+$ ]]
trap 'rm -rf "$work"' EXIT
args=()
if [ -n "${BLURT_SOURCE_MANIFEST:-}" ]; then args+=(--manifest "$BLURT_SOURCE_MANIFEST"); fi
python3 "$here/prepare.py" "$work/skill" "${args[@]+"${args[@]}"}"
export BLURT_DEV_HOME="$work/home" BLURT_DEV_WORKSPACE="$work/workspace" BLURT_DEV_UNIVERSAL=1
export BLURT_DEV_SPARKLE=0 BLURT_TEST_HOOKS=0 PYTHONDONTWRITEBYTECODE=1
python3 "$work/skill/scripts/record.py" build
app="$BLURT_DEV_HOME/Blurt Dev.app"
exe="$app/Contents/MacOS/blurt-dev-rec"
case "$(lipo -archs "$exe")" in
    "arm64 x86_64"|"x86_64 arm64") ;;
    *) echo "Expected a universal arm64 and x86_64 executable" >&2; exit 1 ;;
esac
skill="$app/Contents/Resources/skill"
mkdir -p "$skill"
rsync -a --exclude=/recorder --exclude=__pycache__ "$work/skill/" "$skill/"
rm -f "$app/Contents/Resources/source.sha"
plist="$app/Contents/Info.plist"
version=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$plist")
/usr/libexec/PlistBuddy -c "Set :CFBundleVersion $build" "$plist"
"$here/sign.sh" "$app"
"$root/scripts/dmg/make-dmg.sh" --app "$app" --version "$version" --out "$work/dmg" --volname "Blurt Dev $version"
file="$work/dmg/Blurt Dev-$version.dmg"
"$here/sign.sh" "$file"
hdiutil verify "$file"
mkdir -p "$out"
dest="$out/Blurt-Dev-$version-$build-universal.dmg"
# noclobber with an atomic link from a complete file on the output filesystem
tmp=$(mktemp "$out/.blurt-dev-dmg.XXXXXXXX")
trap 'rm -rf "$work"; rm -f "$tmp"' EXIT
cp "$file" "$tmp"
chmod 644 "$tmp"
ln "$tmp" "$dest"
shasum -a 256 "$dest"
