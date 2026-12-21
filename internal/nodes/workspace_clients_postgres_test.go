package nodes_test

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestWorkspaceDeviceRevocationPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	service := nodes.NewService(db)
	firstInvitation, first := pairWorkspaceTestClient(t, service, req, "First device", nodes.WorkspaceGrant{Root: "box", Path: "Drafts", Writable: true})
	secondInvitation, second := pairWorkspaceTestClient(t, service, req, "Second device", nodes.WorkspaceGrant{Root: "box", Path: "Research"})

	for _, item := range []struct {
		invitation nodes.WorkspaceInvitation
		pairing    nodes.WorkspacePairing
	}{
		{firstInvitation, first},
		{secondInvitation, second},
	} {
		if _, err := service.RedeemWorkspaceInvitation(ctx, item.invitation.Code); !errors.Is(err, nodes.ErrWorkspaceCredential) {
			t.Fatal("paired invitation could be redeemed again")
		}
		var pairedNode, owner string
		if err := db.QueryRowContext(ctx, `
			SELECT i.node_id, n.owner_actor_id FROM security.workspace_client_invitations i
			JOIN nodes.nodes n USING (node_id)
			WHERE i.id = $1 AND i.redeemed_at IS NOT NULL
		`, item.invitation.ID).Scan(&pairedNode, &owner); err != nil {
			t.Fatal("consumed invitation was not attached to its node")
		}
		if pairedNode != item.pairing.Client.NodeID || owner != req.ActorID {
			t.Fatal("pairing lost its invitation or owner binding")
		}
	}

	firstBefore := authenticateWorkspaceTestClient(t, service, first)
	secondBefore := authenticateWorkspaceTestClient(t, service, second)
	if !firstBefore.Allows("box", "Drafts/page", true) || firstBefore.Allows("box", "Research/page", false) {
		t.Fatal("first device did not retain its writable scope")
	}
	if !secondBefore.Allows("box", "Research/page", false) || secondBefore.Allows("box", "Research/page", true) ||
		secondBefore.Allows("box", "Drafts/page", false) || firstBefore.OperationPrefix() == secondBefore.OperationPrefix() {
		t.Fatal("second device did not have its own read scope and operation namespace")
	}

	if err := service.RevokeWorkspaceClient(ctx, req, first.Client.ID); err != nil {
		t.Fatal("first revocation failed")
	}
	firstRevocation := readWorkspaceRevocation(t, db, first.Client.ID)
	if err := service.RevokeWorkspaceClient(ctx, req, first.Client.ID); err != nil {
		t.Fatal("repeated revocation failed")
	}
	if readWorkspaceRevocation(t, db, first.Client.ID) != firstRevocation || firstRevocation.status != "revoked" ||
		!firstRevocation.at.Valid || !firstRevocation.reason.Valid {
		t.Fatal("revocation did not preserve the first status, timestamp and reason")
	}
	assertWorkspaceDenied(t, service, first)
	secondAfter := authenticateWorkspaceTestClient(t, service, second)
	if !reflect.DeepEqual(secondBefore, secondAfter) {
		t.Fatal("revocation changed the second device's principal")
	}
	assertWorkspaceInventoryStatus(t, service, first.Client.ID, "revoked")
	assertWorkspaceInventoryStatus(t, service, second.Client.ID, "active")
	assertWorkspaceNodeStatus(t, db, first.Client.NodeID, "active", "revoked")
	assertWorkspaceNodeStatus(t, db, second.Client.NodeID, "active", "active")
	assertWorkspaceRevocationAudit(t, db, req, first.Client.ID)
}

