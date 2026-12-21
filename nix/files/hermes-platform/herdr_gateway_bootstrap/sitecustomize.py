"""Opt-in bootstrap for this Herdr launch's native gateway, never a global hook."""
import importlib.machinery
import importlib.util
import os
import sys

# Preserve an existing runtime sitecustomize (notably a Nix Python bootstrap).
_here = os.path.realpath(os.path.dirname(__file__))
try:
    _cwd = os.path.realpath(os.getcwd())
except FileNotFoundError:
    _cwd = ""
_paths = [p for p in sys.path if p and os.path.realpath(p) not in {_here, _cwd}]
_spec = importlib.machinery.PathFinder.find_spec("sitecustomize", _paths)
if _spec and _spec.origin and os.path.realpath(_spec.origin) != os.path.realpath(__file__):
    _original = importlib.util.module_from_spec(_spec)
    _spec.loader.exec_module(_original)

_args = getattr(sys, "orig_argv", [])
if (os.environ.get("LOOM_HERDR_STATUS_METADATA") == "1"
        and os.environ.get("HERMES_TUI_SIDECAR_URL")
        and os.environ.get("LOOM_HERDR_TUI_DIR")
        and os.path.basename(sys.argv[0]) == "hermes"):
    try:
        import hashlib
        import json
        from pathlib import Path
        _frontend = Path(os.environ["LOOM_HERDR_TUI_DIR"])
        _manifest = json.loads((_frontend / "dist/hermes-build.json").read_text())
        _native = Path(os.environ["HERMES_TUI_DIR"]) / "dist/entry.js"
        if (_manifest["loomPatch"] != "loom-composer-viewport-v1"
                or _manifest["upstreamRevision"] != os.environ.get("HERMES_REVISION")
                or hashlib.sha256(_native.read_bytes()).hexdigest() != _manifest["upstreamOutputHash"]
                or hashlib.sha256((_frontend / "dist/entry.js").read_bytes()).hexdigest() != _manifest["outputHash"]):
            raise ValueError("native frontend changed")
        os.environ["HERMES_TUI_DIR"] = str(_frontend)
    except Exception:
        sys.stderr.write("Herdr scrolling input overlay unavailable: frontend version mismatch; using native Hermes.\n")

if (os.environ.get("LOOM_HERDR_STATUS_METADATA") == "1"
        and os.environ.get("HERMES_TUI_SIDECAR_URL")
        and any(_args[i:i + 2] == ["-m", "tui_gateway.entry"] for i in range(len(_args) - 1))):
    try:
        import hermes_bootstrap
        hermes_bootstrap.harden_import_path()
        sys.path.insert(1, os.path.dirname(_here))
        from herdr_publisher import install
        install()
    except Exception:
        sys.stderr.write("Herdr compact status unavailable: gateway adapter could not load.\n")
