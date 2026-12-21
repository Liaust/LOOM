import json
import threading
import unittest
from unittest import mock

from herdr_publisher import MetadataPublisher, project, snapshot
from herdr_status import Reports, Status


def created(sid="before"):
    return {"result": {"session_id": sid, "stored_session_id": "stored",
                       "info": {"running": False}, "messages": []}}


def event(kind, payload=None, sid="after"):
    return {"method": "event", "params": {"type": kind, "session_id": sid, "payload": payload or {}}}


class MetadataTests(unittest.TestCase):
    def test_project_omits_resume_secrets_and_snapshot_omits_session_identity(self):
        projected = project({"result": {"session_id": "ui-private", "resumed": "PRIVATE-ID",
                                         "session_key": "PRIVATE-KEY", "info": {}, "messages": []}})
        self.assertNotIn("PRIVATE", json.dumps(projected))
        state = Status(None, None, lambda *_: None)
        state.frame(projected)
        self.assertEqual(state.session, "ui-private")
        self.assertNotIn("ui-private", json.dumps(snapshot(state)))
        self.assertIsNone(project({"method": [], "params": {"session_id": "ui"}}))
        self.assertIsNone(project(event([])))
        self.assertNotIn("PRIVATE", json.dumps(project(event("message.delta", {"name": "PRIVATE"}))))

    def test_token_burst_does_not_serialize_in_the_callers_thread(self):
        pub = MetadataPublisher("unused", native_factory=lambda _: None, interval=60)
        try:
            with mock.patch("herdr_publisher.snapshot", wraps=snapshot) as encode:
                pub.write(created("after"))
                pub.write(event("message.start"))
                for _ in range(1000):
                    pub.write(event("message.delta", {"text": "PRIVATE"}))
                encode.assert_not_called()
                self.assertEqual(pub._status.state[0], "working")
                self.assertTrue(pub._dirty)
        finally:
            pub.close()

    def test_large_resume_is_projected_before_serialization(self):
        raw = {"result": {"session_id": "after", "resumed": "stored", "session_key": "stored",
                          "running": False, "info": {"prompt": "PRIVATE"},
                          "messages": [{"text": "PRIVATE" * (4 << 20)}]}}
        small = project(raw)
        self.assertLess(len(json.dumps(small)), 256)
        self.assertNotIn("PRIVATE", json.dumps(small))
        self.assertTrue(raw["result"]["messages"])  # primary native frame was not mutated
        state = Status(None, None, lambda *_: None)
        state.frame(created())
        state.frame(small)
        self.assertEqual(state.session, "after")
        self.assertEqual(snapshot(state)["params"]["state"], "idle")

    def test_text_tools_and_human_requests_have_only_lifecycle_fields(self):
        raw = event("subagent.tool", {"subagent_id": "child", "parent_id": "parent",
                                     "tool_args": "PRIVATE", "text": "PRIVATE", "name": "read_file"})
        self.assertNotIn("PRIVATE", json.dumps(project(raw)))
        request = {"id": "approval", "method": "approval", "params": {
            "session_id": "after", "tool_name": "terminal", "command": "PRIVATE", "password": "PRIVATE"}}
        self.assertNotIn("PRIVATE", json.dumps(project(request)))
        self.assertIsNone(project({"result": {"processes": [{"command": "PRIVATE"}]}}))

    def test_snapshot_replay_preserves_blocked_parent_and_eight_children(self):
        state = Status(None, None, lambda *_: None)
        state.frame(created("after"))
        state.frame(event("message.start"))
        for i in range(8):
            state.frame(event("subagent.start", {"subagent_id": str(i)}))
        state.frame({"id": "human", "method": "clarify", "params": {"session_id": "after"}})
        sent = []
        reports = Reports(lambda *a, **k: sent.append((a, k)))
        saved = snapshot(state)
        reports.apply(saved)
        self.assertEqual(reports.child_count, 8)
        reports.unavailable()
        self.assertEqual(sent[-1][0][0], "error")
        self.assertIn("reconnecting", sent[-1][1]["msg"])
        reports.apply(saved)
        self.assertEqual(sent[-1][0][:2], ("blocked", "question"))
        self.assertEqual(len(reports.records), 8)
        # A heartbeat does not duplicate Core reports or create fake turns.
        count = len(sent)
        reports.apply(saved)
        self.assertEqual(len(sent), count)

    def test_resume_clears_previous_child_records_and_waits_for_settle(self):
        state = Status(None, None, lambda *_: None)
        state.frame(created("before"))
        state.frame(event("subagent.start", {"subagent_id": "old"}, sid="before"))
        reports = Reports(lambda *_a, **_k: None)
        reports.apply(snapshot(state))
        state.frame(project({"result": {"session_id": "after", "resumed": "stored", "session_key": "stored",
                                        "running": False, "info": {}, "messages": []}}))
        reports.apply(snapshot(state))
        self.assertFalse(reports.records)
        state.frame(event("message.start"))
        state.frame(event("message.complete", {"status": "complete", "text": "PRIVATE"}))
        self.assertEqual(snapshot(state)["params"]["state"], "working")
        state.frame(event("session.info", {"running": False}))
        self.assertEqual(snapshot(state)["params"]["state"], "done")

    def test_invalid_snapshots_cannot_inject_content(self):
        reports = Reports(lambda *_a, **_k: None)
        good = snapshot(Status(None, None, lambda *_: None))
        good["params"]["records"] = {"bad-id": {"state": "working", "title": "PRIVATE"}}
        with self.assertRaises(ValueError):
            reports.apply(good)

    def test_dead_native_publisher_is_replaced_and_latest_state_replayed(self):
        delivered = threading.Event()
        instances = []

        class Native:
            def __init__(self, _url):
                self.index = len(instances)
                self.frames = []
                instances.append(self)

            def write(self, frame):
                if self.index == 0:
                    return False
                self.frames.append(frame)
                delivered.set()
                return True

            def close(self):
                pass

        pub = MetadataPublisher("unused", native_factory=Native, interval=0.005, heartbeat=0.01)
        try:
            pub.write(created("after"))
            self.assertTrue(delivered.wait(2))
            self.assertGreaterEqual(len(instances), 2)
            self.assertEqual(instances[-1].frames[-1]["params"]["state"], "idle")
            self.assertLess(len(json.dumps(instances[-1].frames[-1])), 512)
        finally:
            pub.close()


if __name__ == "__main__":
    unittest.main()
