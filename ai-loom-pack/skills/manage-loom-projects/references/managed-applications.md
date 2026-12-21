# Retained Managed Application Records

Project-side application provisioning is retired in v2. Use the existing
deployment tools, native manager and service runbook for active workloads.
Earlier manifests, artifact descriptors, plans and receipts explain existing
installations and recovery. Preserve them in place.

## Identify The Real Owner

Find the application source, target host, deployed generation, service manager
and data paths. Use the application's own build and packaging tools with its
committed lockfiles. Ordinary application code, builds and tests can proceed
within the current work scope. Coordinate only where source or deployment
authority actually overlaps. Read the relevant [historical record notes](managed-application-recipes.md)
for a retained installation.

## Data, Credentials And Exposure

Use existing approved runtime references. For new agent secrets use the
enrolled 1Password profile. Preserve existing OpenBao and Proton Pass bindings,
working OAuth grants and protected service configuration. The authorized
credential owner resolves a missing grant. Keep account identity, application
configuration and the action's permission distinct.

Preserve state, ownership and effective protection. Check the operating
database's recovery evidence and use its owner before any restart or copy.
Compare the coverage recorded by earlier `backup: cloud_history` bindings
with actual package or upload evidence. Manager reachability, authenticated
readiness, client acceptance and backup evidence are separate.

A public endpoint requires explicit scope and a named ingress owner. Verify
DNS, trusted TLS, route identity and the application's own authentication and
response on the target. Preserve the existing route until the agreed replacement
passes its checks.
