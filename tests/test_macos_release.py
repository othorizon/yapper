"""The macOS release scripts' update contract (docs/design/updates.md, scripts/macos-release/README.md): what CI relies on
from build.sh (--channel, a 12-digit build, SPARKLE_ED_KEY_FILE → <dmg>.sparkle-sig) and how sign.sh signs Sparkle. Runs
anywhere: the argument checks fail before build.sh needs a Mac; the rest reads the scripts.

  python3 -m unittest tests.test_macos_release
"""
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
REL = ROOT / "scripts" / "macos-release"
BUILD = REL / "build.sh"
SIGN = REL / "sign.sh"


def run_build(*args: str, **env: str) -> subprocess.CompletedProcess:
    with tempfile.TemporaryDirectory() as d:
        e = {k: v for k, v in os.environ.items() if not k.startswith(("YAPPER_", "SPARKLE_"))}
        # never the developer's own .private config
        e.update(YAPPER_BUILD_ENV=str(Path(d) / "none.env"), YAPPER_SIGN_ENV=str(Path(d) / "none.env"), **env)
        return subprocess.run(["bash", str(BUILD), *args], capture_output=True, text=True, env=e, timeout=60)


class BuildArguments(unittest.TestCase):
    def test_channel_must_be_stable_or_dev(self):
        r = run_build("--build", "202612010000", "--channel", "beta")
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertIn("--channel", r.stderr)
        r = run_build("--build", "202612010000", YAPPER_UPDATE_CHANNEL="nightly")
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_build_is_twelve_digits(self):
        for bad in ("2026120301", "1.2.3", "2026120100000", "abc"):
            r = run_build("--build", bad)
            self.assertEqual(r.returncode, 2, bad)
            self.assertIn("12 digits", r.stderr)

    def test_help_lists_the_update_options(self):
        r = run_build("--help")
        self.assertEqual(r.returncode, 0)
        for needle in ("--channel", "YAPPER_UPDATE_CHANNEL", "SPARKLE_ED_KEY_FILE", ".sparkle-sig", "YAPPER_SPARKLE"):
            self.assertIn(needle, r.stdout)


class BuildScript(unittest.TestCase):
    src = BUILD.read_text()

    def test_sparkle_on_by_default(self):
        self.assertIn('SPARKLE_ENABLED="${_CALLER_SPARKLE:-${YAPPER_SPARKLE:-1}}"', self.src)
        self.assertIn('export YAPPER_SPARKLE="$SPARKLE_ENABLED"', self.src)

    def test_plist_channel_and_no_static_feed(self):
        self.assertIn('Add :YapperUpdateChannel string $CHANNEL', self.src)
        self.assertIn('Delete :SUFeedURL', self.src)
        self.assertIn('Set :CFBundleVersion $BUILD_NUM', self.src)

    def test_sparkle_signature_file(self):
        # the same pinned Sparkle as Package.swift, checksum-checked
        self.assertIn("Sparkle-for-Swift-Package-Manager.zip", self.src)
        self.assertIn("sparkleChecksum", self.src)
        self.assertRegex(self.src, r'"\$SIGN_UPDATE" --ed-key-file "\$SPARKLE_KEY_FILE" -p "\$DEST"')
        self.assertIn('> "$DEST.sparkle-sig"', self.src)
        # checked against the app's own SUPublicEDKey before it is kept
        self.assertIn("verify-ed25519.swift", self.src)
        self.assertTrue((REL / "verify-ed25519.swift").exists())
        # signed after the DMG is signed and copied into place
        self.assertLess(self.src.index('"$HERE/sign.sh" "$RAW_DMG"'), self.src.index('"$SIGN_UPDATE" --ed-key-file'))


class SignScript(unittest.TestCase):
    src = SIGN.read_text()

    def nested_fn(self) -> str:
        m = re.search(r"^sign_sparkle_nested\(\) \{\n(.*?)^\}", self.src, re.S | re.M)
        self.assertIsNotNone(m)
        return m.group(1)

    def test_sparkle_signed_innermost_first(self):
        body = self.nested_fn()
        order = [body.index(s) for s in ("XPCServices", "/Autoupdate", "Updater.app", '"$sign" "$fw"')]
        self.assertEqual(order, sorted(order))

    def test_nested_code_before_the_app(self):
        for nested, app in (("sign_sparkle_nested \"$TARGET\" local_sign_nested", '"$HELPER" "$KC" "$TARGET" "$ID" "$FINGERPRINT" "$ENT"'),
                            ("sign_sparkle_nested \"$TARGET\" devid_sign_nested", 'codesign "${SIGN_ARGS[@]}" "$TARGET"')):
            self.assertLess(self.src.index(nested), self.src.index(app))

    def test_library_validation_off_only_for_self_signed(self):
        self.assertEqual(self.src.count("write_entitlements \"$ENT\" library-validation-off"), 1)
        local = self.src[self.src.index('if [ "$MODE" != "local" ]'):]
        self.assertIn("library-validation-off", local)
        devid = self.src[self.src.index('if [ "$MODE" = "developer-id" ]'):self.src.index('if [ "$MODE" != "local" ]')]
        self.assertNotIn("library-validation-off", devid)
        self.assertNotIn("--deep --options", devid)    # entitlements never spread onto Sparkle's code

    def test_designated_requirement_is_checked(self):
        self.assertIn('REQ="identifier \\"$ID\\" and certificate leaf = H\\"$FINGERPRINT\\""', self.src)
        self.assertIn("codesign -d -r-", self.src)

    def test_signer_takes_entitlements_file(self):
        m = (REL / "signer.m").read_text()
        self.assertIn("[entitlements-plist]", m)
        self.assertNotIn("com.apple.security.device.audio-input", m)    # sign.sh decides


if __name__ == "__main__":
    unittest.main()