func TestWorkspaceRevocationRollbackAndConcurrentRetryPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	service := nodes.NewService(db)
	_, pairing := pairWorkspaceTestClient(t, service, req, "Retry device", nodes.WorkspaceGrant{Root: "box"})
	id := pairing.Client.ID
	before := readWorkspaceRevocation(t, db, id)

	invalidAudit := req
	invalidAudit.OriginNodeID = ""
	if err := service.RevokeWorkspaceClient(ctx, invalidAudit, id); err == nil {
		t.Fatal("revocation committed without a valid audit origin")
	}
	if readWorkspaceRevocation(t, db, id) != before {
		t.Fatal("failed audit left a partial credential change")
	}
	authenticateWorkspaceTestClient(t, service, pairing)
	assertWorkspaceNodeStatus(t, db, pairing.Client.NodeID, "active", "active")

	start := make(chan struct{})
	results := make(chan error, 2)
	for range cap(results) {
		go func() {
			<-start
			results <- service.RevokeWorkspaceClient(ctx, req, id)
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal("concurrent revocation failed")
		}
	}
	assertWorkspaceDenied(t, service, pairing)
	assertWorkspaceNodeStatus(t, db, pairing.Client.NodeID, "active", "revoked")
	assertWorkspaceRevocationAudit(t, db, req, id)
}

func TestWorkspaceRevocationPreservesOtherCredentialsPostgres(t *testing.T) {
	db, req := testpg.New(t)
	ctx := t.Context()
	service := nodes.NewService(db)
	_, first := pairWorkspaceTestClient(t, service, req, "First credential", nodes.WorkspaceGrant{Root: "box", Path: "Drafts"})
	_, sibling := pairWorkspaceTestClient(t, service, req, "Sibling credential", nodes.WorkspaceGrant{Root: "box", Path: "Shared"})
	nodeID := first.Client.NodeID

	// Model two credentials on one restored node using distinct real pairings.
	updateWorkspaceFixture(t, db, `UPDATE security.node_auth_credentials SET node_id = $2 WHERE node_credential_id = $1`, sibling.Client.ID, nodeID)
	sibling.Client.NodeID = nodeID
	siblingBefore := authenticateWorkspaceTestClient(t, service, sibling)
	if err := service.RevokeWorkspaceClient(ctx, req, "node_credential_missing_fixture"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("workspace revoke accepted a missing credential")
	}

	if err := service.RevokeWorkspaceClient(ctx, req, first.Client.ID); err != nil {
		t.Fatal("same-node revocation failed")
	}
	assertWorkspaceDenied(t, service, first)
	if siblingAfter := authenticateWorkspaceTestClient(t, service, sibling); !reflect.DeepEqual(siblingBefore, siblingAfter) {
		t.Fatal("revocation changed the sibling credential's identity or grants")
	}
	assertWorkspaceInventoryStatus(t, service, sibling.Client.ID, "active")
	assertWorkspaceNodeStatus(t, db, nodeID, "active", "active")

	other, err := service.IssueNodeCredential(ctx, req, nodes.IssueNodeCredentialInput{NodeRef: nodeID})
	if err != nil {
		t.Fatal("issuing other credential type failed")
	}
	otherID := other.Credential.NodeCredentialID
	otherBefore := readWorkspaceRevocation(t, db, otherID)
	if err := service.RevokeWorkspaceClient(ctx, req, otherID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("workspace revoke accepted a non-workspace credential")
	}
	if err := service.RevokeWorkspaceClient(ctx, req, sibling.Client.ID); err != nil {
		t.Fatal("revoking the last workspace credential failed")
	}
	if readWorkspaceRevocation(t, db, otherID) != otherBefore || otherBefore.status != "active" {
		t.Fatal("workspace revocation modified a credential of another kind")
	}
	assertWorkspaceNodeStatus(t, db, nodeID, "active", "active")
	if _, err := service.AuthenticateWorkspaceClient(ctx, other.CredentialToken); !errors.Is(err, nodes.ErrWorkspaceCredential) {
		t.Fatal("workspace authentication accepted a different credential kind")
	}
	generic, genericNode, err := service.AuthenticateCredential(ctx, other.CredentialToken)
	if err != nil || generic.NodeCredentialID != otherID || genericNode.NodeID != nodeID {
		t.Fatal("unrelated credential stopped authenticating through its own service")
	}
}

