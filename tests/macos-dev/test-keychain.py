"""Run XCTest against a private build of the Dev sources with all SecItem calls scoped to a scratch keychain."""
from pathlib import Path
import os
import subprocess
import sys
import tempfile

here = Path(__file__).resolve().parent
prepare = here.parents[1] / "scripts/macos-dev/prepare.py"
with tempfile.TemporaryDirectory(prefix="blurt-dev-test-") as tmp:
    root = Path(tmp)
    stage = root / "skill"
    args = ["--manifest", os.environ["BLURT_SOURCE_MANIFEST"]] if os.environ.get("BLURT_SOURCE_MANIFEST") else []
    subprocess.run([sys.executable, str(prepare), str(stage), *args], check=True)
    package = stage / "recorder/macos"
    app = package / "Sources/BlurtApp"
    calls = {"SecItemCopyMatching": "match", "SecItemUpdate": "update", "SecItemDelete": "remove", "SecItemAdd": "add"}
    for path in app.rglob("*.swift"):
        source = path.read_text()
        for call, method in calls.items():
            source = source.replace(call + "(", "FixtureKeychain." + method + "(")
        path.write_text(source)
    (app / "FixtureKeychain.swift").write_bytes((here / "FixtureKeychain.swift").read_bytes())
    (package / "Tests/BlurtAppTests/DevCoexistenceTests.swift").write_bytes((here / "DevCoexistenceTests.swift").read_bytes())
    env = os.environ | {"BLURT_DEV_HOME": str(root / "dev-home"), "BLURT_DEV_WORKSPACE": str(root / "workspace"),
                        "HOME": str(root), "CFFIXED_USER_HOME": str(root), "BLURT_DEV_SPARKLE": "0"}
    subprocess.run(["swift", "test", "--package-path", str(package), "--scratch-path", str(root / "build"),
                    "-j", "4", "-Xswiftc", "-DBLURT_DEV", "--filter", "DevCoexistenceTests"], env=env, check=True)
