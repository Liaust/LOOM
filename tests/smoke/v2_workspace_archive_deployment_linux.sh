#!/usr/bin/env bash
set -euo pipefail

# Only rendered activation functions and tiny self-owned fixtures are executed.
[[ $(uname -s) == Linux && $(id -u) == 0 && $# == 1 ]] || {
  echo 'Requires Linux/root and one rendered loomAgentsAccess text file' >&2
  exit 1
}
for tool in python3 bash awk find flock getfacl id mkdir mktemp mv readlink rm setfacl setpriv sha256sum stat; do
  command -v "$tool" >/dev/null
done
fixture=$(mktemp -d /tmp/loom-workspace-acl.XXXXXX)
identity=$(stat -c '%d:%i' "$fixture")
cleanup() {
  [[ -d $fixture && ! -L $fixture && $(stat -c '%d:%i' "$fixture") == "$identity" ]] || return 1
  rm -rf --one-file-system -- "$fixture"
  [[ ! -e $fixture && ! -L $fixture ]]
}
trap cleanup EXIT
python3 - "$1" "$fixture" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

rendered = Path(sys.argv[1]).read_text()
root = Path(sys.argv[2])
os.chmod(root, 0o755)
box = root / 'box'
storage = root / 'storage'
state = root / 'state'
archive = storage / 'archive'
receipts = root / 'read-grants'
storage_receipt = receipts / 'storage'
state_receipt = receipts / 'state'
walks = root / 'read-walks'
names = ('grant_agent_read_write', 'walk_agent_read_only', 'agent_read_grant_identity',
         'agent_read_grant_root_ok', 'grant_agent_read_only', 'protect_workspace_archive_categories')
functions = []
for name in names:
    matches = list(re.finditer(r'(?m)^( *)' + name + r'\(\) \{\n', rendered))
    assert len(matches) == 1, name
    start = matches[0]
    end = re.search(r'(?m)^' + start.group(1) + r'\}\s*$', rendered[start.end():])
    assert end, name
    functions.append(rendered[start.start():start.end() + end.end()])
script = '\n'.join(functions)

# Observe only the broad walks and simulate a failed batched ACL command after
# applying the change, leaving the same partial state as an interrupted walk.
find_wrapper = root / 'find-wrapper'
find_wrapper.write_text('''#!/usr/bin/env bash
if [[ ${1:-} == -P && ( ${2:-} == "$FIXTURE_STORAGE" || ${2:-} == "$FIXTURE_STATE" ) ]]; then
    printf '%s\\n' "$2" >> "$FIXTURE_READ_WALKS"
fi
exec "$FIXTURE_FIND" "$@"
''')
acl_wrapper = root / 'setfacl-wrapper'
acl_wrapper.write_text('''#!/usr/bin/env bash
"$FIXTURE_SETFACL" "$@" || exit $?
for arg in "$@"; do
    if [[ -n ${FAIL_ACL_TARGET:-} && $arg == "$FAIL_ACL_TARGET" ]]; then
        exit 23
    fi
done
''')
for wrapper in (find_wrapper, acl_wrapper):
    wrapper.chmod(0o700)
fixture_env = dict(os.environ, FIXTURE_FIND=shutil.which('find'), FIXTURE_SETFACL=shutil.which('setfacl'),
                   FIXTURE_STORAGE=str(storage), FIXTURE_STATE=str(state), FIXTURE_READ_WALKS=str(walks))

# Substitute only executable locations, configured roots and fixture identities.
def executable(match):
    name = match.group(1)
    if name == 'find':
        return str(find_wrapper)
    if name == 'setfacl':
        return str(acl_wrapper)
    assert name in ('awk', 'flock', 'getfacl', 'id', 'mkdir', 'mktemp', 'mv', 'readlink', 'rm', 'sha256sum', 'stat'), name
    return shutil.which(name)
script = re.sub(r'/nix/store/[^/\s]+/bin/([a-z0-9]+)', executable, script)
script = script.replace('/srv/loom/box', str(box)).replace('/srv/loom/storage', str(storage))
script = script.replace('/var/lib/loom', str(state)).replace('/run/loom-agent-read-grants', str(receipts))
script = script.replace('u:agents:', 'u:65534:').replace('u:loom:', 'u:root:')
script = re.sub(r'\bid( -u)? agents\b', r'id\1 nobody', script)
script = script.replace("'loom'", "'root'").replace('!= loom ]', '!= root ]')
assert all(path not in script for path in ('/srv/loom', '/var/lib/loom', '/run/loom-agent-read-grants', '/nix/store/'))
assert 'u:agents:' not in script and 'u:loom:' not in script

def command(*args, check=True, env=None):
    return subprocess.run(args, check=check, capture_output=True, text=True, env=env)

assert command('id', '-u', 'nobody').stdout.strip() == '65534'

def activate(check=True, grant_script=script, fail_acl=None):
    # Call the read wrapper in a shell guard to verify failure propagation
    # with errexit suppressed inside the function.
    invocation = grant_script + f'''
grant_agent_read_write {box}
grant_agent_read_only {storage} || exit $?
grant_agent_read_only {state} || exit $?
protect_workspace_archive_categories
'''
    env = dict(fixture_env, FAIL_ACL_TARGET=str(fail_acl) if fail_acl else '')
    return command('bash', '-euo', 'pipefail', '-c', invocation, check=check, env=env)

def expect_walks(*expected):
    observed = walks.read_text().splitlines() if walks.exists() else []
    assert observed == [str(path) for path in expected], observed
    walks.write_text('')

def snapshot(path):
    result = {}
    for entry in [path] + sorted(path.rglob('*')):
        s = entry.lstat()
        result[str(entry.relative_to(path))] = {
            'identity': (s.st_dev, s.st_ino, s.st_uid, s.st_gid, s.st_mode, s.st_mtime_ns, s.st_nlink),
            'sha256': hashlib.sha256(entry.read_bytes()).hexdigest() if entry.is_file() else None,
            'xattrs': {key: os.getxattr(entry, key).hex() for key in sorted(os.listxattr(entry))},
        }
    return result

for kind in ('Topics', 'Projects', 'Library'):
    (box / kind).mkdir(parents=True)
    category = archive / kind.lower()
    category.mkdir(parents=True)
    os.chmod(category, 0o2750)
    command('setfacl', '-m', 'u:65534:r-x,d:u:65534:r-x', str(category))

protected_intakes = []
for intake in (storage / 'imports', root / 'state/lane', storage / 'Boxes/company'):
    batch = intake / 'node/date/batch'
    batch.mkdir(parents=True)
    file = batch / 'committed.bin'
    file.write_bytes(b'committed intake permission fixture\n')
    os.chmod(batch, 0o700)
    os.chmod(file, 0o600)
    command('setfacl', '-m', 'u:65534:r--,m::---', str(file))
    protected_intakes.append((intake, snapshot(intake)))

ordinary = storage / 'ordinary'
ordinary.mkdir(mode=0o700)
ordinary_file = ordinary / 'readable.txt'
ordinary_file.write_text('ordinary Storage fixture\n')
ordinary_file.chmod(0o600)
external = root / 'external'
external.mkdir(mode=0o700)
(external / 'private.txt').write_text('outside the read walk\n')
external_before = snapshot(external)
(ordinary / 'outside').symlink_to(external, target_is_directory=True)

source = box / 'Topics/pilot'
(source / '.loom-acceptance').mkdir(parents=True)
payload = source / '.loom-acceptance/payload.md'
payload.write_bytes(b'only a disposable deployment fidelity fixture\n')
payload_bytes = payload.read_bytes()
os.chmod(payload, 0o640)
for directory in (source, source / '.loom-acceptance'):
    os.chmod(directory, 0o2750)
    command('setfacl', '-m', 'u:65534:rwx,m::r-x,d:u:65534:rwx,d:m::r-x', str(directory))
command('setfacl', '-m', 'u:65534:rw-,m::r--', str(payload))
container = archive / 'topics/pilot'
container.mkdir()
intent = container / '.archive-intent.json'
intent.write_bytes(b'{"fixture":"pending"}\n')
os.chmod(intent, 0o600)
before = snapshot(source)
intent_before = snapshot(intent)
category_before = (archive / 'topics').stat()

for _ in range(2):
    activate()
    dir_acl = command('getfacl', '-cn', str(ordinary)).stdout.splitlines()
    file_acl = command('getfacl', '-cn', str(ordinary_file)).stdout.splitlines()
    assert 'user:65534:r-x' in dir_acl and 'default:user:65534:r-x' in dir_acl, 'directory grant drifted'
    assert 'user:65534:r--' in file_acl, 'file grant drifted'
    assert snapshot(external) == external_before, 'descendant symlink target changed'
    assert snapshot(source) == before, 'pending source changed'
    assert snapshot(intent) == intent_before, 'authenticated intent changed'
    for intake, expected in protected_intakes:
        assert snapshot(intake) == expected, 'committed or staged Lane payload ACL/mode changed'
after = (archive / 'topics').stat()
assert (after.st_dev, after.st_ino, after.st_mode, after.st_mtime_ns) == (
    category_before.st_dev, category_before.st_ino, category_before.st_mode, category_before.st_mtime_ns)
expect_walks(storage, state)
assert receipts.stat().st_mode & 0o777 == 0o700
for receipt in (storage_receipt, state_receipt):
    s = receipt.stat()
    assert s.st_uid == 0 and s.st_mode & 0o777 == 0o600 and s.st_nlink == 1
    assert re.fullmatch(r'[0-9a-f]{64}\n', receipt.read_text())
print('PASS pending activation x2: one walk per root, effective grants, and source/intent/Lane fidelity')

moved_in = root / 'restored.txt'
moved_in.write_text('restored fixture without its inherited ACL\n')
moved_in.chmod(0o600)
moved_in.rename(ordinary / moved_in.name)
moved_in = ordinary / moved_in.name
activate()
expect_walks()
assert 'user:65534:r--' not in command('getfacl', '-cn', str(moved_in)).stdout
storage_receipt.unlink()
activate()
expect_walks(storage)
assert 'user:65534:r--' in command('getfacl', '-cn', str(moved_in)).stdout
command('setfacl', '-m', 'm::---,d:m::---', str(storage))
activate()
expect_walks(storage)
root_acl = command('getfacl', '-cn', str(storage)).stdout.splitlines()
assert 'user:65534:r-x' in root_acl and 'default:user:65534:r-x' in root_acl
print('PASS explicit per-root invalidation and automatic access/default ACL repair')

damaged_receipt = root / 'damaged-receipt'
damaged_receipt.write_text('fixture sentinel\n')
storage_receipt.unlink()
storage_receipt.symlink_to(damaged_receipt)
assert activate(check=False, fail_acl=ordinary_file).returncode != 0
expect_walks(storage)
assert not storage_receipt.exists() and not storage_receipt.is_symlink()
assert damaged_receipt.read_text() == 'fixture sentinel\n'
activate()
expect_walks(storage)
assert storage_receipt.is_file()
print('PASS damaged receipt and failed ACL batch leave no success receipt; retry repairs')

held_state = root / 'held-state'
state.rename(held_state)
state.mkdir()
(state / 'replacement.txt').write_text('different state inode\n')
activate()
expect_walks(state)
assert 'user:65534:r--' in command('getfacl', '-cn', str(state / 'replacement.txt')).stdout
state.rename(root / 'replacement-state')
state.symlink_to(held_state, target_is_directory=True)
assert activate(check=False).returncode != 0
expect_walks()
assert not state_receipt.exists()
state.unlink()
held_state.rename(state)
activate()
expect_walks(state)
altered_policy = script.replace('walk_agent_read_only() {', 'walk_agent_read_only() {\n  : "fixture policy change"', 1)
activate(grant_script=altered_policy)
expect_walks(storage, state)
activate()
expect_walks(storage, state)
for intake, expected in protected_intakes:
    assert snapshot(intake) == expected, 'repair rewrote a protected intake'
assert snapshot(external) == external_before, 'repair followed a descendant symlink'
print('PASS replaced root, symlink rejection and changed rendered policy')

destination = container / 'content'
source.rename(destination)
for _ in range(2):
    activate()
    assert snapshot(destination) == before, 'archived payload changed'
    assert snapshot(intent) == intent_before, 'archived intent changed'
test = 'import os,sys; os.open(sys.argv[1], int(sys.argv[2]))'
for flags in (os.O_RDONLY, os.O_WRONLY):
    attempt = command('setpriv', '--reuid=65534', '--regid=65534', '--clear-groups',
                      'python3', '-c', test, str(destination / '.loom-acceptance/payload.md'), str(flags), check=False)
    if flags == os.O_RDONLY:
        assert attempt.returncode == 0, 'declared archive reader lost read access'
    else:
        assert attempt.returncode != 0 and 'PermissionError' in attempt.stderr, 'archive reader gained write access'
assert (destination / '.loom-acceptance/payload.md').read_bytes() == payload_bytes
print('PASS archived activation x2: exact fidelity, declared reader read works/write denied, owner read works')

destination.rename(source)
for _ in range(2):
    activate()
    assert snapshot(source) == before, 'restored payload changed'
print('PASS restored activation x2: exact inode/mode/mtime/ACL/hash round trip')

category = archive / 'library'
category.rename(archive / 'library.saved')
category.symlink_to(external, target_is_directory=True)
assert activate(check=False).returncode != 0
assert snapshot(external) == external_before, 'symlink target changed'
category.unlink()
(archive / 'library.saved').rename(category)
os.chmod(category, 0o770)
assert activate(check=False).returncode != 0
os.chmod(category, 0o2750)
os.chown(category, 65534, 65534)
assert activate(check=False).returncode != 0
print('PASS invalid category symlink/mode/owner fails closed')
print(json.dumps({'checks': 7, 'payload_bytes': len(payload.read_bytes()), 'production_actions': 0}))
PY