func TestWorkspaceInactiveAndRestoredStatePostgres(t *testing.T) {
	db, req := testpg.New(t)
	service := nodes.NewService(db)
	for _, tc := range []struct {
		name        string
		update      string
		node        bool
		wantStatus  string
		revokeAfter bool
	}{
		{"rotated credential", `UPDATE security.node_auth_credentials SET status = 'rotated' WHERE node_credential_id = $1`, false, "rotated", false},
		{"expired credential", `UPDATE security.node_auth_credentials SET expires_at = now() WHERE node_credential_id = $1`, false, "expired", false},
		{"restored revocation reason", `UPDATE security.node_auth_credentials SET revoked_reason = 'fixture revocation' WHERE node_credential_id = $1`, false, "revoked", false},
		{"disabled node", `UPDATE nodes.nodes SET status = 'disabled' WHERE node_id = $1`, true, "disabled", true},
		{"retired node", `UPDATE nodes.nodes SET status = 'retired', retired_at = now() WHERE node_id = $1`, true, "retired", true},
		{"stale active node with retirement", `UPDATE nodes.nodes SET retired_at = now() WHERE node_id = $1`, true, "retired", false},
		{"revoked aggregate", `UPDATE nodes.nodes SET credential_status = 'revoked' WHERE node_id = $1`, true, "revoked", false},
		{"revoked enrollment", `UPDATE nodes.nodes SET enrollment_status = 'revoked' WHERE node_id = $1`, true, "revoked", false},
		{"revoked presence", `UPDATE nodes.nodes SET presence_state = 'revoked' WHERE node_id = $1`, true, "revoked", false},
		{"workspace label without workspace role", `UPDATE nodes.nodes SET node_role = 'worker' WHERE node_id = $1`, true, "disabled", false},
		{"missing owner binding", `UPDATE nodes.nodes SET owner_actor_id = NULL WHERE node_id = $1`, true, "disabled", false},
		{"missing grants", `UPDATE security.node_auth_credentials SET metadata = metadata - 'workspace_grants' WHERE node_credential_id = $1`, false, "disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, pairing := pairWorkspaceTestClient(t, service, req, "Restored device", nodes.WorkspaceGrant{Root: "box"})
			id := pairing.Client.ID
			if tc.node {
				id = pairing.Client.NodeID
			}
			updateWorkspaceFixture(t, db, tc.update, id)
			assertWorkspaceDenied(t, service, pairing)
			assertWorkspaceInventoryStatus(t, service, pairing.Client.ID, tc.wantStatus)
			if tc.revokeAfter {
				if err := service.RevokeWorkspaceClient(t.Context(), req, pairing.Client.ID); err != nil {
					t.Fatal("could not revoke a credential on an inactive node")
				}
				assertWorkspaceNodeStatus(t, db, pairing.Client.NodeID, tc.wantStatus, "active")
			}
		})
	}

	t.Run("restored active status with historic revocation", func(t *testing.T) {
		_, pairing := pairWorkspaceTestClient(t, service, req, "Historically revoked device", nodes.WorkspaceGrant{Root: "box"})
		id := pairing.Client.ID
		if err := service.RevokeWorkspaceClient(t.Context(), req, id); err != nil {
			t.Fatal("initial revocation failed")
		}
		// Restore contradictory status fields with just the original timestamp.
		updateWorkspaceFixture(t, db, `UPDATE nodes.nodes SET credential_status = 'active' WHERE node_id = $1`, pairing.Client.NodeID)
		updateWorkspaceFixture(t, db, `UPDATE security.node_auth_credentials SET status = 'active', revoked_reason = NULL WHERE node_credential_id = $1`, id)
		assertWorkspaceDenied(t, service, pairing)
		assertWorkspaceInventoryStatus(t, service, id, "revoked")
		restored := readWorkspaceRevocation(t, db, id)
		if err := service.RevokeWorkspaceClient(t.Context(), req, id); err != nil {
			t.Fatal("repeated revocation failed")
		}
		if readWorkspaceRevocation(t, db, id) != restored {
			t.Fatal("retry rewrote the restored credential's historical evidence")
		}
		assertWorkspaceRevocationAudit(t, db, req, id)
	})
}

func updateWorkspaceFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	result, err := db.ExecContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal("could not update the disposable workspace fixture")
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		t.Fatal("workspace fixture update did not affect exactly one row")
	}
}

