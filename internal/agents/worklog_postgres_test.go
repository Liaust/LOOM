package agents_test

import (
	"testing"

	"loom.local/loom/internal/agents"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/testpg"
)

func TestWorklogWithoutDispatchPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	actor := ids.NewActorID()
	exec(`INSERT INTO identity.actors(actor_id,actor_key,display_name,actor_kind,status)
		VALUES($1,'worklog-test','Worklog test','agent','active')`, actor)
	s := agents.NewService(db)
	session, err := s.CreateAccessSession(ctx, req, agents.CreateAccessSessionInput{ActorRef: actor})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := s.CreateWorkContext(ctx, req, agents.CreateWorkContextInput{AccessSessionRef: session.AgentAccessSessionID, Objective: "Capture a result"})
	if err != nil {
		t.Fatal(err)
	}
	if detail.ToolView != nil || detail.WorkContext.ActiveToolViewID != nil {
		t.Fatal("work unexpectedly published tools")
	}
	work := detail.WorkContext.AgentWorkContextID
	input := agents.WriteWorklogInput{WorkContextRef: work, Summary: "Completed read"}
	entry, err := s.WriteWorklog(ctx, req, input)
	if err != nil {
		t.Fatal(err)
	}

	// An older context can still refer to a now-invalidated view and prior call.
	view, call := ids.NewToolViewID(), ids.NewAgentToolCallID()
	exec(`INSERT INTO agents.tool_views(tool_view_id,agent_work_context_id,actor_id,source_hash,status,invalidated_at)
		VALUES($1,$2,$3,'prior','invalidated',now())`, view, work, actor)
	exec("UPDATE agents.agent_work_contexts SET active_tool_view_id=$1 WHERE agent_work_context_id=$2", view, work)
	exec(`INSERT INTO agents.tool_calls(agent_tool_call_id,agent_work_context_id,tool_view_id,actor_id,tool_name,idempotency_key,status)
		VALUES($1,$2,$3,$4,'prior','prior','completed')`, call, work, view, actor)
	if v, err := s.GetToolView(ctx, view); err != nil || v.ToolView.Status != "invalidated" {
		t.Fatalf("historical view: %v, %v", v.ToolView.Status, err)
	}
	if v, err := s.GetAgentToolCall(ctx, call); err != nil || v.ToolViewID == nil || *v.ToolViewID != view {
		t.Fatalf("historical call: %v, %v", v, err)
	}
	if _, err := s.WriteWorklog(ctx, req, input); err == nil || err.Error() != "tool view is not active" {
		t.Fatalf("invalidated worklog accepted: %v", err)
	}
	got, err := s.ListWorklog(ctx, agents.WorklogFilter{WorkContextRef: work})
	if err != nil || len(got) != 1 || got[0].WorklogEntryID != entry.WorklogEntryID {
		t.Fatalf("changed worklog: %v, %v", got, err)
	}
}
