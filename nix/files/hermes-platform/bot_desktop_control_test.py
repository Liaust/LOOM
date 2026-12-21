"""Exercise the patched Hermes lease and dispatch with synthetic homes and mocked devices.

Set HERMES_SOURCE to the unmodified flake input. Run with Hermes' Python dependencies
available and with nix and patch on PATH. This test never fetches or starts Hermes.
"""

import asyncio
from contextlib import ExitStack, contextmanager
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import AsyncMock, Mock, patch


REPO = Path(__file__).resolve().parents[3]
PACKAGES = REPO / "nix/packages"
PLATFORM = Path(__file__).resolve().parent


@contextmanager
def patched_source():
    source_setting = os.environ.get("HERMES_SOURCE")
    if not source_setting or not Path(source_setting).is_dir():
        raise SystemExit("HERMES_SOURCE must point to the exact unmodified Hermes flake input")
    source = Path(source_setting).resolve()
    locked = json.loads((REPO / "flake.lock").read_text())["nodes"]["hermes-runtime-upstream"]["locked"]
    nix = os.environ.get("NIX_BIN") or "nix"
    actual = subprocess.check_output([nix, "--extra-experimental-features", "nix-command", "hash", "path", source],
                                     text=True).strip()
    if actual != locked["narHash"]:
        raise SystemExit(f"HERMES_SOURCE does not match the pinned Hermes revision {locked['rev']}")

    recipe = (PACKAGES / "hermes-native-agent.nix").read_text().split("patches = [", 1)[1].split("];", 1)[0]
    patches = [PACKAGES / name for name in re.findall(r"\./([^\s]+\.patch)", recipe)]
    names = [entry.name for entry in patches]
    control_index = names.index("hermes-bot-desktop-control.patch")
    assert names[control_index - 2:control_index] == ["hermes-bot-browser-lifetime.patch", "hermes-bot-browser-desktop.patch"]
    # Apply every recipe hunk affecting this fixture's Python modules or the existing desktop tests.
    # Other package inputs are outside this source-only fixture.
    patched_paths = {"tools/bot_desktop/browser.py", "tools/bot_desktop/launcher.sh", "hermes_constants.py",
                     "tools/computer_use/cua_backend.py", "tools/computer_use/cua_backend_capture.py",
                     "tools/computer_use/cua_backend_input.py", "tools/computer_use/schema.py"}
    patched_paths.update(re.findall(r"(?m)^--- a/(\S+)$", patches[control_index].read_text()))
    with tempfile.TemporaryDirectory(prefix="hermes-desktop-control-") as temp:
        root = Path(temp) / "source"

        def copy_patched_or_link(src, dst):
            if Path(src).relative_to(source).as_posix() in patched_paths:
                shutil.copyfile(src, dst)
            else:
                os.symlink(src, dst)

        shutil.copytree(source, root, symlinks=True, copy_function=copy_patched_or_link)
        for directory, _, _ in os.walk(root):
            path = Path(directory)
            path.chmod(stat.S_IMODE(path.stat().st_mode) | stat.S_IWUSR)
        for entry in patches:
            sections = re.split(r"(?m)(?=^(?:diff --git |--- a/))", entry.read_text())
            applicable = []
            for section in sections:
                header = re.match(r"^--- a/(\S+)\n", section)
                if header and header[1] in patched_paths:
                    applicable.append(section)
            if applicable:
                subprocess.run([os.environ.get("PATCH_BIN") or "patch", "-f", "-F", "0", "-p1"],
                               cwd=root, input="".join(applicable), text=True, check=True, capture_output=False)
        shared_helper = root / "tools/bot_desktop/shared_browser.py"
        if shared_helper.is_symlink():
            shared_helper.unlink()
        shutil.copyfile(PLATFORM / shared_helper.name, shared_helper)
        yield root


