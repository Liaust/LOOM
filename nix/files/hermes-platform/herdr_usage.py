"""Project supplied Hermes accounting rows for Herdr. No profile or provider access.

SessionDB and Insights own the database contract. Model rows are per-call deltas;
session totals are a legacy fallback, never added on top of those deltas. Dates
describe session-start cohorts, not the time each individual API call happened.
"""
from __future__ import annotations

import math
import posixpath
from collections import defaultdict

COUNTERS = ("input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "reasoning_tokens", "api_call_count")


def number(value):
    try:
        value = float(value or 0)
        return max(0, int(value)) if math.isfinite(value) else 0
    except (TypeError, ValueError, OverflowError):
        return 0


def project_for(row, by_id, box_roots=()):
    """Use recorded location, then ancestors. Never infer project from agent name."""
    at, seen = row, set()
    while at and at.get("id") not in seen:
        seen.add(at.get("id"))
        root = at.get("git_repo_root") or at.get("cwd")
        if root and str(root).startswith("/"):
            path = posixpath.normpath(str(root))
            kind = "repository" if at.get("git_repo_root") else "folder"
            # A recorded cwd below a canonical project has the project's identity.
            parts = path.split("/")
            if kind == "folder" and "Projects" in parts:
                index = parts.index("Projects")
                if index + 1 < len(parts):
                    path = "/".join(parts[:index + 2])
                    kind = "project folder"
            # Only collapse folders under a root the caller explicitly identified.
            if kind == "folder":
                for box in box_roots:
                    if path == box or path.startswith(box + "/"):
                        path, kind = box, "box"
                        break
            return {"key": path, "name": posixpath.basename(path) or path, "path": path, "basis": kind}
        at = by_id.get(at.get("parent_session_id"))
    return {"key": "unattributed", "name": "Unattributed", "path": None, "basis": "no recorded folder"}


def compression_roots(sessions, read_chain):
    roots = {}
    for row in sorted(sessions, key=lambda r: number(r.get("started_at"))):
        sid = row["id"]
        if sid in roots:
            continue
        chain = read_chain(sid) if row.get("end_reason") == "compression" else [sid]
        for segment in chain:
            roots[segment] = sid
    return roots


def project_rows(profile, sessions, models, roots=None, *, box_roots=()):
    by_id = {r["id"]: r for r in sessions}
    roots = roots or {}
    per_session = defaultdict(list)
    for row in models:
        if row.get("session_id") in by_id:
            per_session[row["session_id"]].append(row)
    result = []
    for sid, row in by_id.items():
        usage = per_session.get(sid)
        basis = "per-call ledger" if usage else "legacy session total"
        if not usage:
            usage = [row]
        # Native model reader omits the task dimension. Add auxiliary rows rather
        # than treating identical model/provider keys as duplicate events.
        groups = {}
        for u in usage:
            key = (u.get("model") or row.get("model") or "Unknown model", u.get("billing_provider") or "unknown")
            entry = groups.setdefault(key, {k: 0 for k in COUNTERS})
            for k in COUNTERS:
                entry[k] += number(u.get(k))
        if not any(sum(g.values()) for g in groups.values()):
            continue
        root_id = roots.get(sid, sid)
        root = by_id.get(root_id, row)
        parent = root.get("parent_session_id")
        result.append({
            "id": f"{profile}:{sid}", "session": sid, "profile": profile,
            "conversation": f"{profile}:{root_id}",
            "source": row.get("source") or "unknown", "child": bool(parent) and not bool(root.get("_branched_from")),
            "started_at": number(row.get("started_at")) * 1000,
            "last_active": number(row.get("last_active") or row.get("last_activity_at") or row.get("ended_at") or row.get("started_at")) * 1000,
            "project": project_for(row, by_id, box_roots), "accounting": basis,
            "models": [{"model": key[0], "provider": key[1], **counts} for key, counts in sorted(groups.items())],
        })
    return result