func assertWorkspaceDenied(t *testing.T, service nodes.Service, pairing nodes.WorkspacePairing) {
	t.Helper()
	client, err := service.AuthenticateWorkspaceClient(t.Context(), pairing.Token)
	if !errors.Is(err, nodes.ErrWorkspaceCredential) || client.ID != "" || len(client.Grants) != 0 {
		t.Fatal("inactive device received a principal or grants")
	}
}

func pairWorkspaceTestClient(t *testing.T, service nodes.Service, req requestctx.Context, name string, grant nodes.WorkspaceGrant) (nodes.WorkspaceInvitation, nodes.WorkspacePairing) {
	t.Helper()
	invitation, err := service.CreateWorkspaceInvitation(t.Context(), req, nodes.WorkspaceInvitationInput{
		Name: name, Grants: []nodes.WorkspaceGrant{grant},
	})
	if err != nil {
		t.Fatal("creating workspace invitation failed")
	}
	pairing, err := service.RedeemWorkspaceInvitation(t.Context(), invitation.Code)
	if err != nil {
		t.Fatal("redeeming workspace invitation failed")
	}
	return invitation, pairing
}

func authenticateWorkspaceTestClient(t *testing.T, service nodes.Service, pairing nodes.WorkspacePairing) nodes.WorkspaceClient {
	t.Helper()
	client, err := service.AuthenticateWorkspaceClient(t.Context(), pairing.Token)
	if err != nil || client.ID != pairing.Client.ID || client.NodeID != pairing.Client.NodeID || client.Status != "active" ||
		!reflect.DeepEqual(client.Grants, pairing.Client.Grants) {
		t.Fatal("paired workspace device did not authenticate with its original identity and grants")
	}
	return client
}

type workspaceRevocationRecord struct {
	status string
	at     sql.NullTime
	reason sql.NullString
}

func readWorkspaceRevocation(t *testing.T, db *sql.DB, id string) workspaceRevocationRecord {
	t.Helper()
	var record workspaceRevocationRecord
	if err := db.QueryRowContext(t.Context(), `
		SELECT status, revoked_at, revoked_reason FROM security.node_auth_credentials WHERE node_credential_id = $1
	`, id).Scan(&record.status, &record.at, &record.reason); err != nil {
		t.Fatal("could not read workspace credential state")
	}
	return record
}

func assertWorkspaceInventoryStatus(t *testing.T, service nodes.Service, id, want string) {
	t.Helper()
	clients, err := service.ListWorkspaceClients(t.Context())
	if err != nil {
		t.Fatal("could not list workspace devices")
	}
	for _, client := range clients {
		if client.ID == id {
			if client.Status != want {
				t.Fatalf("inventory status = %q, want %q", client.Status, want)
			}
			return
		}
	}
	t.Fatal("paired device missing from inventory")
}

func assertWorkspaceNodeStatus(t *testing.T, db *sql.DB, nodeID, wantStatus, wantCredentialStatus string) {
	t.Helper()
	var status, credentialStatus string
	if err := db.QueryRowContext(t.Context(), `
		SELECT status, credential_status FROM nodes.nodes WHERE node_id = $1
	`, nodeID).Scan(&status, &credentialStatus); err != nil {
		t.Fatal("could not read workspace node status")
	}
	if status != wantStatus || credentialStatus != wantCredentialStatus {
		t.Fatalf("node status = %q/%q, want %q/%q", status, credentialStatus, wantStatus, wantCredentialStatus)
	}
}

func assertWorkspaceRevocationAudit(t *testing.T, db *sql.DB, req requestctx.Context, id string) {
	t.Helper()
	var total, matching int
	if err := db.QueryRowContext(t.Context(), `
		SELECT count(*), count(*) FILTER (
			WHERE revoked_by_actor_id = $2 AND revoked_in_scope_id = $3
			  AND revoked_from_node_id = $4 AND revoked_at IS NOT NULL
		)
		FROM security.node_auth_credentials WHERE node_credential_id = $1 AND credential_kind = 'workspace_client'
	`, id, req.ActorID, req.ScopeID, req.OriginNodeID).Scan(&total, &matching); err != nil {
		t.Fatal("could not read workspace revocation evidence")
	}
	if total != 1 || matching != 1 {
		t.Fatalf("credential rows = %d, matching revocation receipts = %d, want one", total, matching)
	}
}
