import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import profile_cli
import yaml


class NativeProfileCLITest(unittest.TestCase):
    def fixture(self, directory):
        root = Path(directory).resolve()
        profile = root / "native/profiles/tyler"
        (profile / "home/bin").mkdir(parents=True)
        marker = dict(schema_version="loom.box_agent.v1", profile="tyler", retired=False, workdir=str(root))
        config = dict(terminal=dict(home_mode="profile"), profile_context=dict(required_cwd=str(root), allow_root_auth_fallback=False,
                      environment=dict(PATH=str(profile / "home/bin") + ":/bin")))
        (profile / "loom-box-owner.json").write_text(json.dumps(marker))
        (profile / "config.yaml").write_text(yaml.safe_dump(config))
        binary = root / "native-hermes"
        binary.write_text('#!/bin/sh\nprintf "%s\\n" "$HOME" "$HERMES_HOME" "$XDG_CONFIG_HOME" "$@"\n')
        binary.chmod(0o700)
        return profile, binary

    def test_pins_profile_and_environment_without_changing_arguments_or_existing_state(self):
        with tempfile.TemporaryDirectory(prefix="profile cli ") as directory:
            profile, binary = self.fixture(directory)
            before = {path: path.read_bytes() for path in profile.iterdir() if path.is_file()}
            result = profile_cli.install(profile, binary)
            env = dict(os.environ, HOME="/wrong", HERMES_HOME="/wrong/profiles/mina", XDG_CONFIG_HOME="/wrong")
            output = subprocess.check_output([result["path"], "config", "get", "terminal.cwd", "value with spaces", "--"], env=env, text=True).splitlines()
            self.assertEqual(output, [str(profile / "home"), str(profile), str(profile / "home/.config"), "--profile", "tyler", "config", "get", "terminal.cwd", "value with spaces", "--"])
            self.assertEqual(profile_cli.install(profile, binary)["status"], "unchanged")
            self.assertEqual({path: path.read_bytes() for path in before}, before)
            self.assertEqual((profile / "home/bin/hermes").stat().st_mode & 0o777, 0o700)

    def test_refuses_overwrite_or_symlink_and_mismatched_context(self):
        with tempfile.TemporaryDirectory() as directory:
            profile, binary = self.fixture(directory)
            target = profile / "home/bin/hermes"
            target.write_text("user-owned launcher\n")
            with self.assertRaisesRegex(ValueError, "differs"):
                profile_cli.install(profile, binary)
            self.assertEqual(target.read_text(), "user-owned launcher\n")
            target.unlink(); target.symlink_to(binary)
            with self.assertRaisesRegex(ValueError, "symlinked"):
                profile_cli.install(profile, binary)
            target.unlink()
            marker = profile / "loom-box-owner.json"
            value = json.loads(marker.read_bytes()); value["profile"] = "mina"; marker.write_text(json.dumps(value))
            with self.assertRaisesRegex(ValueError, "binding differs"):
                profile_cli.install(profile, binary)
            self.assertFalse(target.exists())

    def test_rejects_default_or_relative_profile_binding(self):
        for path in ["relative/profiles/tyler", "/native/.hermes", "/native/profiles/../mina", "/native/profiles/Tyler"]:
            with self.assertRaises(ValueError):
                profile_cli.launcher(Path(path))


if __name__ == "__main__":
    unittest.main()
