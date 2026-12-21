import importlib.util
import os
from pathlib import Path
import stat
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("recovery_directory", ROOT / "scripts/loom-recovery-directory.py")
recovery = importlib.util.module_from_spec(spec)
spec.loader.exec_module(recovery)


class RecoveryDirectoryTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.mount = self.root / "volume"
        self.mount.mkdir(mode=0o755)
        self.apps = self.mount / "application-data"
        self.apps.mkdir(mode=0o711)
        self.uid, self.gid = os.geteuid(), os.getegid()
        self.reader = self.uid + 100
        self.acls = {}
        self.changes = []
        real_fstat = os.fstat

        # Model only Linux mount IDs, the root-owned intermediate directory,
        # and the Linux ACL tool. The leaf operations use actual Unix dirfds.
        self.apps_inode = real_fstat(self.open_path(self.apps)).st_ino

        def fstat(fd):
            info = real_fstat(fd)
            if info.st_ino == self.apps_inode:
                return SimpleNamespace(**{key: 0 if key == "st_uid" else getattr(info, key)
                                          for key in dir(info) if key.startswith("st_")})
            return info

        outside = self.parent_inodes(self.root)
        self.mount_numbers = {}

        def mount_id(fd):
            inode = real_fstat(fd).st_ino
            return self.mount_numbers.get(inode, 1 if inode in outside else 2)

        for stub in (patch.object(recovery.os, "fstat", side_effect=fstat),
                     patch.object(recovery, "mount_id", side_effect=mount_id),
                     patch.object(recovery, "acl_command", side_effect=self.acl_command)):
            stub.start()
            self.addCleanup(stub.stop)

    def open_path(self, path):
        fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, fd)
        return fd

    @staticmethod
    def parent_inodes(path):
        return {member.stat().st_ino for member in (path, *path.parents)}

    def acl_command(self, fd, *args):
        info = os.fstat(fd)
        inode = info.st_ino
        if args[0] == "getfacl":
            fallback = {"user::rwx", "group::r-x" if info.st_mode & 0o050 else "group::---", "other::---"}
            return "\n".join(self.acls.get(inode, fallback))
        self.changes.append(args)
        if "-m" in args:
            defaults = {entry for entry in self.acls.get(inode, ()) if entry.startswith("default:")}
            named = set(args[-1].split(","))
            if info.st_mode & stat.S_ISGID:
                access = {"user::rwx", "group::r-x", "mask::r-x", "other::---"}
                defaults = {"default:" + entry for entry in access}
                self.acls[inode] = access | named | defaults
            else:
                self.acls[inode] = recovery.PRIVATE_ACL | named | {"mask::r-x"} | defaults
                os.fchmod(fd, 0o750)
        else:
            self.acls.pop(inode, None)

    def prepare(self, leaf, reader=None, group_reader=False):
        recovery.prepare_leaf(str(self.mount), str(leaf), self.uid, self.gid, reader, group_reader)

    def test_fresh_openclaw_and_notes_leaves_repeat_without_touching_existing_data(self):
        openclaw = self.apps / "openclaw-recovery"
        notes = self.apps / "notes-recovery"
        staging = self.mount / ".notes-recovery-staging"
        held = self.apps / "notes-recovery-held"
        parent_mode = stat.S_IMODE(self.apps.stat().st_mode)
        for path, reader in ((openclaw, None), (notes, self.reader), (staging, None), (held, None)):
            self.prepare(path, reader)
        self.assertEqual(openclaw.stat().st_mode & 0o777, 0o700)
        self.assertEqual(notes.stat().st_mode & 0o777, 0o750)
        self.assertEqual(staging.stat().st_mode & 0o777, 0o700)
        self.assertEqual(held.stat().st_mode & 0o777, 0o700)
        self.assertIn(f"user:{self.reader}:r-x", self.acls[notes.stat().st_ino])
        previous = openclaw / "latest.tar.gz"
        previous.write_bytes(b"complete fixture export")
        previous.chmod(0o600)
        saved = previous.stat()
        self.changes.clear()
        for path, reader in ((openclaw, None), (notes, self.reader), (staging, None), (held, None)):
            self.prepare(path, reader)
        self.assertEqual(self.changes, [])
        self.assertEqual(previous.stat(), saved)
        self.assertEqual(previous.read_bytes(), b"complete fixture export")
        self.assertEqual(stat.S_IMODE(self.apps.stat().st_mode), parent_mode)

    def test_missing_mount_and_redirected_components_fail_before_publication(self):
        leaf = self.apps / "openclaw-recovery"
        self.mount_numbers[self.mount.stat().st_ino] = 1
        with self.assertRaisesRegex(ValueError, "not mounted"):
            self.prepare(leaf)
        self.assertFalse(leaf.exists())
        self.mount_numbers.clear()
        self.mount_numbers[self.apps.stat().st_ino] = 3
        with self.assertRaisesRegex(ValueError, "parent"):
            self.prepare(leaf)
        self.mount_numbers.clear()
        prior = self.mount / "prior"
        self.apps.rename(prior)
        self.apps.symlink_to(prior)
        with self.assertRaises(OSError):
            self.prepare(leaf)
        self.assertFalse((prior / leaf.name).exists())
        self.apps.unlink()
        prior.rename(self.apps)
        leaf.symlink_to(self.root)
        with self.assertRaises(OSError):
            self.prepare(leaf)
        self.assertTrue(leaf.is_symlink())

    def test_bad_owner_mode_and_unknown_acl_fail_without_repair(self):
        notes = self.apps / "notes-recovery"
        notes.mkdir(mode=0o700)
        with self.assertRaisesRegex(ValueError, "owner"):
            recovery.prepare_leaf(str(self.mount), str(notes), self.uid + 1, self.gid, self.reader)
        notes.chmod(0o755)
        with self.assertRaisesRegex(ValueError, "unsafe"):
            self.prepare(notes, self.reader)
        self.assertEqual(notes.stat().st_mode & 0o777, 0o755)
        notes.chmod(0o700)
        self.acls[notes.stat().st_ino] = recovery.PRIVATE_ACL | {f"user:{self.reader + 1}:r-x", "mask::---"}
        with self.assertRaisesRegex(ValueError, "unsafe"):
            self.prepare(notes, self.reader)
        self.assertEqual(self.changes, [])
        self.assertEqual(notes.stat().st_mode & 0o777, 0o700)

    def test_existing_notes_reader_is_preserved_and_only_its_mask_is_repaired(self):
        notes = self.apps / "notes-recovery"
        notes.mkdir(mode=0o700)
        reader = f"user:{self.reader}:r-x"
        inherited = {"default:" + entry for entry in recovery.PRIVATE_ACL | {reader, "mask::r-x"}}
        self.acls[notes.stat().st_ino] = recovery.PRIVATE_ACL | {reader, "mask::---"} | inherited
        self.prepare(notes, self.reader)
        self.assertEqual(self.changes, [("setfacl", "-m", reader)])
        self.assertEqual(self.acls[notes.stat().st_ino], recovery.PRIVATE_ACL | {reader, "mask::r-x"} | inherited)

    def test_failed_acl_initialization_allows_a_clean_retry(self):
        leaf = self.apps / "openclaw-recovery"
        with patch.object(recovery, "acl_command", side_effect=subprocess.CalledProcessError(1, "setfacl")):
            with self.assertRaises(subprocess.CalledProcessError):
                self.prepare(leaf)
        self.assertFalse(leaf.exists())
        self.prepare(leaf)
        self.assertEqual(stat.S_IMODE(leaf.stat().st_mode), 0o700)

    def test_hermes_prepares_its_own_group_readable_leaf(self):
        workspace = self.mount / "account" / "workspace"
        workspace.mkdir(parents=True)
        workspace.chmod(0o770)
        leaf = workspace / "recovery-hermes-native"
        self.prepare(leaf, self.reader, group_reader=True)
        self.assertEqual(stat.S_IMODE(leaf.stat().st_mode), 0o2750)
        self.assertIn(f"default:user:{self.reader}:r-x", self.acls[leaf.stat().st_ino])
        leaf.chmod(0o2770)
        existing = {"user::rwx", f"user:{self.reader}:r-x", "group::rwx", "mask::rwx", "other::---"}
        existing |= {"default:" + entry for entry in existing}
        self.acls[leaf.stat().st_ino] = existing
        self.changes.clear()
        self.prepare(leaf, self.reader, group_reader=True)
        self.assertEqual(self.changes, [])
        self.assertEqual(stat.S_IMODE(leaf.stat().st_mode), 0o2770)
        self.assertEqual(self.acls[leaf.stat().st_ino], existing)

    def test_openclaw_failed_native_export_keeps_the_last_complete_file(self):
        leaf = self.apps / "openclaw-recovery"
        self.prepare(leaf)
        latest = leaf / "latest.tar.gz"
        latest.write_bytes(b"last complete capture")
        latest.chmod(0o600)
        scratch = self.root / "scratch"
        scratch.mkdir()
        state = self.root / "state"
        state.mkdir()
        config = self.root / "config"
        config.touch()
        fixture_bin = self.root / "bin"
        fixture_bin.mkdir()
        mock_stat = fixture_bin / "stat"
        mock_stat.write_text(f"#!/bin/sh\ncase \"$1\" in -f) echo tmpfs;; *) echo {self.uid}:700:directory;; esac\n")
        mock_stat.chmod(0o700)
        node = fixture_bin / "node"
        node.write_text("#!/bin/sh\nexit 11\n")
        node.chmod(0o700)
        result = subprocess.run(["bash", str(ROOT / "modules/openclaw-gateway/recovery.sh"), str(self.root), str(leaf)],
                                env={**os.environ, "PATH": f"{fixture_bin}:{os.environ['PATH']}",
                                     "RUNTIME_DIRECTORY": str(scratch), "OPENCLAW_STATE_DIR": str(state),
                                     "OPENCLAW_CONFIG_PATH": str(config)}, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("native capture or verification failed", result.stderr)
        self.assertEqual(latest.read_bytes(), b"last complete capture")
        self.assertEqual(latest.stat().st_mode & 0o777, 0o600)


if __name__ == "__main__":
    unittest.main()
