package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
	loomsync "loom.local/loom/internal/sync"
	"loom.local/loom/internal/testpg"
)

func TestRecoveryWriterPostgres(t *testing.T) {
	ctx := t.Context()
	owner, fixtureURL, req := testpg.NewWithURL(t)
	ledger := recoveryWriterLedger(t, owner, fixtureURL)
	store := objectstore.New(t.TempDir())
	const retainedContent = "retained fixture bytes"
	retainedPath := filepath.Join(t.TempDir(), "retained.txt")
	if err := os.WriteFile(retainedPath, []byte(retainedContent), 0o600); err != nil {
		t.Fatal(err)
	}
	retained, err := objects.NewService(owner, store).IngestFile(ctx, req, objects.IngestFileInput{
		Path: retainedPath, ScopeRef: req.ScopeID,
	})
	if err != nil {
		t.Fatal(err)
	}
	retainedID := retained.Object.Object.ObjectID
	readSkill := seedRecoveryWriterSkill(t, owner, req)
	skillBefore := readSkill()

	sourceID := ids.NewNodeID()
	if _, err := owner.ExecContext(ctx, `
		INSERT INTO nodes.nodes (node_id, node_key, display_name, node_kind, node_role, runtime_class, status)
		VALUES ($1, 'recovery-writer-source', 'Recovery writer source', 'device', 'worker', 'test', 'active')
	`, sourceID); err != nil {
		t.Fatal(err)
	}
	credential, err := nodes.NewService(owner).IssueNodeCredential(ctx, req, nodes.IssueNodeCredentialInput{
		NodeRef: sourceID, Reason: "disposable recovery writer fixture",
	})
	if err != nil {
		t.Fatal(err)
	}

	writer := recoveryWriterDB(t, owner, fixtureURL)
	var logs bytes.Buffer
	handler := NewServer(Services{
		DB: writer, Objects: objects.NewService(writer, store), Sync: loomsync.NewService(writer),
	}, slog.New(slog.NewTextHandler(&logs, nil))).Handler()
	const content = "recovery writer bytes"
	input := loomsync.SyncedObjectInput{
		NodeRef: sourceID, CredentialToken: credential.CredentialToken, IdempotencyKey: "recovery-writer-upload",
		LocalObjectRef: ids.NewObjectID(), LocalVersionRef: ids.NewObjectVersionID(), LocalSequence: 1,
		ScopeRef: req.ScopeID, LogicalName: "recovered.txt", SourcePath: "watched-root://fixture/recovered.txt",
		SizeBytes: int64(len(content)), MimeType: "text/plain", HashURI: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content))),
		IndexPolicy: loomsync.IndexPolicyNone, ContentBase64: base64.StdEncoding.EncodeToString([]byte(content)),
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	read := func(id string) objects.ObjectDetail {
		return recoveryWriterRequest[objects.ObjectDetail](t, handler, &logs, http.MethodGet,
			"/v1/objects/"+id, nil, correlation.New(), http.StatusOK)
	}
	post := func(correlationID string) loomsync.SyncedObjectResult {
		return recoveryWriterRequest[loomsync.SyncedObjectResult](t, handler, &logs, http.MethodPost,
			"/v1/node-agent/sync/object-upload", body, correlationID, http.StatusCreated)
	}

	retainedBefore := read(retainedID)
	correlationID := correlation.New()
	upload := post(correlationID)
	if upload.ObjectID == "" || upload.ObjectID == retainedID || upload.VersionID == "" || upload.BlobID == "" ||
		upload.HashURI != input.HashURI || upload.IndexStatus != "disabled_by_policy" || upload.Conflict != nil {
		t.Fatal("upload did not return a newly accepted object with indexing disabled")
	}
	got := read(upload.ObjectID)
	if got.Object.ObjectID != upload.ObjectID || got.Object.HomeScopeID == nil || *got.Object.HomeScopeID != req.ScopeID ||
		got.LatestVersion == nil || got.LatestVersion.ObjectVersionID != upload.VersionID ||
		got.LatestVersion.ObjectID != upload.ObjectID || got.LatestVersion.VersionNumber != 1 ||
		got.LatestVersion.BlobID == nil || *got.LatestVersion.BlobID != upload.BlobID ||
		got.LatestVersion.ContentHash == nil || *got.LatestVersion.ContentHash != input.HashURI ||
		got.Blob == nil || got.Blob.BlobID != upload.BlobID || got.Blob.HashURI != input.HashURI ||
		len(got.ScopeLinks) != 1 || got.ScopeLinks[0].ObjectID != upload.ObjectID ||
		got.ScopeLinks[0].ScopeID != req.ScopeID || !got.ScopeLinks[0].IsPrimary {
		t.Fatal("object metadata disagrees with the accepted version, blob or scope")
	}
	assertRecoveryWriterBlob(t, store, got.Blob, content)

	batch, item, cursor, replica := upload.Batch, upload.Item, upload.Cursor, upload.Replica
	if batch.SyncBatchID == "" || batch.OriginNodeID != sourceID ||
		batch.BatchKind != loomsync.BatchKindObjectBlobs || batch.Status != loomsync.BatchStatusAccepted ||
		batch.ItemCount != 1 || batch.AcceptedCount != 1 || batch.ConflictCount != 0 || batch.FailedCount != 0 ||
		item.SyncBatchItemID == "" || item.Status != loomsync.ItemStatusAccepted || item.GlobalRef != upload.ObjectID ||
		item.LocalRef != input.LocalObjectRef || item.ItemKind != loomsync.ItemKindObjectBlob ||
		item.StreamName != loomsync.StreamObjectBlobs || item.LocalSequence != input.LocalSequence {
		t.Fatal("batch and item did not accept the requested object exactly once")
	}
	if cursor.SyncCursorID == "" || cursor.NodeID != sourceID || cursor.StreamName != item.StreamName ||
		cursor.LastAcceptedSequence != item.LocalSequence || cursor.LastAcceptedLocalEventID != item.LocalRef ||
		cursor.LastBatchID == nil || *cursor.LastBatchID != batch.SyncBatchID || replica == nil ||
		replica.ReplicaID == "" || replica.ReplicatedKind != "object_version" || replica.ReplicatedID != upload.VersionID ||
		replica.SourceNodeID != sourceID || replica.ReplicaNodeID != req.OriginNodeID || replica.ReplicaMode != "main_backup" ||
		replica.SourceCursorRef != fmt.Sprintf("%s:%d", item.StreamName, item.LocalSequence) ||
		replica.StorageRef != input.HashURI || replica.FreshnessState != "fresh" {
		t.Fatal("cursor and replica do not match the accepted upload")
	}
	assertRecoveryWriterAudit(t, owner, req, got, sourceID, correlationID)
	var authenticated, admissionQueued bool
	if err := owner.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM security.node_auth_credentials
		                   WHERE node_credential_id = $1 AND node_id = $2 AND last_used_at IS NOT NULL),
		       EXISTS (SELECT 1 FROM knowledge.pending_source_admissions WHERE object_version_id = $3 AND revision > 0)
	`, credential.Credential.NodeCredentialID, sourceID, upload.VersionID).Scan(&authenticated, &admissionQueued); err != nil || !authenticated || !admissionQueued {
		t.Fatalf("expected the node credential use and the pending source admission: %v", err)
	}
	stateAfterUpload := recoveryWriterWriteState(t, owner)

	replay := post(correlation.New())
	if replay.Batch.SyncBatchID != batch.SyncBatchID || replay.Batch.Status != batch.Status ||
		replay.Item.SyncBatchItemID != item.SyncBatchItemID || replay.Item.Status != item.Status ||
		replay.ObjectID != upload.ObjectID || replay.VersionID != upload.VersionID || replay.BlobID != upload.BlobID ||
		replay.HashURI != input.HashURI || replay.IndexStatus != upload.IndexStatus || replay.Conflict != nil ||
		!reflect.DeepEqual(replay.Cursor, cursor) || !reflect.DeepEqual(replay.Replica, replica) ||
		recoveryWriterWriteState(t, owner) != stateAfterUpload {
		t.Fatal("idempotent replay changed the receipt or wrote duplicate state")
	}
	assertRecoveryWriterAudit(t, owner, req, got, sourceID, correlationID)
	retainedAfter := read(retainedID)
	if !reflect.DeepEqual(retainedAfter, retainedBefore) || readSkill() != skillBefore {
		t.Fatal("the preexisting object or shared skill revision changed")
	}
	assertRecoveryWriterBlob(t, store, retainedAfter.Blob, retainedContent)
	if recoveryWriterLedger(t, owner, fixtureURL) != ledger {
		t.Fatal("the recorded migration ledger changed")
	}
}

// Connect as a separate login so even the session identity has no owner rights.
func recoveryWriterDB(t *testing.T, owner *sql.DB, fixtureURL string) *sql.DB {
	t.Helper()
	u, err := url.Parse(fixtureURL)
	if err != nil {
		t.Fatal("invalid disposable database URL")
	}
	name := "recovery_writer_" + strings.ToLower(ids.NewJobID())
	role := pgx.Identifier{name}.Sanitize()
	tx, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// SELECT covers context, returned rows and replay lookups. The revision
	// trigger runs with the caller's grants, including its head update and ref insert.
	if _, err := tx.ExecContext(t.Context(), fmt.Sprintf(`
		CREATE ROLE %[1]s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS;
		GRANT CONNECT ON DATABASE %[2]s TO %[1]s;
		GRANT USAGE ON SCHEMA identity, nodes, scopes, security, objects, files, events, sync, knowledge TO %[1]s;
		GRANT SELECT ON identity.actors, nodes.nodes, scopes.scopes, security.node_auth_credentials, sync.conflicts TO %[1]s;
		GRANT UPDATE (last_used_at) ON security.node_auth_credentials TO %[1]s;
		GRANT SELECT, INSERT ON objects.object_scope_links, files.object_locations, events.events TO %[1]s;
		GRANT SELECT, INSERT, UPDATE ON objects.objects, objects.object_versions, files.blobs, files.file_metadata,
		    sync.batches, sync.batch_items, sync.cursors, sync.replicas, events.object_revision_heads TO %[1]s;
		GRANT INSERT ON events.object_revision_refs TO %[1]s;
		GRANT SELECT (object_version_id), INSERT ON knowledge.pending_source_admissions TO %[1]s;
		GRANT USAGE ON SEQUENCE knowledge.source_admission_revision TO %[1]s;
	`, role, pgx.Identifier{strings.TrimPrefix(u.Path, "/")}.Sanitize())); err != nil {
		t.Fatalf("prepare restricted writer: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var writer *sql.DB
	t.Cleanup(func() {
		if writer != nil {
			if err := writer.Close(); err != nil {
				t.Error(err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := owner.ExecContext(ctx, `DROP OWNED BY `+role+`; DROP ROLE `+role); err != nil {
			t.Errorf("restricted writer cleanup: %v", err)
		}
	})
	u.User = url.User(name)
	writer, err = sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal("could not open the restricted writer connection")
	}
	var restricted bool
	if err := writer.QueryRowContext(t.Context(), `
		SELECT session_user = current_user AND rolname = $1 AND d.datdba <> r.oid
		   AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolinherit OR rolreplication OR rolbypassrls)
		FROM pg_catalog.pg_roles r JOIN pg_catalog.pg_database d ON d.datname = current_database()
		WHERE rolname = current_user
	`, name).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("handler connection must be the ordinary nonowner login: %v", err)
	}
	return writer
}

func recoveryWriterLedger(t *testing.T, db *sql.DB, fixtureURL string) string {
	t.Helper()
	status := migrations.Status(t.Context(), fixtureURL, filepath.Join("..", "..", "migrations"))
	if status.Status != "ok" || status.CurrentVersion < 128 || status.Pending != 0 || status.CurrentVersion != status.LatestVersion {
		t.Fatalf("expected a fully applied ledger at 128 or later, got status %s at %d/%d with %d pending",
			status.Status, status.CurrentVersion, status.LatestVersion, status.Pending)
	}
	return recoveryWriterSnapshot(t, db, `SELECT jsonb_agg(to_jsonb(v) ORDER BY v.id)::text FROM public.goose_db_version v`)
}

func seedRecoveryWriterSkill(t *testing.T, db *sql.DB, req requestctx.Context) func() string {
	t.Helper()
	// Seed migration 128 directly so this test also compiles with the earlier service source.
	const entityID = "knowledge_entity_00000000000000000000000000"
	if _, err := db.ExecContext(t.Context(), `
		WITH entity AS (
		    INSERT INTO knowledge.entities (entity_id, box_id, scope_id, entity_kind, label, aliases, author_actor_id, origin_node_id)
		    VALUES ($1, 'fixture-box', $2, 'skill', 'Retained fixture skill', '[]', $3, $4)
		    RETURNING box_id, scope_id, entity_id
		)
		INSERT INTO knowledge.shared_skill_revisions (box_id, scope_id, entity_id, position, pack_name, skill_name, pack_release, review_revision)
		SELECT box_id, scope_id, entity_id, 1, 'fixture-pack', 'fixture-skill', '1.0', $5 FROM entity
	`, entityID, req.ScopeID, req.ActorID, req.OriginNodeID, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("fixture review")))); err != nil {
		t.Fatal(err)
	}
	return func() string {
		return recoveryWriterSnapshot(t, db, `
			SELECT jsonb_build_array(to_jsonb(e), to_jsonb(r))::text
			FROM knowledge.entities e JOIN knowledge.shared_skill_revisions r USING (box_id, scope_id, entity_id)
			WHERE e.entity_id = $1 AND r.position = 1`, entityID)
	}
}

func recoveryWriterRequest[T any](t *testing.T, handler http.Handler, logs *bytes.Buffer, method, path string, body []byte, correlationID string, status int) T {
	t.Helper()
	logs.Reset()
	request := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(body))
	request.Header.Set(correlation.Header, correlationID)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != status {
		t.Fatalf("%s returned %d, want %d: %s", method, recorder.Code, status, logs.String())
	}
	var result response.Envelope[T]
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.OK || result.Meta.CorrelationID != correlationID {
		t.Fatalf("%s returned an invalid success response: %v", method, err)
	}
	return result.Data
}

func assertRecoveryWriterBlob(t *testing.T, store objectstore.Store, blob *objects.Blob, content string) {
	t.Helper()
	if blob == nil {
		t.Fatal("missing blob metadata")
	}
	data, err := store.ReadVerified(t.Context(), objectstore.StoredBlob{
		HashAlgorithm: blob.HashAlgorithm, HashHex: blob.HashHex, HashURI: blob.HashURI,
		SizeBytes: blob.SizeBytes, StoragePath: blob.StoragePath,
	}, int64(len(content)))
	if err != nil || string(data) != content {
		t.Fatalf("stored bytes do not match the listed blob: %v", err)
	}
}

func assertRecoveryWriterAudit(t *testing.T, owner *sql.DB, req requestctx.Context, got objects.ObjectDetail, sourceID, correlationID string) {
	t.Helper()
	var matches bool
	if err := owner.QueryRowContext(t.Context(), `
		SELECT count(*) = 3
		   AND bool_and(e.event_level = 'audit' AND e.actor_id = $4 AND e.origin_node_id = $5
		       AND e.correlation_id IS NOT DISTINCT FROM $6 AND e.scope_id IS NOT DISTINCT FROM $7
		       AND e.payload->>'object_id' IS NOT DISTINCT FROM $1)
		   AND count(*) FILTER (WHERE e.event_type = 'object.ingested' AND r.event_id IS NULL
		       AND e.payload->>'blob_id' = $8 AND e.payload->>'hash_uri' = $9) = 1
		   AND count(*) FILTER (WHERE e.event_type = 'object.version.created' AND r.object_version_id = $2
		       AND e.payload->>'version_id' = $2 AND r.position = h.position - 1) = 1
		   AND count(*) FILTER (WHERE e.event_type = 'object.scope_linked' AND r.object_scope_link_id = $3
		       AND e.payload->>'object_scope_link_id' = $3 AND r.position = h.position) = 1
		FROM events.events e
		LEFT JOIN events.object_revision_refs r ON r.event_id = e.event_id AND r.event_type = e.event_type
		    AND r.scope_id = e.scope_id AND r.object_id = e.target_id
		LEFT JOIN events.object_revision_heads h ON h.scope_id = r.scope_id
		WHERE e.target_kind = 'object' AND e.target_id = $1
	`, got.Object.ObjectID, got.LatestVersion.ObjectVersionID, got.ScopeLinks[0].ObjectScopeLinkID,
		req.ActorID, sourceID, correlationID, req.ScopeID, got.Blob.BlobID, got.Blob.HashURI).Scan(&matches); err != nil || !matches {
		t.Fatalf("expected the accepted object audit and both matching trigger revisions: %v", err)
	}
}

func recoveryWriterWriteState(t *testing.T, db *sql.DB) string {
	t.Helper()
	return recoveryWriterSnapshot(t, db, `
		SELECT jsonb_build_object(
		    'objects', (SELECT count(*) FROM objects.objects),
		    'versions', (SELECT count(*) FROM objects.object_versions),
		    'links', (SELECT count(*) FROM objects.object_scope_links),
		    'blobs', (SELECT count(*) FROM files.blobs),
		    'locations', (SELECT count(*) FROM files.object_locations),
		    'batches', (SELECT count(*) FROM sync.batches),
		    'items', (SELECT count(*) FROM sync.batch_items),
		    'replicas', (SELECT count(*) FROM sync.replicas),
		    'events', (SELECT count(*) FROM events.events),
		    'refs', (SELECT count(*) FROM events.object_revision_refs),
		    'admissions', (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.object_version_id) FROM knowledge.pending_source_admissions a)
		)::text`)
}

func recoveryWriterSnapshot(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var snapshot string
	if err := db.QueryRowContext(t.Context(), query, args...).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
