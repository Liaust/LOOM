"""Verify a retained OpenClaw bridge archive against its original build pins."""

import hashlib
import json
import posixpath
import re
import sys
import tarfile
from datetime import datetime
from pathlib import Path


PINS = json.loads(Path(__file__).with_name("inputs.json").read_text())
PACKAGE = "node_modules/openclaw"
RECEIPT = "loom-openclaw-bridge.json"
MARKERS = (b"LOOM_OPENCLAW_ADMISSION_CONFIG", b"LOOM admission unavailable")
NATIVE = "@openclaw/fs-safe-linux-x64-gnu"
ESBUILD = "@esbuild/linux-x64"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha256(file):
    digest = hashlib.sha256()
    for data in iter(lambda: file.read(1024 * 1024), b""):
        digest.update(data)
    return digest.hexdigest()


def regular(path):
    return path.is_file() and not path.is_symlink()


def verify_release(package, build):
    require(isinstance(package, dict) and package.get("name") == "openclaw"
            and package.get("version") == PINS["version"],
            "OpenClaw package version mismatch")
    require(isinstance(build, dict) and build.get("version") == PINS["version"]
            and build.get("commit") == PINS["sourceCommit"],
            "OpenClaw build info does not identify the pinned release source")


def verify_locked_packages(lock, packages):
    for name, manifest in packages.items():
        expected = lock["packages"][f"node_modules/{name}"]["version"]
        require(manifest.get("name") == name and manifest.get("version") == expected,
                f"Missing or mismatched locked package {name}")


def build_receipt(build, loom_commit, source_archive_sha):
    require(re.fullmatch(r"[a-f0-9]{40}", loom_commit), "Invalid LOOM source commit")
    require(source_archive_sha is None or re.fullmatch(r"[a-f0-9]{64}", source_archive_sha),
            "Invalid LOOM source archive checksum")
    build_id = f"loom-{PINS['sourceCommit'][:12]}-{loom_commit[:12]}"
    require(build.get("buildId") == build_id, "Patched build identity mismatch")
    require(build.keys() == {"version", "commit", "buildId", "builtAt", "modelCatalogUpdatedAt"},
            "Unexpected fields in patched build info")
    dates = []
    for field in ("modelCatalogUpdatedAt", "builtAt"):
        value = build[field]
        require(re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z", value),
                f"Invalid patched build info timestamp {field}")
        dates.append(datetime.fromisoformat(value[:-1] + "+00:00"))
    require(dates[0] <= dates[1], "Patched model catalog timestamp postdates the build")
    return {"schemaVersion": 1, "platform": "linux-x64-gnu", "loomCommit": loom_commit,
            "loomSourceArchiveSha256": source_archive_sha,
            "buildInfo": build, "inputs": PINS}


def check_member_path(member):
    name = member.name
    require("\\" not in name and not any(part in ("", ".", "..") for part in name.split("/")),
            "Unsafe archive member path")
    require(member.isfile() or member.isdir() or member.issym(), "Unexpected archive member type")
    if member.issym():
        target = posixpath.normpath(posixpath.join(posixpath.dirname(name), member.linkname))
        require("\\" not in member.linkname and target not in ("..", ".") and not target.startswith(("/", "../")),
                "Archive symlink leaves the artifact")


def check_members(archive):
    metadata_files = {
        *PINS["runtimeFiles"], RECEIPT, f"{PACKAGE}/package.json", f"{PACKAGE}/dist/build-info.json",
        *(f"node_modules/{name}/package.json" for name in (NATIVE, ESBUILD, "@openclaw/ai")),
    }
    metadata = {}
    found = set()
    files = set()
    markers = set()
    for member in archive:
        check_member_path(member)
        name = member.name
        require(name not in found, "Duplicate archive member")
        found.add(name)
        if member.isfile():
            files.add(name)
        require(name in metadata_files or name == "node_modules" or name.startswith("node_modules/"),
                "Unexpected top-level archive member")
        if name.startswith(f"{PACKAGE}/dist/"):
            require(not member.issym() and "node_modules" not in name[len(PACKAGE) + 1:].split("/") and
                    not name.endswith(".map"), "Unexpected source-only dist member")
        if name in metadata_files:
            require(member.isfile() and member.size <= 2 * 1024 * 1024, "Invalid archive metadata file")
            data = archive.extractfile(member).read()
            if name in PINS["runtimeFiles"]:
                require(hashlib.sha256(data).hexdigest() == PINS["runtimeFiles"][name],
                        f"Archived {name} differs from R005")
            metadata[name] = json.loads(data)
        elif member.isfile() and name.startswith(f"{PACKAGE}/dist/") and name.endswith((".js", ".mjs")):
            data = archive.extractfile(member).read()
            markers.update(marker for marker in MARKERS if marker in data)
    require(metadata_files == metadata.keys(), "Required archive metadata is missing")
    require(set(MARKERS) == markers, "The compiled Gateway is missing the reviewed admission bridge")
    required = {f"{PACKAGE}/openclaw.mjs", f"{PACKAGE}/dist/entry.js",
                f"node_modules/{NATIVE}/fs-safe-native.node", f"node_modules/{ESBUILD}/bin/esbuild"}
    require(required <= files, "Gateway entry point or Linux native dependencies missing")
    workers = [name for name in files if re.fullmatch(
        rf"{PACKAGE}/dist/worker-artifacts/[a-f0-9]{{64}}\.tar\.gz", name)]
    require(len(workers) == 1, "Expected one sealed worker graph")
    for name in (".openclaw-lifecycle-pending", "dist/openclaw-install-guard", "dist/postinstall-inventory.json"):
        require(f"{PACKAGE}/{name}" not in found, "Archive includes the upstream npm install lifecycle")
    return metadata


def check(archive_path, expected):
    require(regular(archive_path) and re.fullmatch(r"[a-f0-9]{64}", expected), "Expected a regular archive and its SHA-256")
    with archive_path.open("rb") as file:
        require(sha256(file) == expected, "Gateway archive checksum mismatch")
        file.seek(0)
        with tarfile.open(fileobj=file, mode="r|gz") as archive:
            metadata = check_members(archive)
    build = metadata[f"{PACKAGE}/dist/build-info.json"]
    verify_release(metadata[f"{PACKAGE}/package.json"], build)
    verify_locked_packages(metadata["package-lock.json"], {
        name: metadata[f"node_modules/{name}/package.json"] for name in (NATIVE, ESBUILD, "@openclaw/ai")
    })
    embedded = metadata[RECEIPT]
    receipt = build_receipt(build, embedded["loomCommit"], embedded["loomSourceArchiveSha256"])
    require(embedded == receipt, "Archive receipt disagrees with pinned inputs or build info")
    print(json.dumps({**receipt, "archiveSha256": expected}, sort_keys=True))


if __name__ == "__main__":
    try:
        require(len(sys.argv) == 4 and sys.argv[1] == "check", "Expected check, archive and SHA-256")
        check(Path(sys.argv[2]), sys.argv[3])
    except (OSError, EOFError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        sys.exit(f"OpenClaw bridge artifact: {error}")
