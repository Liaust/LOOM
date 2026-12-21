"""Focused real-socket check using the installed native Hermes publisher."""
import asyncio
import inspect
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

try:
    from websockets.asyncio.server import serve
    from websockets.asyncio.client import connect
    from websockets.exceptions import ConnectionClosed
    from tui_gateway.event_publisher import WsPublisherTransport
except ImportError:
    serve = None

from herdr_publisher import MetadataPublisher
from herdr_status import Reports, authorized


@unittest.skipIf(serve is None, "run with Main's native Hermes interpreter")
class TransportTests(unittest.IsolatedAsyncioTestCase):
    async def test_large_resume_and_reconnect_replay_with_native_publisher(self):
        frames, connections, reports_sent = [], [], []
        reports = Reports(lambda *a, **k: reports_sent.append((a, k)))
        ready = asyncio.Event()
        active = False

        async def receive(ws):
            nonlocal active
            if not authorized(ws.request.path, "/owned-check", active):
                await ws.close(code=1008)
                return
            active = True
            connections.append(ws)
            try:
                async for raw in ws:
                    frames.append(json.loads(raw))
                    self.assertLess(len(raw), 4096)
                    self.assertNotIn("PRIVATE", raw)
                    self.assertNotIn("session_id", frames[-1]["params"])
                    reports.apply(frames[-1])
                    ready.set()
            except ConnectionClosed:
                pass
            finally:
                active = False
                reports.unavailable()

        async with serve(receive, "127.0.0.1", 0, max_size=256 << 10, ping_interval=None) as server:
            url = f"ws://127.0.0.1:{server.sockets[0].getsockname()[1]}/owned-check"
            pub = MetadataPublisher(url, native_factory=WsPublisherTransport, interval=0.01, heartbeat=0.05)
            try:
                pub.write({"result": {"session_id": "resumed", "resumed": "stored", "session_key": "stored",
                                      "info": {}, "running": False,
                                      "messages": [{"text": "PRIVATE" * (4 << 20)}]}})
                await asyncio.wait_for(ready.wait(), 3)
                self.assertEqual(frames[-1]["params"]["state"], "idle")
                for path in ("/wrong-token", "/owned-check"):
                    async with connect(url.replace("/owned-check", path)) as intruder:
                        await intruder.wait_closed()
                        self.assertEqual(intruder.close_code, 1008)
                self.assertEqual(len(connections), 1)
                for i in range(8):
                    pub.write({"method": "event", "params": {"session_id": "resumed", "type": "subagent.start",
                                                              "payload": {"subagent_id": str(i)}}})
                pub.write({"id": "ask", "method": "clarify", "params": {"session_id": "resumed", "text": "PRIVATE"}})
                # Restart only this owned socket; the producer and its state survive.
                await connections[0].close(code=1012, reason="owned reconnect check")
                ready.clear()
                await asyncio.wait_for(ready.wait(), 4)
                self.assertGreaterEqual(len(connections), 2)
                self.assertEqual(frames[-1]["params"]["state"], "blocked")
                self.assertEqual(frames[-1]["params"]["kind"], "question")
                self.assertEqual(len(reports.records), 8)
                self.assertTrue(any(a[0] == "error" for a, _k in reports_sent))
            finally:
                await asyncio.to_thread(pub.close)

    def test_bootstrap_chains_runtime_and_does_not_hook_other_python_commands(self):
        bootstrap = Path(__file__).with_name("herdr_gateway_bootstrap")
        with tempfile.TemporaryDirectory() as directory:
            Path(directory, "sitecustomize.py").write_text("import builtins; builtins.HERDR_CHAIN_CHECK=True\n")
            # Preserve the exact pinned publisher, not the inherited PYTHONPATH.
            native = Path(inspect.getfile(WsPublisherTransport)).resolve().parents[1]
            env = dict(os.environ, PYTHONPATH=os.pathsep.join([str(bootstrap), directory, str(native)]),
                       LOOM_HERDR_STATUS_METADATA="1", HERMES_TUI_SIDECAR_URL="ws://127.0.0.1:1/unused")
            code = ("import builtins; from tui_gateway.event_publisher import WsPublisherTransport; "
                    "assert builtins.HERDR_CHAIN_CHECK; assert not getattr(WsPublisherTransport,'_herdr_metadata',False)")
            subprocess.run([sys.executable, "-c", code], env=env, check=True, capture_output=True, timeout=5)


if __name__ == "__main__":
    unittest.main()
