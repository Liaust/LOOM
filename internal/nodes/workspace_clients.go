package nodes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
)

const WorkspaceCredentialKind = "workspace_client"

var ErrWorkspaceCredential = errors.New("workspace client credential is invalid, expired or revoked")

type WorkspaceGrant struct {
	Root     string `json:"root"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type WorkspaceClient struct {
	ID        string           `json:"client_id"`
	NodeID    string           `json:"node_id"`
	Name      string           `json:"name"`
	Status    string           `json:"status"`
	Grants    []WorkspaceGrant `json:"grants"`
	Tasks     bool             `json:"tasks"`
	CreatedAt time.Time        `json:"created_at"`
}

type WorkspaceInvitationInput struct {
	Name   string           `json:"name"`
	Grants []WorkspaceGrant `json:"grants"`
	Tasks  bool             `json:"tasks,omitempty"`
}

type WorkspaceInvitation struct {
	ID        string           `json:"id"`
	Code      string           `json:"code"`
	ExpiresAt time.Time        `json:"expires_at"`
	Grants    []WorkspaceGrant `json:"grants"`
	Tasks     bool             `json:"tasks"`
}

type WorkspacePairing struct {
	Client WorkspaceClient `json:"client"`
	Token  string          `json:"token"`
}

func workspaceSecretHash(secret string) string {
	sum := sha256.Sum256([]byte("loom.workspace-client.v1\x00" + secret))
	return "workspace-sha256:" + hex.EncodeToString(sum[:])
}

// These tokens are random 256-bit secrets, not user passwords. Indexed SHA-256
// verification permits a fresh revocation/grant check for every range request.
func ValidWorkspacePath(value string) bool {
	if value == "" {
		return true
	}
	if len(value) > 4096 || !utf8.ValidString(value) || !norm.NFC.IsNormalString(value) || strings.HasPrefix(value, "/") || strings.ContainsAny(value, "\\\x00\r\n") || path.Clean(value) != value {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return false
		}
		for _, c := range part {
			if c < 32 || c == 127 {
				return false
			}
		}
	}
	return true
}

var workspaceRootPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_-]{0,159}$`)

func ValidateWorkspaceGrants(grants []WorkspaceGrant) error {
	if len(grants) == 0 || len(grants) > 16 {
		return fmt.Errorf("choose between one and sixteen explicit root grants")
	}
	seen := map[string]bool{}
	for _, grant := range grants {
		key := grant.Root + "\x00" + grant.Path
		if !workspaceRootPattern.MatchString(grant.Root) || !ValidWorkspacePath(grant.Path) || seen[key] {
			return fmt.Errorf("use distinct exact roots and normalized relative paths")
		}
		seen[key] = true
	}
	return nil
}

func ValidateWorkspaceAccess(grants []WorkspaceGrant, tasks bool) error {
	if tasks && len(grants) == 0 {
		return nil
	}
	return ValidateWorkspaceGrants(grants)
}

// A paired device with every resource grant removed retains its
// pairing and can later receive an explicit grant on that same ID.
func validStoredWorkspaceGrants(grants []WorkspaceGrant) bool {
	return grants != nil && (len(grants) == 0 || ValidateWorkspaceGrants(grants) == nil)
}

func (c WorkspaceClient) Allows(root, relative string, write bool) bool {
	if !ValidWorkspacePath(relative) {
		return false
	}
	for _, grant := range c.Grants {
		if grant.Root == root && (!write || grant.Writable) && (grant.Path == "" || relative == grant.Path || strings.HasPrefix(relative, grant.Path+"/")) {
			return true
		}
	}
	return false
}

func (c WorkspaceClient) OperationPrefix() string {
	sum := sha256.Sum256([]byte(c.ID))
	return "desktop_mobile_" + hex.EncodeToString(sum[:12]) + "_"
}

