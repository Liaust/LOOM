# Incident Evidence And Handoff

## Useful Evidence

Keep what the next reader needs. Do not invent a job, ID or formal timeline
for an ordinary file or service problem.

- requested outcome and incident scope;
- expected and observed behavior;
- affected node, service, path or storage entry;
- first/latest timestamps and timezone;
- correlation, job, worker-run, transfer, or storage IDs;
- exact commands and concise relevant output;
- relevant reproduction, intermittent behavior or reason not to repeat;
- attempted repairs and result of each;
- defect classification and suspected component;
- constraints, forbidden actions, and current production/data safety state;
- next owner, requested action, and required validation.

Separate observations, inferences, and unknowns.

## Useful Read-Only Commands

```bash
loom health
loom health list --host
loom activity status
loom health history protection recovery_package --host
```

Use the narrower project, storage, or node skill for domain-specific commands.
For an incident tied to a known retained job ID, the job's inspect, events and
logs readers preserve its history. Use the approved support-bundle procedure
only when the scoped evidence is insufficient. Confirm exact flags with
`--help` and use redaction defaults.

## Bounded Remediation Gate

Proceed only when all are true:

1. the failing layer and owner are identified;
2. the action is within explicit scope and authority;
3. expected state change and rollback are known;
4. evidence is preserved;
5. validation tests the original symptom and downstream health;
6. credentials and user data remain protected.

Otherwise stop at a plan or handoff.
