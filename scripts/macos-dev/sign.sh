#!/bin/bash
# Prepare or reuse the private build-host identity. Print only its public fingerprint.
set -euo pipefail
set +x
umask 077
dir="$HOME/Library/Application Support/Blurt Dev Signing"
kc="$dir/signing.keychain-db"
mkdir -p "$dir"
[ -O "$dir" ] && [ ! -L "$dir" ] || exit 1
chmod 700 "$dir"
helper="$dir/signer"
if [ -e "$kc" ]; then
    # This executable is the trusted application on the nonextractable key's ACL.
    [ -x "$helper" ] && cmp -s "$(dirname "$0")/signer.m" "$dir/signer.m" || {
        echo "Restore the original local signing helper to use this identity." >&2; exit 1;
    }
elif [ ! -x "$helper" ] || ! cmp -s "$(dirname "$0")/signer.m" "$dir/signer.m"; then
    candidate=$(mktemp "$dir/signer.XXXXXXXX")
    xcrun clang -fobjc-arc -Wno-deprecated-declarations -framework Foundation -framework Security \
        "$(dirname "$0")/signer.m" -o "$candidate"
    chmod 700 "$candidate"
    mv "$candidate" "$helper"
    cp "$(dirname "$0")/signer.m" "$dir/signer.m"
fi
if [ ! -e "$kc" ]; then
    # Fail closed on an incomplete or concurrent initialization. Never replace a lost identity.
    mkdir "$dir/initializing"
    tmp=$(mktemp -d "$dir/initializing/material.XXXXXXXX")
    trap 'rm -rf "$tmp"; rmdir "$dir/initializing"' EXIT
    [ ! -e "$dir/certificate.pem" ] && [ ! -e "$dir/unlock" ] || exit 1
    openssl rand -hex 32 > "$dir/unlock"
    openssl req -new -newkey rsa:3072 -x509 -sha256 -days 3650 \
        -subj '/CN=Blurt Dev Local Code Signing/' -addext 'basicConstraints=critical,CA:FALSE' \
        -addext 'keyUsage=critical,digitalSignature' -addext 'extendedKeyUsage=critical,codeSigning' \
        -passout "file:$dir/unlock" -keyout "$tmp/key.pem" -out "$dir/certificate.pem" 2>/dev/null
    openssl rand -hex 32 > "$tmp/import-pass"
    openssl pkcs12 -export -legacy -in "$dir/certificate.pem" -inkey "$tmp/key.pem" \
        -passin "file:$dir/unlock" -passout "file:$tmp/import-pass" -out "$tmp/import.p12"
    security create-keychain -p "$(cat "$dir/unlock")" "$kc"
    security unlock-keychain -p "$(cat "$dir/unlock")" "$kc"
    security import "$tmp/import.p12" -k "$kc" -P "$(cat "$tmp/import-pass")" -x -T "$helper" >/dev/null
fi
security unlock-keychain -p "$(cat "$dir/unlock")" "$kc"
fingerprint=$(openssl x509 -in "$dir/certificate.pem" -noout -fingerprint -sha1 | cut -d= -f2 | tr -d :)
[[ "$fingerprint" =~ ^[0-9A-Fa-f]{40}$ ]]
if [ "$#" = 0 ]; then echo "$fingerprint"; exit; fi
app=$1
case "$app" in
    *.dmg) id=dev.blurt.recorder.dev.dmg ;;
    *) id=dev.blurt.recorder.dev ;;
esac
helper_hash=$(codesign -dvvv "$helper" 2>&1 | sed -n 's/^CDHash=//p')
[[ "$helper_hash" =~ ^[0-9A-Fa-f]{40}$ ]]
security set-key-partition-list -S "cdhash:$helper_hash" -s -k "$(cat "$dir/unlock")" "$kc" >/dev/null
"$helper" "$kc" "$app" "$id" "$fingerprint"
codesign --verify --deep --strict -R="identifier \"$id\" and certificate leaf = H\"$fingerprint\"" "$app"