class DesktopControlTests(unittest.TestCase):
    def enter(self, context):
        return self.enterContext(context)

    def setUp(self):
        self.home = Path(self.enter(tempfile.TemporaryDirectory()))
        self.enter(patch.dict(os.environ, {"HOME": str(self.home), "HERMES_HOME": str(self.home)}))
        self.reset_scope = reset_hermes_home_override
        self.addCleanup(self.reset_scope, set_hermes_home_override(self.home))
        self.enter(patch.object(runtime, "ensure_started_for_tool"))
        self.enter(patch.object(runtime, "published_env", return_value={"DISPLAY": ":88", "XAUTHORITY": "synthetic"}))
        self.enter(patch.object(cu, "_request_approval", return_value=None))
        self.device = cu._NoopBackend()
        self.enter(patch.object(cu, "_backend_for_call", side_effect=self.backend))
        self.local = {"session_name": "fixture", "features": {"local": True}}
        self.sessions = self.enter(patch.dict(browser_tool._active_sessions, {"fixture": self.local}, clear=True))
        self.enter(patch.object(bs, "_browser_command_preflight", return_value={"browser_cmd": "synthetic"}))
        self.enter(patch.object(bs, "_get_session_info", side_effect=self.sessions.__getitem__))
        self.enter(patch.object(bs._cloud, "_get_browser_engine", return_value="auto"))
        self.enter(patch.object(bs._cloud, "_is_headed_mode", return_value=False))
        self.enter(patch.object(bs._cdp, "_ensure_cdp_supervisor"))
        self.enter(patch.object(bs._lp, "_lightpanda_fallback_reason", return_value=None))
        self.enter(patch.object(browser, "running_instance_cdp_port", return_value=None))
        self.enter(patch.object(bs, "_prepare_session_socket_dir", return_value=str(self.home)))
        self.enter(patch.object(bs, "_agent_browser_command_env", return_value={}))
        self.enter(patch.object(bs, "_apply_chromium_sandbox_args"))
        self.enter(patch.object(bs, "_sandbox_wrap", side_effect=lambda argv, env, _: (argv, env)))
        self.dispatch = self.enter(patch.object(bs, "_popen_agent_browser", side_effect=self.fake_browser))

    @contextmanager
    def backend(self, _):
        yield self.device

    def fake_browser(self, argv, env, root, command, stdin):
        self.output(root, command, '{"success": true, "data": {"snapshot": "frame"}}')
        return Mock(returncode=0)

    def output(self, root, command, stdout):
        (Path(root) / f"_stdout_{command}").write_text(stdout)
        (Path(root) / f"_stderr_{command}").write_text("")

    def cycle(self):
        lease.acquire("viewer")
        lease.release("viewer")

    def write_lease(self, raw):
        path = self.home / "bot-desktop/lease.json"
        path.parent.mkdir(exist_ok=True)
        path.write_bytes(raw if isinstance(raw, bytes) else raw.encode())

    def action(self, action="click", **args):
        return json.loads(cu.handle_computer_use({"action": action, **args}))

    def browser_command(self, command="click", *args):
        return bs._run_browser_command("fixture", command, list(args), timeout=1)

    def refused(self, result):
        self.assertEqual("human_has_control", result.get("code"), result)
        self.assertNotIn("frame", json.dumps(result))

    def test_fresh_agent_and_legacy_agent_records(self):
        self.assertTrue(self.action()["ok"])
        self.assertTrue(self.browser_command()["success"])
        self.assertFalse((self.home / "bot-desktop/lease.json").exists())
        self.write_lease('{"holder":"agent","extra":"legacy"}')
        self.assertTrue(self.action()["ok"])
        self.assertTrue(self.browser_command()["success"])

    def test_invalid_leases_refuse_both_tools_before_a_device_call(self):
        for raw in ('{', b'\xff', '{"holder":"agent","epoch":false}', '{"holder":"agent","epoch":null}',
                    '{"holder":"agent","epoch":-1}', '{"holder":"agent","epoch":"0"}',
                    '{"holder":"agent","viewer_id":"human"}', '{"holder":"agent","since":NaN}'):
            with self.subTest(raw=raw):
                self.write_lease(raw)
                self.refused(self.action())
                self.refused(self.browser_command())
        self.dispatch.assert_not_called()
        self.assertEqual([], self.device.calls)

    def test_control_change_during_computer_approval_and_backend_wait(self):
        cu._request_approval.side_effect = lambda *args: self.cycle()
        self.refused(self.action())
        cu._request_approval.side_effect = None

        @contextmanager
        def waited(_):
            self.cycle()
            yield self.device

        cu._backend_for_call.side_effect = waited
        self.refused(self.action())
        self.assertEqual([], self.device.calls)

    def test_corrupt_same_epoch_capture_never_reaches_frame_processing(self):
        def capture(**_):
            self.write_lease('{')
            self.assertEqual(0, lease.get().epoch)
            return object()

        with patch.object(self.device, "capture", side_effect=capture), patch.object(cu, "_capture_response") as publish:
            self.refused(self.action("capture"))
            publish.assert_not_called()

    def test_interrupted_input_does_not_repeat_or_start_followup_capture(self):
        def click(**_):
            self.cycle()
            return cu.ActionResult(ok=True, action="click")

        with patch.object(self.device, "click", side_effect=click) as input_call, \
                patch.object(self.device, "capture") as followup:
            result = self.action(capture_after=True)
            self.refused(result)
            self.assertIn("verify any already issued effect", result["error"])
            input_call.assert_called_once()
            followup.assert_not_called()

    def test_profile_binding_and_sticky_refusal(self):
        other = self.home / "other"
        lease.acquire("current-viewer", profile_key=str(other))
        self.assertTrue(self.action()["ok"])
        self.assertTrue(self.browser_command()["success"])
        with self.assertRaises(lease.HumanHasControl), lease.agent_call() as admitted:
            token = set_hermes_home_override(other)
            try:
                with self.assertRaises(lease.HumanHasControl):
                    admitted.check()
            finally:
                self.reset_scope(token)
            # Once lost, the admission stays lost, even if the scope returns.
            with self.assertRaises(lease.HumanHasControl):
                admitted.check()

    def test_native_hand_back_remains_viewer_scoped(self):
        lease.acquire("old-viewer")
        lease.acquire("current-viewer")
        self.assertEqual(lease.HUMAN, lease.release("old-viewer").holder)
        self.assertEqual(lease.HUMAN, lease.release(unless_human=True).holder)
        self.refused(self.action())
        self.refused(self.browser_command())
        released = lease.release("current-viewer")
        self.assertEqual(lease.AGENT, released.holder)
        self.assertEqual(released.epoch, lease.release("current-viewer").epoch)
        self.assertTrue(self.action()["ok"])

    def test_cold_browser_preflight_does_not_renew_admission(self):
        runtime.published_env.return_value = {}
        bs._browser_command_preflight.side_effect = lambda: (self.cycle() or {"browser_cmd": "synthetic"})
        self.refused(self.browser_command())
        self.dispatch.assert_not_called()

    def test_delayed_browser_target_rebind_never_spawns(self):
        def delayed(argv, env, _):
            runtime.published_env.return_value = {"DISPLAY": ":89", "XAUTHORITY": "synthetic"}
            return argv, env

        bs._sandbox_wrap.side_effect = delayed
        self.refused(self.browser_command())
        self.dispatch.assert_not_called()

    def test_shared_port_replaced_during_dispatch_preparation(self):
        browser.running_instance_cdp_port.side_effect = [19100, 19101]
        self.refused(self.browser_command())
        self.dispatch.assert_not_called()

    def test_browser_completion_after_takeover_discards_output_without_replay(self):
        def process(*args):
            child = self.fake_browser(*args)
            child.wait.side_effect = lambda **_: self.cycle()
            return child

        self.dispatch.side_effect = process
        self.refused(self.browser_command("screenshot"))
        self.dispatch.assert_called_once()
        self.assertFalse((self.home / "_stdout_screenshot").exists())
        self.assertFalse((self.home / "_stderr_screenshot").exists())

    def test_browser_exception_after_takeover_does_not_expose_exception_data(self):
        def process(*_):
            self.cycle()
            raise RuntimeError("private frame")

        self.dispatch.side_effect = process
        self.refused(self.browser_command("screenshot"))
        self.dispatch.assert_called_once()

    def test_lost_shared_browser_response_requires_observation_before_repeat(self):
        def process(*args):
            self.output(args[2], args[3], "")
            return Mock(returncode=101)

        self.dispatch.side_effect = process
        with patch.object(bs, "_recycle_local_session") as recycle:
            result = self.browser_command()
            self.assertEqual("browser_outcome_unknown", result["code"])
            self.assertIn("verify", result["error"])
            self.dispatch.assert_called_once()
            recycle.assert_not_called()

    def test_missing_shared_browser_output_after_dispatch_is_uncertain(self):
        self.dispatch.side_effect = lambda *_: Mock(returncode=0)
        result = self.browser_command()
        self.assertEqual("browser_outcome_unknown", result["code"])
        self.dispatch.assert_called_once()

    def test_distinct_external_browser_runs_during_local_takeover(self):
        self.sessions["fixture"] = {"session_name": "remote", "features": {"cdp_override": True},
                                    "cdp_url": "ws://browser.invalid/devtools"}
        lease.acquire("viewer")
        self.assertTrue(self.browser_command()["success"])
        self.assertIn(self.sessions["fixture"]["cdp_url"], self.dispatch.call_args.args[0])

    def test_cold_remote_route_hint_does_not_discover_cdp_twice(self):
        self.sessions.clear()
        with patch.object(bs._cdp, "_get_cdp_override_raw", return_value="http://browser.invalid"), \
                patch.object(bs._cdp, "_resolve_cdp_override") as discover:
            self.assertFalse(bs._browser_route_hint("new")["features"]["local"])
            discover.assert_not_called()

    def test_shared_browser_launch_lock_wait_does_not_start_a_browser(self):
        def lock_then_hand_back(*_):
            self.cycle()

        with patch.object(browser, "control_mode", return_value="shared"), \
                patch.object(runtime, "state_dir", return_value=self.home), \
                patch.object(shared_browser, "fcntl", Mock(flock=lock_then_hand_back)), \
                patch.object(shared_browser.subprocess, "Popen") as launch:
            with self.assertRaises(lease.HumanHasControl), lease.agent_call():
                shared_browser.ensure_started(exclude_session="fixture", env={}, check_lease=lease.check_active)
            launch.assert_not_called()

    def test_driver_reconnect_cannot_deliver_under_a_new_lease(self):
        driver = transport._CuaDriverSession(Mock())
        driver._started = False
        with patch.object(driver, "_recreate_session", side_effect=lambda *a, **k: self.cycle()), \
                patch.object(driver, "_call_tool_async") as call:
            with self.assertRaises(lease.HumanHasControl), lease.agent_call():
                driver.call_tool("click", {})
            call.assert_not_called()
            driver._bridge.run.assert_not_called()

    def test_unknown_driver_effect_is_not_replayed(self):
        driver = transport._CuaDriverSession(Mock())
        driver._started = True

        def lost_reply(coro, **_):
            coro.close()
            raise BrokenPipeError("reply lost")

        driver._bridge.run.side_effect = lost_reply
        with patch.object(driver, "_recreate_session"), lease.agent_call():
            result = driver.call_tool("click", {})
            self.assertEqual("transport_outcome_unknown", result["structuredContent"]["code"])
        driver._bridge.run.assert_called_once()

    def test_cdp_loop_rechecks_before_sending(self):
        client = supervisor.CDPSupervisor("fixture", "ws://browser.invalid")
        client._ws = Mock(send=AsyncMock())
        with self.assertRaises(lease.HumanHasControl), lease.agent_call():
            self.cycle()
            asyncio.run(client._cdp("Runtime.evaluate", {"expression": "false"}))
        client._ws.send.assert_not_called()
        self.assertEqual({}, client._pending_calls)

    def test_browser_exec_rechecks_after_routing_and_suppresses_capture(self):
        def route(env, *args, **kwargs):
            env[bu._BOT_DESKTOP_BROWSER_SENTINEL] = "1"
            self.cycle()

        with patch.object(bu, "_route_backend", side_effect=route), \
                patch.object(bu, "_find_cli", return_value=["synthetic"]), \
                patch.object(bu, "_base_subprocess_env", return_value={}), \
                patch.object(bu, "_workspace_dir", return_value=None), \
                patch.object(bu, "_read_browser_cfg", return_value={}), \
                patch.object(bu, "_run_cli_killing_process_group") as spawn, \
                patch.object(bu, "_find_screenshot") as capture:
            self.refused(json.loads(bu.browser_exec("print(1)")))
            spawn.assert_not_called()
            capture.assert_not_called()


if __name__ == "__main__":
    with patched_source() as source, tempfile.TemporaryDirectory(prefix="hermes-desktop-home-") as home, ExitStack() as stack:
        stack.enter_context(patch.dict(os.environ, {"HOME": home, "HERMES_HOME": home}))
        sys.path.insert(0, str(source))
        from hermes_constants import reset_hermes_home_override, set_hermes_home_override
        from tools import browser_supervisor as supervisor, browser_tool, browser_tool_session as bs, browser_use_cli as bu
        from tools.bot_desktop import browser, lease, runtime, shared_browser
        from tools.computer_use import cua_backend_session as transport, tool as cu

        unittest.main(verbosity=2)
