package sync_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/nodes"
	loomsync "loom.local/loom/internal/sync"
	"loom.local/loom/internal/testpg"
)

func TestSyncEventReceiptsPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	nodeService := nodes.NewService(db)
	node, err := nodeService.GetNode(ctx, req.OriginNodeID)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := nodeService.IssueNodeCredential(ctx, req, nodes.IssueNodeCredentialInput{NodeRef: node.NodeID, Reason: "sync event receipt fixture"})
	if err != nil {
		t.Fatal(err)
	}
	const eventType = events.TypeNodeHeartbeatReceived
	payload := json.RawMessage(`{}`)
	legacyRef := ids.NewLocalOutboxID()
	legacy, err := events.NewService(db).Append(ctx, events.AppendInput{
		EventType: eventType, EventLevel: "node_activity", Request: req, TargetKind: "sync_event",
		ScopeID: req.ScopeID, TargetID: legacyRef, Status: "accepted", Result: "synced",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO sync.ingested_events (ingested_event_id, origin_node_id, local_event_id,
			local_sequence, stream_name, event_type, event_level, local_created_at, global_event_id, payload_hash)
		VALUES ($1,$2,$3,1,$4,$5,'node_activity',now(),$6,$7)
	`, ids.NewIngestedEventID(), node.NodeID, legacyRef, loomsync.StreamEvents, eventType,
		legacy.EventID, fmt.Sprintf("sha256:%x", sha256.Sum256(payload))); err != nil {
		t.Fatal(err)
	}

	syncService := loomsync.NewService(db)
	push := func(ref string, sequence int64, payload json.RawMessage) loomsync.SyncItemResult {
		t.Helper()
		result, err := syncService.PushBatch(ctx, req, loomsync.PushBatchInput{
			NodeRef: node.NodeID, CredentialToken: credential.CredentialToken,
			Items: []loomsync.PushBatchItem{{LocalRef: ref, LocalSequence: sequence, EventType: eventType, PayloadJSON: payload}},
		})
		if err != nil || len(result.Items) != 1 {
			t.Fatalf("push result=%+v err=%v", result, err)
		}
		return result.Items[0]
	}
	if got := push(legacyRef, 1, payload); got.Status != loomsync.ItemStatusDuplicate || got.GlobalRef != legacy.EventID {
		t.Fatalf("legacy receipt changed: %+v", got)
	}
	ref := ids.NewLocalOutboxID()
	owner := push(ref, 2, payload)
	if owner.Status != loomsync.ItemStatusAccepted || owner.GlobalRef == "" {
		t.Fatalf("new receipt missing: %+v", owner)
	}
	if got := push(ref, 2, payload); got.Status != loomsync.ItemStatusDuplicate || got.GlobalRef != owner.GlobalRef {
		t.Fatalf("retry changed owner receipt: %+v", got)
	}
	if got := push(ref, 2, json.RawMessage(`{"changed":true}`)); got.Status != loomsync.ItemStatusConflicted {
		t.Fatalf("changed retry was accepted: %+v", got)
	}
	var actor, scope string
	var legacyLink, globalPublication bool
	if err := db.QueryRowContext(ctx, `
		SELECT actor_id, scope_id, global_event_id IS NOT NULL,
		    EXISTS (SELECT 1 FROM events.events WHERE event_id=$1 OR target_id=$2)
		FROM sync.ingested_events WHERE ingested_event_id=$1 AND local_event_id=$2
	`, owner.GlobalRef, ref).Scan(&actor, &scope, &legacyLink, &globalPublication); err != nil ||
		actor != req.ActorID || scope != req.ScopeID || legacyLink || globalPublication {
		t.Fatalf("owner receipt lost its binding or wrote global history: %v", err)
	}
}
