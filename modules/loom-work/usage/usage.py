"""Read the existing private OpenClaw gateway's usage; export counters only."""

import json
import re
import subprocess
import sys
from datetime import date

RANGES = ("7d", "30d", "90d")
LIMIT = 1000


def request(period):
    if period not in RANGES:
        raise ValueError("Invalid period")
    params = {
        "agentScope": "all", "range": period, "limit": LIMIT, "includeContextWeight": False,
    }
    # Keep the native reply and any CLI diagnostics on Main. The mod gets aggregates only.
    response = subprocess.run(
        ["openclaw", "gateway", "call", "sessions.usage", "--expect-url", "ws://127.0.0.1:18891",
         "--json", "--timeout", "40000", "--params", json.dumps(params)],
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        check=True, timeout=45,
    )
    return json.loads(response.stdout)


def counter(value):
    if type(value) is not int or not 0 <= value < 2**53:
        raise ValueError("Invalid usage counter")
    return value


def counters(record, *keys):
    return {key: counter(record[key]) for key in keys}


def report_date(value):
    day = date.fromisoformat(value)
    if day.isoformat() != value:
        raise ValueError("Invalid report date")
    return day


def breakdown(rows, field, pattern, unknown):
    tokens = {}
    for row in rows:
        value = row.get(field)
        label = value if isinstance(value, str) and re.fullmatch(pattern, value) else unknown
        tokens[label] = tokens.get(label, 0) + counter(row["totals"]["totalTokens"])
    return [{"name": label, "tokens": counter(total)} for label, total in tokens.items()]


def summary(report, period):
    agg = report["aggregates"]
    cache = report.get("cacheStatus")
    start, end = report_date(report["startDate"]), report_date(report["endDate"])
    if not 0 <= (end - start).days < int(period[:-1]):
        raise ValueError("Invalid report range")
    sessions = report["sessions"]
    if not isinstance(sessions, list):
        raise ValueError("Missing session rows")
    return {
        "from": start.isoformat(), "through": end.isoformat(),
        "sessions": counter(agg["sessionCount"]),
        "refreshing": bool(report.get("partial") or
                           (cache and (cache.get("status") != "fresh" or cache.get("pendingFiles")))),
        "totals": counters(report["totals"], "input", "output", "cacheRead", "cacheWrite", "totalTokens"),
        "messages": counters(agg["messages"], "user", "assistant", "toolCalls", "errors"),
        "agents": breakdown(agg["byAgent"], "agentId", r"[a-z0-9][a-z0-9_-]{0,63}", "Unknown agent"),
        "models": breakdown(agg["byModel"], "model", r"[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}", "Unknown model"),
        "daily": [{"date": report_date(row["date"]).isoformat(), **counters(row, "tokens", "messages", "toolCalls")}
                  for row in agg["daily"]],
    }


if __name__ == "__main__":
    try:
        period = sys.argv[1]
        print(json.dumps(summary(request(period), period)))
    except FileNotFoundError:
        sys.exit(127)
    except Exception:
        sys.exit("OpenClaw usage is unavailable.")
