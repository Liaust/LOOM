import json
import os
import unittest
from types import SimpleNamespace

import box_tools


class BoxToolsTest(unittest.TestCase):
    def setUp(self):
        self.native = dict(basecamp="/native/basecamp", gh="/native/gh")
        self.context = dict(box_key="company", box_id="box_company", policy_status="available")
        self.bindings = dict(company=dict(HOME="/company/home"))
        env = {key: "/company/" + key.lower() for key in (
            "HOME", "PATH", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME",
            "GH_CONFIG_DIR", "GIT_CONFIG_GLOBAL", "GIT_SSH_COMMAND")}
        env.update(HOME="/company/home", LOOM_BOX_ID="box_company", LOOM_BOX_KEY="company", HERMES_HOME="/company/profile")
        self.tools = dict(environment=env, commands=self.native,
                          basecamp=None, github=dict(host="github.com", login="company", id=12))

    def test_personal_preserves_native_arguments_and_environment(self):
        before = dict(os.environ)
        argv, env = box_tools.dispatch(dict(box_key="personal", policy_status="available"), {}, self.native, "basecamp", ["--profile", "codex", "me", "--agent"])
        self.assertEqual(argv, ["/native/basecamp", "--profile", "codex", "me", "--agent"])
        self.assertEqual(env, before)

    def test_company_shares_only_account_context_not_identity(self):
        before = dict(os.environ)
        argv, env = box_tools.dispatch(self.context, self.bindings, self.native, "gh", ["repo", "create", "org/repo"],
                                      load=lambda path: self.tools,
                                      run=lambda *a, **kw: SimpleNamespace(stdout=json.dumps(dict(login="company", id=12))))
        self.assertEqual(argv, ["/native/gh", "repo", "create", "org/repo"])
        self.assertNotIn("HERMES_HOME", env)
        self.assertNotIn("CODEX_HOME", env)
        self.assertNotIn("GH_TOKEN", env)
        self.assertEqual(env["HOME"], "/company/home")
        self.assertEqual(dict(os.environ), before)
        self.assertIn("HERMES_HOME", self.tools["environment"])

    def test_missing_or_mismatched_context_never_falls_back(self):
        with self.assertRaises(ValueError):
            box_tools.dispatch(dict(self.context, policy_status="missing"), self.bindings, self.native, "gh", ["--help"])
        with self.assertRaises(ValueError):
            box_tools.dispatch(self.context, {}, self.native, "gh", ["--help"])
        self.tools["environment"]["LOOM_BOX_ID"] = "box_personal"
        with self.assertRaises(ValueError):
            box_tools.dispatch(self.context, self.bindings, self.native, "gh", ["--help"], load=lambda p: self.tools)

    def test_explicit_context_is_passed_to_existing_resolver(self):
        calls = []
        def run(argv, **kwargs):
            calls.append(argv)
            return SimpleNamespace(stdout=json.dumps(dict(ok=True, data=self.context)))
        self.assertEqual(box_tools.resolve("/native/loom", "box_company", run), self.context)
        self.assertEqual(calls, [["/native/loom", "box", "context", "--json", "--box", "box_company"]])


if __name__ == "__main__":
    unittest.main()
