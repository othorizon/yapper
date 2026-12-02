"""Exercise two independently installed skills in one HOME and one project using only synthetic data."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

root = Path(__file__).resolve().parents[2]
official = root / "skills/blurt/scripts"
dev = Path(sys.argv[1]).resolve() / "scripts"
with tempfile.TemporaryDirectory(prefix="blurt-editions-") as tmp:
    home = Path(tmp)
    project = home / "shared"
    project.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith("BLURT_")}
    env.update(HOME=tmp, PYTHONDONTWRITEBYTECODE="1", XDG_CONFIG_HOME=str(home / "config"),
               OPENAI_API_KEY="synthetic-production", BLURT_HOME=str(home / ".blurt"), BLURT_WORKSPACE=str(home / "Blurt"))

    def cli(scripts, tool, *args):
        return json.loads(subprocess.check_output([sys.executable, str(scripts / tool), *map(str, args)], env=env))

    def inventory(tree):
        return {str(p.relative_to(tree)): hashlib.sha256(p.read_bytes()).digest()
                for p in tree.rglob("*") if p.is_file()}

    def add(scripts, label):
        cfg = cli(scripts, "projects.py", "add", project)["project"]
        cli(scripts, "items.py", "add", "--project", cfg["key"], "--json", json.dumps({"kind": "note", "title": label}))
        return Path(cfg["store"])

    release_store = add(official, "release-only")
    before = inventory(release_store), inventory(home / ".blurt")
    dev_store = add(dev, "dev-only")
    assert release_store == project / ".blurt" and dev_store == project / ".blurt-dev"
    assert before == (inventory(release_store), inventory(home / ".blurt"))
    assert list(dev_store.glob("items/*dev-only*")) and not list(dev_store.glob("items/*release-only*"))
    assert (home / ".blurt-dev/projects.json").is_file()
    dev_state = inventory(dev_store), inventory(home / ".blurt-dev")
    add(official, "release-second")
    assert dev_state == (inventory(dev_store), inventory(home / ".blurt-dev"))
    probe = """import os, sys
sys.path.insert(0, sys.argv[1])
import _common, record
from unittest.mock import patch
assert 'OPENAI_API_KEY' not in os.environ and 'BLURT_HOME' not in os.environ
assert _common.blurt_workspace().name == 'Blurt Dev'
assert _common.blurt_home().name == '.blurt-dev'
assert os.environ['HF_HUB_CACHE'].startswith(str(_common.blurt_home()) + '/')
assert record.APP_BUNDLE.name == 'Blurt Dev.app'
import agents
cache = str(_common.blurt_home() / 'cache' / 'uv')
manual = agents.manual()
assert manual['args'][:2] == ['--cache-dir', cache]
assert 'name blurt-dev.' in manual['prompt']
plan = agents.install('kimi', skill=False, dry_run=True)['changes'][0]
assert plan['key'] == ['mcpServers', 'blurt-dev'] and plan['value']['args'][:2] == ['--cache-dir', cache]
import handoff
with patch('handoff.subprocess.run') as run:
    run.return_value.returncode = 1
    handoff._read_keychain_pair('')
    assert run.called and all('Blurt Dev Cloud Storage' in c.args[0] for c in run.call_args_list)
"""
    subprocess.run([sys.executable, "-c", probe, str(dev)], env=env, check=True)
    print("PASS: separate home, workspace, model cache, recorder, browser Keychain service and two-way same-project isolation")
