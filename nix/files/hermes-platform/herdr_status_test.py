import importlib.util
import json
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("herdr_status", Path(__file__).with_name("herdr_status.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class StatusTests(unittest.TestCase):
    def setUp(self):
        self.states = []
        self.records = []
        self.status = module.Status("loom-mina", "MINA", lambda state, kind: self.states.append((state, kind)),
                                    lambda *record: self.records.append(record))

    def created(self, sid="owned"):
        self.status.frame({"id": 1, "result": {"session_id": sid, "stored_session_id": "stored",
                                               "info": {"running": False}, "messages": []}})

    def event(self, name, payload=None, sid="owned"):
        self.status.frame({"method": "event", "params": {"type": name, "session_id": sid, "payload": payload or {}}})

    def request(self, method="clarify", key="question", **params):
        self.status.frame({"method": method, "id": key, "params": {"session_id": "owned", **params}})

    def resumed(self, sid="resumed", running=False):
        self.status.frame({"id": 2, "result": {"session_id": sid, "resumed": "stored",
            "session_key": "stored", "messages": [], "info": {"stored_session_id": "stored"},
            "running": running, "status": "streaming" if running else "idle"}})

    def test_initial_resume_binds_native_response_without_create_envelope(self):
        self.resumed(running=True)
        self.assertEqual(self.status.session, "resumed")
        self.assertEqual(self.states[-1], ("working", None))
        self.event("message.complete", {"status": "complete"}, sid="resumed")
        self.event("session.info", {"running": False}, sid="resumed")
        self.assertEqual(self.states[-1], ("done", None))

    def test_resume_rebinds_parent_and_eight_children_after_prior_done(self):
        self.created()
        self.event("message.start")
        self.event("message.complete", {"status": "complete"})
        self.event("session.info", {"running": False})
        self.resumed()
        self.event("message.start", sid="resumed")
        for i in range(8):
            self.event("subagent.start", {"subagent_id": f"child-{i}"}, sid="resumed")
        self.assertEqual(self.status.child_count, 8)
        self.event("message.complete", {"status": "complete"})  # prior UI session
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("working", None))
        self.assertEqual(self.status.child_count, 8)

    def test_generic_info_result_does_not_change_owned_session(self):
        self.created()
        self.status.frame({"result": {"session_id": "foreign", "info": {"running": True}, "messages": []}})
        self.assertEqual(self.status.session, "owned")

    def test_ready_working_question_resumption_done(self):
        self.created()
        self.event("message.start")
        self.request()
        self.event("tool.complete", {"name": "clarify"})
        self.event("message.complete", {"status": "complete", "text": "PRIVATE"})
        self.event("session.info", {"running": False})
        self.assertEqual(self.states, [("idle", None), ("working", None), ("blocked", "question"),
                                      ("working", None), ("done", None)])

    def test_permission_interrupt_error_and_disconnect(self):
        self.created()
        self.event("message.start")
        self.request("approval", tool_name="terminal")
        self.assertEqual(self.states[-1], ("blocked", "permission"))
        self.event("tool.complete", {"name": "terminal"})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("message.complete", {"status": "interrupted"})
        self.assertEqual(self.states[-1], ("idle", None))
        self.event("error", {"message": "PRIVATE"})
        self.assertEqual(self.states[-1], ("error", None))
        self.status.clear()
        self.assertEqual(self.states[-1], ("clear", None))

    def test_foreign_and_unknown_events_do_not_fabricate_status(self):
        self.event("message.start", sid="foreign")
        self.assertEqual(self.states, [])
        self.created()
        self.event("message.start", sid="foreign")
        self.event("unknown")
        self.assertEqual(self.states, [("idle", None)])
        self.event("message.complete", {"text": "no proven outcome"})
        self.assertEqual(self.states[-1], ("clear", None))

    def test_late_events_do_not_reopen_completed_turn(self):
        self.created()
        self.event("message.start")
        self.event("message.complete", {"status": "complete"})
        self.event("session.info", {"running": False})
        self.event("request.cancel", {"id": "unknown"})
        self.event("tool.complete", {"name": "terminal"})
        self.event("message.delta", {"text": "late"})
        self.assertEqual(self.states[-1], ("done", None))

    def test_parallel_tool_does_not_hide_unanswered_question(self):
        self.created()
        self.event("message.start")
        self.request()
        self.event("tool.start", {"name": "terminal"})
        self.event("tool.complete", {"name": "terminal"})
        self.event("tool.complete")
        self.assertEqual(self.states[-1], ("blocked", "question"))
        self.event("request.cancel", {"id": "question"})
        self.assertEqual(self.states[-1], ("working", None))

    def test_auth_request_resumes_on_model_lifecycle(self):
        self.created()
        self.event("message.start")
        self.request("vault.unlock_prompt")
        self.assertEqual(self.states[-1], ("blocked", "auth"))
        self.event("reasoning.delta", {"text": "PRIVATE"})
        self.assertEqual(self.states[-1], ("working", None))

    def test_status_dedup_and_no_private_payload(self):
        self.created()
        self.event("message.start")
        for _ in range(10):
            self.event("message.delta", {"text": "PRIVATE"})
        self.assertEqual(len(self.states), 2)
        wire = module.osc("loom-mina", "MINA", "blocked", "question")
        self.assertEqual(wire, b"\x1b]7501;state=blocked:app=loom-mina:title=TUlOQQ==:kind=question\x1b\\")
        self.assertNotIn("PRIVATE", json.dumps(self.states))

    def test_missing_running_fact_does_not_claim_idle(self):
        self.status.frame({"result": {"session_id": "owned", "stored_session_id": "stored",
                                       "messages": [], "info": {}}})
        self.assertEqual(self.states[-1], ("clear", None))

    def test_new_session_replaces_old_and_socket_auth(self):
        self.created()
        self.created("replacement")
        self.event("message.start")
        self.assertEqual(self.states[-1], ("idle", None))
        self.assertTrue(module.authorized("/token", "/token", False))
        self.assertFalse(module.authorized("/wrong", "/token", False))
        self.assertFalse(module.authorized("/token", "/token", True))

    def test_background_children_keep_completed_parent_working(self):
        self.created()
        self.event("message.start")
        self.event("subagent.start", {"subagent_id": "first"})
        self.event("subagent.start", {"subagent_id": "second"})
        self.event("message.complete", {"status": "complete"})
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("working", None))
        self.assertEqual(self.status.child_count, 2)
        self.event("subagent.complete", {"subagent_id": "first"})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("subagent.complete", {"subagent_id": "second", "status": "complete"})
        self.assertEqual(self.states[-1], ("done", None))
        self.assertEqual(self.status.child_count, 0)

    def test_idle_parent_with_child_never_reports_idle_until_child_ends(self):
        self.created()
        self.event("subagent.start", {"subagent_id": "background"})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("subagent.complete", {"subagent_id": "background"})
        self.assertEqual(self.states[-1], ("done", None))

    def test_children_do_not_hide_parent_question_or_error(self):
        self.created()
        self.event("message.start")
        self.request()
        self.event("subagent.start", {"subagent_id": "background"})
        self.assertEqual(self.states[-1], ("blocked", "question"))
        self.event("subagent.tool", {"subagent_id": "background"})
        self.event("subagent.complete", {"subagent_id": "background"})
        self.assertEqual(self.states[-1], ("blocked", "question"))
        self.event("error")
        self.event("subagent.start", {"subagent_id": "another"})
        self.assertEqual(self.states[-1], ("error", None))

    def test_foreign_malformed_and_late_children_cannot_create_work(self):
        self.created()
        self.event("subagent.start", {"subagent_id": "foreign"}, sid="other")
        for bad in [None, [], {}, "", 7]:
            self.event("subagent.start", {"subagent_id": bad})
        self.event("subagent.unknown", {"subagent_id": "unsupported"})
        self.assertEqual(self.records, [])
        self.event("subagent.start", {"subagent_id": "known"})
        self.event("subagent.complete", {"subagent_id": "known"})
        before = list(self.states), list(self.records)
        self.event("subagent.progress", {"subagent_id": "known"})
        self.event("subagent.complete", {"subagent_id": "known"})
        self.assertEqual((self.states, self.records), before)

    def test_nested_child_survives_ended_ancestor_until_its_own_completion(self):
        self.created()
        self.event("subagent.start", {"subagent_id": "parent"})
        self.event("subagent.start", {"subagent_id": "child", "parent_id": "parent"})
        parent_path, child_path = self.records[0][0], self.records[1][0]
        self.assertTrue(child_path.startswith(parent_path + "/"))
        self.event("subagent.complete", {"subagent_id": "parent"})
        self.assertEqual(self.records[-1], (parent_path, "idle", "Subagent 1"))
        self.assertEqual(self.status.child_count, 1)
        self.assertEqual(self.states[-1], ("working", None))
        self.event("subagent.complete", {"subagent_id": "child"})
        self.assertEqual(self.records[-2:], [(child_path, "clear", ""), (parent_path, "clear", "")])
        self.assertEqual(self.states[-1], ("done", None))

    def test_disconnect_and_session_replacement_discard_old_children(self):
        self.created()
        self.event("subagent.start", {"subagent_id": "old"})
        self.created("replacement")
        self.assertEqual(self.status.child_count, 0)
        self.assertEqual(self.states[-2:], [("clear", None), ("idle", None)])
        self.event("subagent.start", {"subagent_id": "old"})
        self.assertEqual(self.states[-1], ("idle", None))
        self.event("subagent.start", {"subagent_id": "new"}, sid="replacement")
        self.status.clear()
        self.assertFalse(self.status.children)
        self.assertEqual(self.states[-1], ("clear", None))

    def test_child_activity_cannot_finish_a_running_parent(self):
        self.created()
        self.event("message.start")
        self.event("subagent.start", {"subagent_id": "one"})
        self.event("subagent.complete", {"subagent_id": "one"})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("message.complete", {"status": "complete"})
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("done", None))

    def test_reply_completion_does_not_finish_post_response_reasoning(self):
        self.created()
        self.event("message.start")
        self.event("message.interim", {"text": "PRIVATE"})
        self.event("reasoning.delta", {"text": "PRIVATE"})
        self.event("message.complete", {"status": "complete"})
        self.assertTrue(self.status.active)
        self.assertEqual(self.states[-1], ("working", None))
        for event in ["reasoning.delta", "reasoning.available", "thinking.delta", "tool.start"]:
            self.event(event, {"text": "PRIVATE"})
            self.assertEqual(self.states[-1], ("working", None))
        self.event("session.info", {"running": True})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("done", None))
        self.assertFalse(self.status.active)

    def test_manual_compression_settles_without_message_completion(self):
        self.created()
        self.event("session.info", {"running": True})
        self.assertEqual(self.states[-1], ("working", None))
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("idle", None))
        self.assertFalse(self.status.active)

    def test_missing_or_foreign_running_fact_does_not_settle_turn(self):
        self.created()
        self.event("message.start")
        self.event("message.complete", {"status": "complete"})
        for fact in [None, "false", 0]:
            self.event("session.info", {"running": fact})
        self.event("session.info", {"running": False}, sid="other")
        self.assertEqual(self.states[-1], ("working", None))
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("done", None))

    def test_next_turn_discards_prior_pending_outcome(self):
        self.created()
        self.event("message.start")
        self.event("message.complete", {"status": "complete"})
        self.event("message.start")
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("idle", None))

    def test_settlement_preserves_error_and_wait_notice_preserves_question(self):
        self.created()
        self.event("message.start")
        self.request()
        self.event("thinking.delta", {"text": "PRIVATE"})
        self.assertEqual(self.states[-1], ("blocked", "question"))
        self.event("message.complete", {"status": "error"})
        self.event("session.info", {"running": False})
        self.assertEqual(self.states[-1], ("error", None))

    def test_record_wire_is_content_free_and_child_clear_is_scoped(self):
        self.created()
        self.event("subagent.start", {"subagent_id": "safe", "goal": "PRIVATE", "text": "PRIVATE"})
        rid, state, title = self.records[0]
        wire = module.osc("loom-mina", title, state, record_id=rid)
        self.assertIn(f"id={rid}".encode(), wire)
        self.assertEqual(module.osc("loom-mina", "", "clear", record_id=rid),
                         f"\x1b]7501;state=clear:id={rid}\x1b\\".encode())
        self.assertNotIn("PRIVATE", json.dumps(self.records))
        self.assertEqual(module.osc("loom-mina", "", "clear"), b"\x1b]7501;state=clear\x1b\\")


if __name__ == "__main__":
    unittest.main()