func (s Service) CreateWorkspaceInvitation(ctx context.Context, req requestctx.Context, input WorkspaceInvitationInput) (WorkspaceInvitation, error) {
	if err := ValidateWorkspaceAccess(input.Grants, input.Tasks); err != nil {
		return WorkspaceInvitation{}, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 120 {
		return WorkspaceInvitation{}, fmt.Errorf("a device name up to 120 bytes is required")
	}
	secret, err := newSecretToken("workspace_pair")
	if err != nil {
		return WorkspaceInvitation{}, err
	}
	id := "workspace_invite_" + strings.TrimPrefix(ids.NewNodeID(), "node_")
	expires := time.Now().UTC().Add(10 * time.Minute)
	if input.Grants == nil {
		input.Grants = []WorkspaceGrant{}
	}
	grants, err := json.Marshal(input.Grants)
	if err != nil {
		return WorkspaceInvitation{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return WorkspaceInvitation{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO security.workspace_client_invitations (id,secret_hash,display_name,grants,issued_by_actor_id,expires_at,tasks) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, workspaceSecretHash(secret), name, grants, req.ActorID, expires, input.Tasks)
	if err != nil {
		return WorkspaceInvitation{}, err
	}
	if err = tx.Commit(); err != nil {
		return WorkspaceInvitation{}, err
	}
	return WorkspaceInvitation{ID: id, Code: secret, ExpiresAt: expires, Grants: input.Grants, Tasks: input.Tasks}, nil
}

func (s Service) RedeemWorkspaceInvitation(ctx context.Context, code string) (WorkspacePairing, error) {
	if len(code) < 40 || len(code) > 180 {
		return WorkspacePairing{}, ErrWorkspaceCredential
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return WorkspacePairing{}, err
	}
	defer tx.Rollback()
	var inviteID, name, actor string
	var raw []byte
	var tasks bool
	err = tx.QueryRowContext(ctx, `SELECT id,display_name,grants,issued_by_actor_id,tasks FROM security.workspace_client_invitations WHERE secret_hash=$1 AND redeemed_at IS NULL AND expires_at>now() FOR UPDATE`, workspaceSecretHash(code)).Scan(&inviteID, &name, &raw, &actor, &tasks)
	if err != nil {
		return WorkspacePairing{}, ErrWorkspaceCredential
	}
	var grants []WorkspaceGrant
	if json.Unmarshal(raw, &grants) != nil || ValidateWorkspaceAccess(grants, tasks) != nil {
		return WorkspacePairing{}, ErrWorkspaceCredential
	}
	nodeID, credentialID := ids.NewNodeID(), ids.NewNodeCredentialID()
	secret, err := newSecretToken("workspace_cred")
	if err != nil {
		return WorkspacePairing{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO nodes.nodes (node_id,node_key,display_name,node_kind,node_role,runtime_class,status,presence_state,enrollment_status,credential_status,owner_actor_id,metadata) VALUES($1,$2,$3,'workspace','constrained_client','ios','active','unknown','approved','active',$4,'{"workspace_client":true}')`, nodeID, "workspace-"+strings.TrimPrefix(nodeID, "node_"), name, actor)
	if err != nil {
		return WorkspacePairing{}, err
	}
	metadata, _ := json.Marshal(map[string]any{"workspace_grants": grants, "invitation_id": inviteID, "tasks": tasks})
	var created time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO security.node_auth_credentials (node_credential_id,node_id,credential_kind,credential_hash,credential_hint,status,issued_by_actor_id,metadata) VALUES($1,$2,$3,$4,$5,'active',$6,$7) RETURNING created_at`, credentialID, nodeID, WorkspaceCredentialKind, workspaceSecretHash(secret), tokenHint(secret), actor, metadata).Scan(&created)
	if err != nil {
		return WorkspacePairing{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE security.workspace_client_invitations SET redeemed_at=now(),node_id=$2 WHERE id=$1`, inviteID, nodeID)
	if err != nil {
		return WorkspacePairing{}, err
	}
	if err = tx.Commit(); err != nil {
		return WorkspacePairing{}, err
	}
	return WorkspacePairing{Client: WorkspaceClient{ID: credentialID, NodeID: nodeID, Name: name, Status: "active", Grants: grants, Tasks: tasks, CreatedAt: created}, Token: secret}, nil
}

// A restored credential can have an active status alongside an older revocation
// marker or an inactive node. Use the same effective state for admission and inventory.
const workspaceClientStatusSQL = `CASE
	WHEN c.revoked_at IS NOT NULL OR c.revoked_reason IS NOT NULL THEN 'revoked'
	WHEN c.status <> 'active' THEN c.status
	WHEN n.credential_status = 'revoked' OR n.enrollment_status = 'revoked'
		OR n.presence_state = 'revoked' THEN 'revoked'
	WHEN n.retired_at IS NOT NULL THEN 'retired'
	WHEN n.status <> 'active' THEN n.status
	WHEN c.expires_at <= now() OR n.credential_status = 'expired' THEN 'expired'
	WHEN n.node_kind <> 'workspace' OR n.node_role <> 'constrained_client'
		OR n.enrollment_status <> 'approved' OR n.credential_status <> 'active'
		OR n.owner_actor_id IS NULL OR c.issued_by_actor_id IS DISTINCT FROM n.owner_actor_id THEN 'disabled'
	ELSE 'active'
END`

func (s Service) AuthenticateWorkspaceClient(ctx context.Context, token string) (WorkspaceClient, error) {
	if len(token) < 40 || len(token) > 180 {
		return WorkspaceClient{}, ErrWorkspaceCredential
	}
	var client WorkspaceClient
	var raw []byte
	err := s.DB.QueryRowContext(ctx, `
		SELECT c.node_credential_id, c.node_id, n.display_name, c.status, c.created_at, c.metadata->'workspace_grants', coalesce(c.metadata->'tasks' = 'true'::jsonb,false)
		FROM security.node_auth_credentials c JOIN nodes.nodes n USING (node_id)
		WHERE c.credential_hash = $1 AND c.credential_kind = $2 AND (`+workspaceClientStatusSQL+`) = 'active'
	`, workspaceSecretHash(token), WorkspaceCredentialKind).Scan(&client.ID, &client.NodeID, &client.Name, &client.Status, &client.CreatedAt, &raw, &client.Tasks)
	if err != nil || json.Unmarshal(raw, &client.Grants) != nil || !validStoredWorkspaceGrants(client.Grants) {
		return WorkspaceClient{}, ErrWorkspaceCredential
	}
	return client, nil
}

func (s Service) ListWorkspaceClients(ctx context.Context) ([]WorkspaceClient, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.node_credential_id, c.node_id, n.display_name, `+workspaceClientStatusSQL+`, c.created_at, c.metadata->'workspace_grants', coalesce(c.metadata->'tasks' = 'true'::jsonb,false)
		FROM security.node_auth_credentials c JOIN nodes.nodes n USING (node_id)
		WHERE c.credential_kind = $1
		ORDER BY c.created_at DESC LIMIT 100
	`, WorkspaceCredentialKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	clients := []WorkspaceClient{}
	for rows.Next() {
		var client WorkspaceClient
		var raw []byte
		if err = rows.Scan(&client.ID, &client.NodeID, &client.Name, &client.Status, &client.CreatedAt, &raw, &client.Tasks); err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &client.Grants) != nil {
			client.Grants = nil
		}
		if client.Status == "active" && !validStoredWorkspaceGrants(client.Grants) {
			client.Status = "disabled"
		}
		clients = append(clients, client)
	}
	return clients, rows.Err()
}

func (s Service) RevokeWorkspaceClient(ctx context.Context, req requestctx.Context, id string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Match node enrollment's lock order. Revokes on the same node then
	// reconcile the aggregate after seeing previously committed changes.
	var nodeID string
	err = tx.QueryRowContext(ctx, `
		SELECT n.node_id
		FROM nodes.nodes n JOIN security.node_auth_credentials c USING (node_id)
		WHERE c.node_credential_id = $1 AND c.credential_kind = $2
		FOR UPDATE OF n
	`, id, WorkspaceCredentialKind).Scan(&nodeID)
	if err != nil {
		return err
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE security.node_auth_credentials
		SET status = 'revoked', revoked_at = now(), revoked_reason = 'workspace client revoked by operator',
		    revoked_by_actor_id = $4, revoked_from_node_id = $5, revoked_in_scope_id = nullif($6, ''),
		    revocation_correlation_id = nullif($7, '')
		WHERE node_credential_id = $1 AND credential_kind = $2 AND node_id = $3
		  AND status <> 'revoked' AND revoked_at IS NULL AND revoked_reason IS NULL
	`, id, WorkspaceCredentialKind, nodeID, req.ActorID, req.OriginNodeID, req.ScopeID, req.CorrelationID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return nil
	}

	// Leave the aggregate alone while another credential may still be usable.
	_, err = tx.ExecContext(ctx, `
		UPDATE nodes.nodes n
		SET credential_status = 'revoked', updated_at = now()
		WHERE n.node_id = $1 AND n.node_kind = 'workspace' AND n.node_role = 'constrained_client'
		  AND n.status = 'active' AND n.retired_at IS NULL AND n.credential_status = 'active'
		  AND NOT EXISTS (
			SELECT 1 FROM security.node_auth_credentials c
			WHERE c.node_id = n.node_id AND c.status = 'active'
			  AND (c.credential_kind <> $2 OR (
				c.revoked_at IS NULL AND c.revoked_reason IS NULL
				AND (c.expires_at IS NULL OR c.expires_at > now())
			  ))
		  )
	`, nodeID, WorkspaceCredentialKind)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SetWorkspaceClientTasks adjusts only the explicit tasks grant on
// the exact active pairing. The caller must enforce the operator boundary.
func (s Service) SetWorkspaceClientTasks(ctx context.Context, id string, enabled bool) error {
	if ids.Validate(ids.NodeCredentialPrefix, id) != nil {
		return ErrWorkspaceCredential
	}
	row, err := s.DB.ExecContext(ctx, `
		UPDATE security.node_auth_credentials c
		SET metadata=jsonb_set(c.metadata,'{tasks}',to_jsonb($2::boolean),true)
		FROM nodes.nodes n WHERE n.node_id=c.node_id AND c.node_credential_id=$1 AND c.credential_kind=$3
		AND (`+workspaceClientStatusSQL+`)='active'`, id, enabled, WorkspaceCredentialKind)
	if err != nil {
		return err
	}
	count, err := row.RowsAffected()
	if err == nil && count != 1 {
		return ErrWorkspaceCredential
	}
	return err
}
