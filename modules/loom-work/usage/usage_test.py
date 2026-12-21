import json
import subprocess
import unittest
from unittest.mock import patch

import usage


def report():
    totals = dict(input=11, output=7, cacheRead=3, cacheWrite=0, totalTokens=21)
    return {
        "startDate": "2026-01-01",
        "endDate": "2026-01-07",
        "sessions": [{"key": "agent:main:private-session", "label": "Private chat title"}],
        "totals": {**totals, "cost": 0.1},
        "aggregates": {
            "sessionCount": 3,
            "messages": dict(user=2, assistant=2, toolCalls=1, errors=0),
            "byAgent": [{"agentId": "main", "totals": totals}],
            "byModel": [{"model": "gpt-fixture", "totals": totals}],
            "daily": [{"date": "2026-01-02", "tokens": 21, "messages": 4, "toolCalls": 1}],
        },
    }


class UsageTest(unittest.TestCase):
    def test_native_gateway_owns_enrollment_and_report(self):
        response = report()
        with patch.object(usage.subprocess, "run", return_value=subprocess.CompletedProcess(
            [], 0, stdout=json.dumps(response),
        )) as run:
            self.assertEqual(usage.request("7d"), response)
            with self.assertRaises(ValueError):
                usage.request("all")
        (argv,), options = run.call_args
        self.assertEqual(argv[:4], ["openclaw", "gateway", "call", "sessions.usage"])
        self.assertEqual(json.loads(argv[-1]), {
            "agentScope": "all", "range": "7d", "limit": 1000, "includeContextWeight": False,
        })
        self.assertEqual(options["stderr"], subprocess.DEVNULL)
        self.assertIs(options["check"], True)

    def test_projection_only_exports_safe_aggregates(self):
        response = report()
        models = response["aggregates"]["byModel"]
        models.append({"model": "/home/person/models/private", "totals": {"totalTokens": 2}})
        result = usage.summary(response, "7d")
        self.assertEqual(result["sessions"], 3)
        self.assertFalse(result["refreshing"])
        self.assertEqual(result["models"], [{"name": "gpt-fixture", "tokens": 21},
                                             {"name": "Unknown model", "tokens": 2}])
        self.assertNotIn("cost", result["totals"])
        encoded = json.dumps(result)
        for value in ("private-session", "Private chat title", "/home/person"):
            self.assertNotIn(value, encoded)

    def test_empty_and_partial_reports_preserve_their_state(self):
        response = report()
        response["sessions"] = []
        response["aggregates"].update(sessionCount=0, daily=[], byAgent=[], byModel=[])
        response["aggregates"]["messages"] = dict(user=0, assistant=0, toolCalls=0, errors=0)
        response["totals"] = dict(input=0, output=0, cacheRead=0, cacheWrite=0, totalTokens=0)
        self.assertEqual(usage.summary(response, "7d")["sessions"], 0)
        self.assertFalse(usage.summary(response, "7d")["refreshing"])
        response["partial"] = {"reason": "summarizing", "message": "Discard upstream diagnostic"}
        result = usage.summary(response, "7d")
        self.assertTrue(result["refreshing"])
        self.assertNotIn("Discard upstream diagnostic", json.dumps(result))

    def test_malformed_dates_and_counters_are_rejected(self):
        response = report()
        response["endDate"] = "2026-01-08"
        with self.assertRaises(ValueError):
            usage.summary(response, "7d")
        response["endDate"] = "2026-01-07"
        response["totals"]["input"] = -1
        with self.assertRaises(ValueError):
            usage.summary(response, "7d")
