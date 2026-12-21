import importlib.util
import json
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("herdr_usage", Path(__file__).with_name("herdr_usage.py"))
usage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(usage)


class AccountingTests(unittest.TestCase):
    def test_per_call_ledger_wins_and_auxiliary_is_added_once(self):
        row = dict(id="one", model="old", input_tokens=999, output_tokens=999, started_at=100,
                   cwd="/fixture/boxes/company/notes", preview="PRIVATE", title="PRIVATE")
        models = [dict(session_id="one", model="new", input_tokens=10, output_tokens=2),
                  dict(session_id="one", model="new", input_tokens=4, output_tokens=1)]
        actual = usage.project_rows("work", [row], models, box_roots=("/fixture/boxes/company",))
        self.assertEqual(actual[0]["models"][0]["input_tokens"], 14)
        self.assertEqual(actual[0]["models"][0]["output_tokens"], 3)
        self.assertNotIn("PRIVATE", json.dumps(actual))
        self.assertEqual(actual[0]["accounting"], "per-call ledger")
        self.assertEqual(actual[0]["project"]["key"], "/fixture/boxes/company")

    def test_group_only_an_explicit_root_with_a_matching_component(self):
        row = dict(id="x", cwd="/fixture/boxes/company-other/notes", input_tokens=1)
        self.assertEqual(usage.project_for(row, {}, ("/fixture/boxes/company",))["key"], row["cwd"])
        row["cwd"] = "/fixture/boxes/company/notes"
        self.assertEqual(usage.project_for(row, {})["key"], row["cwd"])

    def test_parent_project_and_legacy_coverage(self):
        parent = dict(id="p", cwd="/fixture/personal/Projects/Example/src")
        child = dict(id="c", parent_session_id="p", input_tokens=15)
        actual = usage.project_rows("default", [parent, child], [])[0]
        self.assertEqual(actual["project"]["key"], "/fixture/personal/Projects/Example")
        self.assertEqual(actual["accounting"], "legacy session total")
        self.assertTrue(actual["child"])

    def test_no_project_guessing_and_cycle_safe(self):
        row = dict(id="c", parent_session_id="c", input_tokens=3)
        actual = usage.project_rows("work", [row], [])[0]
        self.assertEqual(actual["project"]["key"], "unattributed")

    def test_profile_isolation_and_repository_boundary(self):
        rows = [dict(id="same", input_tokens=5, cwd="/fixture/boxes/company-other",
                     git_repo_root="/fixture/boxes/company-other/repo")]
        a = usage.project_rows("a", rows, [])[0]
        b = usage.project_rows("b", rows, [])[0]
        self.assertNotEqual(a["id"], b["id"])
        self.assertEqual(a["project"]["key"], rows[0]["git_repo_root"])

    def test_invalid_counters_are_not_accounting(self):
        for value in (None, float("nan"), float("inf"), -1, "garbage"):
            self.assertEqual(usage.number(value), 0)

    def test_compression_continues_one_conversation_and_is_not_a_child(self):
        rows = [dict(id="a",started_at=1,end_reason="compression",input_tokens=5),
                dict(id="b",started_at=2,parent_session_id="a",input_tokens=7)]
        roots = usage.compression_roots(rows, lambda sid: ["a", "b"])
        projected = usage.project_rows("default",rows,[],roots)
        self.assertEqual({r["conversation"] for r in projected},{"default:a"})
        self.assertFalse(any(r["child"] for r in projected))


if __name__ == "__main__":
    unittest.main()
