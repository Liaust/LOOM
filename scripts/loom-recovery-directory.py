#!/usr/bin/env python3
"""Prepare one private recovery leaf without changing its mounted ancestors."""

import argparse
from contextlib import ExitStack
import grp
import os
from pathlib import Path
import pwd
import stat
import subprocess
import sys


DIRECTORY = os.O_DIRECTORY | os.O_NOFOLLOW
# Traversal only needs search permission on an ancestor such as a 0711 mount.
ANCESTOR = DIRECTORY | getattr(os, "O_PATH", os.O_RDONLY)
PRIVATE_ACL = {"user::rwx", "group::---", "other::---"}


def open_chain(stack, path):
    descriptors = []
    for part in path.parts:
        fd = os.open(part, ANCESTOR, dir_fd=descriptors[-1] if descriptors else None)
        stack.callback(os.close, fd)
        descriptors.append(fd)
    return descriptors


def mount_id(fd):
    with open(f"/proc/self/fdinfo/{fd}", encoding="ascii") as info:
        for line in info:
            if line.startswith("mnt_id:"):
                return int(line.split()[1])
    raise ValueError("could not establish recovery mount identity")


def acl_command(fd, *args):
    return subprocess.run([*args, "--", f"/proc/self/fd/{fd}"], check=True,
                          capture_output=True, text=True, pass_fds=(fd,)).stdout


def check_access(fd, uid, gid, reader, created, group_reader):
    if created:
        # A new leaf may inherit ACLs or setgid from its parent. Apply the
        # producer's policy to that inode before granting it to the writer.
        acl_command(fd, "setfacl", "--set", "u::rwx,g::---,o::---", "--remove-default")
        os.fchown(fd, uid, gid)
        os.fchmod(fd, 0o2750 if group_reader else 0o700)
        if group_reader:
            acl_command(fd, "setfacl", "-m", f"user:{reader}:r-x,default:user:{reader}:r-x")
    info = os.fstat(fd)
    if (info.st_uid, info.st_gid) != (uid, gid):
        raise ValueError("unexpected recovery directory owner")

    entries = set(acl_command(fd, "getfacl", "-cpnE").split())
    mode = stat.S_IMODE(info.st_mode)
    if group_reader:
        # Existing Hermes leaves can carry the trusted group's write mode
        # and the same backup reader's access and default ACLs.
        allowed = {"user::rwx", f"user:{reader}:r-x", "group::r-x", "group::rwx", "mask::r-x", "mask::rwx", "other::---"}
        allowed |= {"default:" + entry for entry in allowed}
        if mode in (0o2750, 0o2770) and entries <= allowed and {"user::rwx", "other::---"} <= entries:
            return
    elif reader is not None:
        reader_entry = f"user:{reader}:r-x"
        defaults = {entry for entry in entries if entry.startswith("default:")}
        if defaults and not defaults <= {"default:" + entry for entry in PRIVATE_ACL | {reader_entry, "mask::r-x", "mask::---"}}:
            raise ValueError("unsafe recovery directory default access")
        access = entries - defaults
        expected = PRIVATE_ACL | {reader_entry, "mask::r-x"}
        if mode == 0o750 and access == expected:
            return
        if mode == 0o700 and access in (PRIVATE_ACL, PRIVATE_ACL | {reader_entry, "mask::---"}):
            acl_command(fd, "setfacl", "-m", reader_entry)
            if (stat.S_IMODE(os.fstat(fd).st_mode) == 0o750
                    and set(acl_command(fd, "getfacl", "-cpnE").split()) == expected | defaults):
                return
    elif mode == 0o700 and entries == PRIVATE_ACL:
        return
    raise ValueError("unsafe recovery directory access")


def prepare_leaf(mount, leaf, uid, gid, reader=None, group_reader=False):
    mount_path, path = Path(mount), Path(leaf)
    if (str(path) != leaf or str(mount_path) != mount or not mount_path.is_absolute()
            or mount_path == Path("/") or mount_path not in path.parents or ".." in path.parts):
        raise ValueError("recovery directory is outside its exact mount")

    with ExitStack() as stack:
        parents = open_chain(stack, path.parent)
        mount_index = len(mount_path.parts) - 1
        mount_number = mount_id(parents[mount_index])
        if mount_id(parents[mount_index - 1]) == mount_number:
            raise ValueError("recovery data volume is not mounted")
        for fd in parents[mount_index + 1:]:
            info = os.fstat(fd)
            if mount_id(fd) != mount_number or (not group_reader and (info.st_uid != 0 or info.st_mode & 0o022)):
                raise ValueError("unsafe recovery directory parent")

        parent = parents[-1]
        protected_parent = len(parents) > mount_index + 1
        if not protected_parent and reader is not None:
            raise ValueError("a recovery reader requires a protected parent")
        parent_info = os.fstat(parent)
        if group_reader and (uid != os.geteuid() or gid != os.getegid()
                             or parent_info.st_uid != uid or parent_info.st_gid != pwd.getpwuid(uid).pw_gid
                             or parent_info.st_mode & 0o002):
            raise ValueError("group-readable recovery requires its owning service account and workspace")
        created = False
        try:
            os.mkdir(path.name, 0o700, dir_fd=parent)
            created = True
        except FileExistsError:
            pass
        fd = os.open(path.name, DIRECTORY | os.O_RDONLY, dir_fd=parent)
        stack.callback(os.close, fd)
        if mount_id(fd) != mount_number:
            raise ValueError("recovery directory is on an unexpected mount")
        if created and os.fstat(fd).st_uid != os.geteuid():
            raise ValueError("new recovery directory was replaced")
        # A non-root owner of the mount can rename immediate children. Never
        # repair metadata on a leaf opened from that parent after mkdir.
        initialize = created and protected_parent
        try:
            check_access(fd, uid, gid, reader, initialize, group_reader)
        except (OSError, ValueError, subprocess.CalledProcessError):
            # An interrupted initialization can be retried if the empty leaf
            # is still the inode this start created under the owning parent.
            if initialize:
                try:
                    current = os.stat(path.name, dir_fd=parent, follow_symlinks=False)
                    if os.path.samestat(os.fstat(fd), current):
                        os.rmdir(path.name, dir_fd=parent)
                except OSError:
                    pass
            raise

        current = open_chain(stack, path)[-1]
        if not os.path.samestat(os.fstat(fd), os.fstat(current)) or mount_id(current) != mount_number:
            raise ValueError("recovery directory changed during preparation")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reader")
    parser.add_argument("--group-reader", action="store_true")
    parser.add_argument("mount")
    parser.add_argument("owner")
    parser.add_argument("group")
    parser.add_argument("paths", nargs="+")
    args = parser.parse_args()
    if args.group_reader and args.reader is None:
        parser.error("--group-reader requires --reader")
    try:
        uid = pwd.getpwnam(args.owner).pw_uid
        gid = grp.getgrnam(args.group).gr_gid
        reader = pwd.getpwnam(args.reader).pw_uid if args.reader else None
        for path in args.paths:
            prepare_leaf(args.mount, path, uid, gid, reader, args.group_reader)
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        # Unit logs need a failure class, not a path or ACL from private data.
        reason = str(error) if isinstance(error, ValueError) else type(error).__name__
        sys.exit(f"Recovery directory preparation failed: {reason}")


if __name__ == "__main__":
    main()
