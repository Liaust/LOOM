from copy import deepcopy
import json
from pathlib import Path
import shutil
import subprocess
import unittest


@unittest.skipUnless(shutil.which("jq"), "jq is required for the gateway config migration")
class GatewayMigration(unittest.TestCase):
    def migrate(self, config):
        migration = Path(__file__).with_name("migrate-gateway.jq")
        result = subprocess.run(
            ["jq", "-e", "-f", str(migration)], input=json.dumps(config),
            capture_output=True, text=True, check=True,
        )
        return json.loads(result.stdout)

    def test_known_prior_policy_matches_native_seed(self):
        seed = json.loads(Path(__file__).with_name("gateway.json").read_text())
        prior = deepcopy(seed)
        del prior["skills"]
        del prior["secrets"]
        del prior["gateway"]["auth"]["token"]
        prior["plugins"]["allow"].append("loom-resources")
        prior["plugins"]["load"]["paths"].insert(0, "/etc/loom-herdr/resources")
        prior["plugins"]["entries"]["loom-resources"] = {"enabled": True}
        prior["tools"]["allow"] = [
            "read", "write", "edit", "session_status", "get_goal", "create_goal",
            "update_goal", "web_search", "web_fetch", "loom_project", "loom_skills",
        ]
        prior["tools"]["deny"] = ["apply_patch"]
        prior["tools"]["fs"] = {"workspaceOnly": True}
        self.assertEqual(self.migrate(prior), seed)
        self.assertEqual(self.migrate(seed), seed)

    def test_live_native_preset_preserves_paused_jobs_and_custom_confinement(self):
        seed = json.loads(Path(__file__).with_name("gateway.json").read_text())
        prior = deepcopy(seed)
        prior["cron"] = {"enabled": False, "skipMissedJobs": True}
        prior["tools"]["allow"] = [
            "read", "write", "edit", "session_status", "get_goal", "create_goal",
            "update_goal", "web_search", "web_fetch", "exec",
        ]
        prior["tools"]["deny"] = ["apply_patch"]
        prior["tools"]["fs"] = {"workspaceOnly": True}
        expected = deepcopy(seed)
        expected["cron"] = prior["cron"]
        expected["tools"]["fs"] = prior["tools"]["fs"]
        self.assertEqual(self.migrate(prior), expected)
        self.assertEqual(self.migrate(expected), expected)

    def test_native_gateway_binding_preserves_explicit_credentials(self):
        auth = {"mode": "token", "token": {"source": "env", "provider": "default", "id": "FIXTURE_TOKEN"}}
        self.assertEqual(self.migrate({"gateway": {"auth": auth}})["gateway"]["auth"], auth)
        with self.assertRaises(subprocess.CalledProcessError):
            self.migrate({
                "gateway": {"auth": {"mode": "token"}},
                "secrets": {"providers": {"personal-gateway": {"source": "env"}}},
            })

    def test_custom_permissions_and_settings_survive(self):
        prior = {
            "agents": {"list": [{"id": "reader", "workspace": "/fixture/project"}]},
            "auth": {"order": {"openai": ["openai:fixture"]}},
            "plugins": {
                "allow": ["fixture", "loom-resources"],
                "load": {"paths": ["/fixture/plugins", "/etc/loom-herdr/resources"]},
                "entries": {"fixture": {"enabled": True}, "loom-resources": {"enabled": True}},
            },
            "tools": {
                "allow": ["read", "loom_skills"],
                "deny": ["exec"],
                "fs": {"workspaceOnly": True},
            },
            "skills": {"load": {"extraDirs": ["/fixture/skills"]}},
        }
        migrated = self.migrate(prior)
        self.assertEqual(migrated["agents"], prior["agents"])
        self.assertEqual(migrated["auth"], prior["auth"])
        self.assertEqual(migrated["plugins"], {
            "allow": ["fixture"],
            "load": {"paths": ["/fixture/plugins"]},
            "entries": {"fixture": {"enabled": True}},
        })
        self.assertEqual(migrated["tools"], {
            "allow": ["read"], "deny": ["exec"], "fs": {"workspaceOnly": True},
        })
        self.assertEqual(migrated["skills"]["load"]["extraDirs"], [
            "/fixture/skills", "/etc/loom-herdr/skills",
        ])
        self.assertEqual(self.migrate(migrated), migrated)


class GatewaySeed(unittest.TestCase):
    def test_channel_free_and_no_model_fallback(self):
        obj = json.loads(Path(__file__).with_name("gateway.json").read_text())
        self.assertEqual(obj["gateway"]["bind"], "loopback")
        # Without the current config marker, agents.create expands plugins.allow on first write.
        self.assertIs(obj["meta"]["migrations"]["skillWorkshopPlugin"], True)
        self.assertEqual(obj["plugins"]["allow"], ["openai", "parallel"])
        self.assertEqual(set(obj["plugins"]["entries"]), set(obj["plugins"]["allow"]))
        self.assertEqual(obj["plugins"]["load"]["paths"], ["/etc/loom-herdr/parallel"])
        self.assertNotIn("allow", obj["tools"])
        self.assertNotIn("deny", obj["tools"])
        self.assertNotIn("cron", obj)
        self.assertFalse(obj["browser"]["enabled"])
        self.assertFalse(obj["tools"]["elevated"]["enabled"])
        self.assertEqual(obj["gateway"]["auth"]["token"], {
            "source": "file", "provider": "personal-gateway", "id": "value",
        })
        self.assertEqual(obj["secrets"]["providers"]["personal-gateway"]["mode"], "singleValue")
        self.assertEqual(obj["tools"]["web"]["search"]["provider"], "parallel-free")
        self.assertEqual(obj["agents"]["defaults"]["model"], {
            "primary": "openai/gpt-6-astra", "fallbacks": [],
        })
        self.assertEqual(obj["auth"]["order"], {"openai": ["openai:loom"]})
        self.assertNotIn("channels", obj)
        self.assertFalse(obj["tools"].get("fs", {}).get("workspaceOnly"))
        self.assertIn("/etc/loom-herdr/skills", obj["skills"]["load"]["extraDirs"])


if __name__ == "__main__":
    unittest.main()
