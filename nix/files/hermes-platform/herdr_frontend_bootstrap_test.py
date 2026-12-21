"""Selection of the optional frontend after native wrapper defaults."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


class FrontendBootstrapTests(unittest.TestCase):
    def test_scoped_overlay_and_fail_closed_version_hash_checks(self):
        bootstrap = Path(__file__).with_name('herdr_gateway_bootstrap')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            native, overlay = root / 'native', root / 'overlay'
            for path, content in ((native, 'native'), (overlay, 'overlay')):
                (path / 'dist').mkdir(parents=True)
                (path / 'dist/entry.js').write_text(content)
            manifest = {'loomPatch': 'loom-composer-viewport-v1', 'upstreamRevision': 'owned-version',
                        'upstreamOutputHash': hashlib.sha256(b'native').hexdigest(),
                        'outputHash': hashlib.sha256(b'overlay').hexdigest()}
            (overlay / 'dist/hermes-build.json').write_text(json.dumps(manifest))
            script = root / 'hermes'
            script.write_text('import os; print(os.environ["HERMES_TUI_DIR"])\n')
            env = dict(os.environ, PYTHONPATH=str(bootstrap), LOOM_HERDR_STATUS_METADATA='1',
                       HERMES_TUI_SIDECAR_URL='ws://127.0.0.1:1/unused',
                       HERMES_TUI_DIR=str(native), LOOM_HERDR_TUI_DIR=str(overlay), HERMES_REVISION='owned-version')

            def run(args, expected, warning=False):
                result = subprocess.run([sys.executable, *args], env=env, text=True, capture_output=True, check=True, timeout=5)
                self.assertEqual(result.stdout.strip(), str(expected))
                self.assertEqual('overlay unavailable' in result.stderr, warning)

            run([str(script)], overlay)
            # Other Python commands do not change their environment.
            run(['-c', script.read_text()], native)
            env['HERMES_REVISION'] = 'future-version'
            run([str(script)], native, True)
            env['HERMES_REVISION'] = 'owned-version'
            (overlay / 'dist/entry.js').write_text('incomplete deployment')
            run([str(script)], native, True)
            (overlay / 'dist/entry.js').write_text('overlay')
            (native / 'dist/entry.js').write_text('future native binary')
            run([str(script)], native, True)


if __name__ == '__main__':
    unittest.main()
