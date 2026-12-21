# Node And Runtime Commands

## Broad Health

```bash
loom health
loom admin node list
loom admin node health <node-ref>
loom admin node show <node-ref>
```

If a command cannot reach main, keep that error. Check the selected config and
socket before diagnosing a remote node as unhealthy.

## Service Evidence

```bash
loom health list --host --json
loom health show <service> <check> --host
loom health history <service> <check> --host
```

Check the observation timestamp and reported native owner. For an authorized
live check, use the recorded manager and exact unit from its runbook. Linux
systemd units use `systemctl status <unit>` and `journalctl -u <unit>` in the
appropriate system or user manager. Managed apps also have their own health check.

## Activity And Retained Jobs

Use `loom activity status` for the host recorder or `loom activity explain
--help` to choose a time range and scope. Inspect current workloads through
the owning program, timer or service manager.

For a retained job with a known ID, `loom job inspect`, `loom job events`
and `loom job logs` still read the saved evidence. For an existing worker
receipt, `loom worker inspect` reads the named worker. Use these paths for
the existing record. Use the native owner for a new run or any retry.

## Production Updates

```bash
loom update status
loom update history
loom update plan --help
```

Use the production update runbook for plan inputs, apply, rollback, and
validation. A CLI subcommand existing does not authorize a live update or NixOS
rebuild.
