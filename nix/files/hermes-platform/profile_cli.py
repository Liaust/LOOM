"""Expose native Hermes in a Box profile without sharing another user's PATH."""
import argparse
import json
import os
from pathlib import Path
import re
import shlex
import tempfile

NATIVE_BINARY = Path("/etc/profiles/per-user/agents/bin/hermes")


def launcher(profile_home, binary=NATIVE_BINARY):
    profile_home, binary = Path(profile_home), Path(binary)
    if (not profile_home.is_absolute() or profile_home.parent.name != "profiles"
            or not re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,63}", profile_home.name)
            or not binary.is_absolute() or "\0" in str(profile_home) + str(binary)):
        raise ValueError("an explicit named native profile and executable are required")
    home = profile_home / "home"
    env = dict(HOME=home, HERMES_HOME=profile_home, HERMES_REAL_HOME=home,
               XDG_CONFIG_HOME=home / ".config", XDG_CACHE_HOME=home / ".cache",
               XDG_DATA_HOME=home / ".local/share", XDG_STATE_HOME=home / ".local/state")
    exports = "".join(f"export {key}={shlex.quote(str(value))}\n" for key, value in env.items())
    # Native Hermes consumes the first profile selector before normal CLI parsing.
    command = shlex.join([str(binary), "--profile", profile_home.name])
    return '#!/bin/sh\n' + exports + 'exec ' + command + ' "$@"\n'


def install(profile_home, binary=NATIVE_BINARY):
    import yaml
    profile_home = Path(profile_home)
    content = launcher(profile_home, binary).encode()
    if profile_home.resolve() != profile_home or not profile_home.is_dir():
        raise ValueError("the selected native profile must already exist")
    marker = json.loads((profile_home / "loom-box-owner.json").read_bytes())
    config = yaml.safe_load((profile_home / "config.yaml").read_bytes())
    context = config.get("profile_context", {})
    home = profile_home / "home"
    target = home / "bin/hermes"
    if (marker.get("schema_version") != "loom.box_agent.v1" or marker.get("profile") != profile_home.name
            or marker.get("retired") is not False
            or context.get("required_cwd") != marker.get("workdir")
            or context.get("allow_root_auth_fallback") is not False
            or context.get("environment", {}).get("PATH", "").split(":")[0] != str(target.parent)
            or config.get("terminal", {}).get("home_mode") != "profile"
            or not target.parent.is_dir() or target.parent.resolve() != target.parent
            or not os.access(binary, os.X_OK) or Path(binary).resolve() == target):
        raise ValueError("the native Box profile or executable binding differs")
    if target.is_symlink():
        raise ValueError("the existing launcher is symlinked; preserve it for review")
    if target.exists():
        if not target.is_file() or target.read_bytes() != content or not os.access(target, os.X_OK):
            raise ValueError("the existing launcher differs; preserve it for review")
        return dict(status="unchanged", path=str(target), profile=profile_home.name)
    fd, name = tempfile.mkstemp(prefix=".hermes-launcher-", dir=target.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            os.fchmod(stream.fileno(), 0o700)
            stream.write(content)
            stream.flush()
            os.fsync(stream.fileno())
        os.link(name, target)  # Publish atomically without replacing a concurrent file.
    finally:
        os.unlink(name)
    descriptor = os.open(target.parent, os.O_RDONLY)
    try:
        os.fsync(descriptor)
    finally:
        os.close(descriptor)
    return dict(status="installed", path=str(target), profile=profile_home.name)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--profile-home", type=Path, required=True)
    options = parser.parse_args()
    print(json.dumps(install(options.profile_home), sort_keys=True))
