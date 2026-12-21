package searchstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestSearchOperatorCollectionWorkflowPostgres(t *testing.T) {
	coreDB, request := testpg.New(t)
	core := knowledge.NewService(coreDB)
	firstKey, original := fixtureRankableCoreSource(t, coreDB, request)
	secondKey := firstKey
	secondKey.ObjectID = ids.NewKnowledgeObjectID()
	fixtureRankableCoreDocument(t, coreDB, request, secondKey, "loom_box:"+firstKey.BoxID+":notes", "second.md", "Second Core title", "Hawthorn collection passage")
	firstKey.ProjectID = ids.NewProjectID()
	secondKey.ProjectID = firstKey.ProjectID
	root := firstKey
	root.ObjectID = ""
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := coreDB.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE scopes.scopes SET scope_type='project' WHERE scope_id=$1`, root.ScopeID)
	exec(`INSERT INTO projects.projects(project_id,project_scope_id,slug,name,owner_actor_id,created_by_actor_id,status,metadata)
	      VALUES ($1,$2,'operator-ranking','Operator Ranking',$3,$3,'active',jsonb_build_object('home_box_id',$4::text))`,
		root.ProjectID, root.ScopeID, request.ActorID, root.BoxID)
	exec(`UPDATE knowledge.notes_source_roots SET root_kind='project_notes',project_id=$2 WHERE notes_source_root_id=$1`, root.RootID, root.ProjectID)
	exec(`UPDATE knowledge.knowledge_objects SET project_id=$2 WHERE notes_source_root_id=$1`, root.RootID, root.ProjectID)
	read := func(after string, withdraw bool) OperatorPage {
		t.Helper()
		page, err := ReadOperatorPage(t.Context(), core, root, after, withdraw)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		var received OperatorPage
		if err := json.Unmarshal(wire, &received); err != nil {
			t.Fatal(err)
		}
		return received
	}
	first := read("", false)
	if len(first.Entries) != 2 || first.More || first.Source != root {
		t.Fatalf("expected the two documents under the single enrolled source, entries=%d more=%t", len(first.Entries), first.More)
	}
	byID := make(map[string]*Projection)
	for _, entry := range first.Entries {
		if entry.Projection == nil {
			t.Fatal("eligible document missing from the collection page")
		}
		byID[entry.ObjectID] = entry.Projection
	}
	if a, b := byID[firstKey.ObjectID], byID[secondKey.ObjectID]; a == nil || b == nil || a.VersionID != original.VersionID || b.RelativePath != "second.md" {
		t.Fatal("collection lost its current Core document identities")
	}
	foreign := root
	foreign.RootID = ids.NewNotesSourceRootID()
	wrongBox := root
	wrongBox.BoxID = ids.NewBoxID()
	for _, other := range []ObjectKey{foreign, wrongBox} {
		if _, err := ReadOperatorPage(t.Context(), core, other, "", false); !errors.Is(err, knowledge.ErrNotesSearchPublicationDenied) {
			t.Fatalf("foreign source released a page (%v)", err)
		}
	}
	search := fixturePassageStore(t)
	if _, err := ApplyOperatorPage(t.Context(), search, foreign, first); !errors.Is(err, ErrInvalid) {
		t.Fatalf("writer accepted another root's frame (%v)", err)
	}
	if _, err := ApplyOperatorPage(t.Context(), search, root, first); !errors.Is(err, ErrTarget) {
		t.Fatalf("production writer accepted a Core-style fixture target (%v)", err)
	}

	apply := func(t *testing.T, db *sql.DB, page OperatorPage, want int) OperatorPageReceipt {
		t.Helper()
		receipt, err := fixtureWriteOperatorPage(t, db, page)
		if err != nil || (want >= 0 && receipt.Changed != want) {
			t.Fatalf("operator page changed=%d want=%d (%v)", receipt.Changed, want, err)
		}
		return receipt
	}
	// An intentionally withdrawn root also fences eligible documents whose
	// older frame has not yet reached the writer.
	apply(t, search, read("", true), 0)
	apply(t, search, first, 0)
	assertPassageRead(t, search, firstKey, nil)
	assertPassageRead(t, search, secondKey, nil)
	first = read("", false)
	conflict := first.Entries[1]
	conflictKey := root
	conflictKey.ObjectID = conflict.ObjectID
	divergent := *conflict.Projection
	divergent.Title = "Synthetic divergent assignment"
	assertPassageWrite(t, search, mustPrepare(t, conflictKey, first.Generation, divergent), PublicationApplied)
	if receipt, err := fixtureWriteOperatorPage(t, search, first); !errors.Is(err, ErrGenerationConflict) || receipt != (OperatorPageReceipt{}) {
		t.Fatalf("partial page yielded a receipt or wrong error: %+v (%v)", receipt, err)
	}
	uncommitted := root
	uncommitted.ObjectID = first.Entries[0].ObjectID
	assertPassageRead(t, search, uncommitted, nil)
	confirmed := read("", false)
	apply(t, search, confirmed, 2)
	rows := fixturePassageRows(t, search, firstKey)
	apply(t, search, confirmed, 0) // The response can be lost after commit.
	apply(t, search, first, 0)     // Late replay cannot undo the newer page.
	started := time.Now()
	apply(t, search, read("", false), 0)
	t.Logf("unchanged two-document page: %s including Core read and writer receipt", time.Since(started).Round(time.Microsecond))
	if !reflect.DeepEqual(rows, fixturePassageRows(t, search, firstKey)) {
		t.Fatal("repeat rewrote indexed passages")
	}
	assertPassageRead(t, search, firstKey, byID[firstKey.ObjectID])
	assertPassageRead(t, search, secondKey, byID[secondKey.ObjectID])

	t.Run("pinned ranking returns both Core citations and a literal miss", func(t *testing.T) {
		ranked := fixtureRankingStore(t)
		apply(t, ranked, first, 2)
		query := RankedPassageQuery{Target: fixtureAdmissionTarget(root), RootIDs: []string{root.RootID}, Limit: 5}
		allow := func(context.Context, requestctx.Context, knowledge.NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
			return map[string]bool{root.RootID: true}, nil
		}
		check := func(text, name string) {
			t.Helper()
			query.Text = text
			result, err := searchRankedPassages(t.Context(), core, request, query, allow, fixtureRanker(ranked, ""))
			if err != nil || result.State != knowledge.NotesSearchAdmissionChecked || (len(result.Hits) == 0) != (name == "") {
				t.Fatalf("unexpected ranked response: state=%s citations=%d (%v)", result.State, len(result.Hits), err)
			}
			for _, hit := range result.Hits {
				if hit.RelativePath != name || hit.Citation == nil || !strings.Contains(hit.Citation.Label, "Core heading") {
					t.Fatal("ranked result lost its Core path or locator")
				}
			}
		}
		check("orchid", "current.md")
		check("hawthorn", "second.md")
		check("volcanogenic", "")
		exec(`UPDATE files.file_metadata SET index_policy='none' WHERE object_id=(
			SELECT canonical_file_id FROM knowledge.knowledge_objects WHERE knowledge_object_id=$1)`, secondKey.ObjectID)
		check("hawthorn", "") // Admitted against current Core, even before Search catches up.
		apply(t, ranked, read("", false), 1)
		check("hawthorn", "")
		exec(`UPDATE files.file_metadata SET index_policy='text_later' WHERE object_id=(
			SELECT canonical_file_id FROM knowledge.knowledge_objects WHERE knowledge_object_id=$1)`, secondKey.ObjectID)
	})

	// A placement move uses the same Core revision and existing Search tuples.
	exec(`UPDATE objects.object_versions SET source_path='watched-root://ranking-notes/moved.md' WHERE object_version_id=$1`, strings.TrimPrefix(original.SourceRevision, "object_version:"))
	exec(`UPDATE files.file_metadata SET source_path='watched-root://ranking-notes/moved.md',logical_name='moved.md'
		WHERE latest_version_id=$1`, strings.TrimPrefix(original.SourceRevision, "object_version:"))
	exec(`UPDATE knowledge.knowledge_objects SET source_path='/synthetic/ranking/moved.md',relative_path='moved.md',
		metadata=jsonb_set(jsonb_set(metadata,'{synced_object,source_path}','"watched-root://ranking-notes/moved.md"'),'{synced_object,logical_name}','"moved.md"')
		WHERE knowledge_object_id=$1`, firstKey.ObjectID)
	exec(`UPDATE knowledge.knowledge_object_versions SET source_path='/synthetic/ranking/moved.md' WHERE knowledge_object_version_id=$1`, original.VersionID)
	started = time.Now()
	apply(t, search, read("", false), 1)
	t.Logf("two-document page after placement move: %s including Core read and writer receipt", time.Since(started).Round(time.Microsecond))
	if !reflect.DeepEqual(rows, fixturePassageRows(t, search, firstKey)) {
		t.Fatal("placement change replaced indexed passage tuples")
	}

	// Both removal and loss of visibility are reconciled on the same path.
	exec(`UPDATE files.file_metadata SET index_policy='none' WHERE object_id=(
		SELECT canonical_file_id FROM knowledge.knowledge_objects WHERE knowledge_object_id=$1)`, secondKey.ObjectID)
	apply(t, search, read("", false), 1)
	assertPassageRead(t, search, secondKey, nil)
	apply(t, search, first, 0)
	assertPassageRead(t, search, secondKey, nil)
	exec(`UPDATE knowledge.knowledge_objects SET deleted_at=now() WHERE knowledge_object_id=$1`, firstKey.ObjectID)
	apply(t, search, read("", false), 1)
	assertPassageRead(t, search, firstKey, nil)

	// The writer's old entries can outlive their catalog row. Reconciliation
	// picks up gaps in bounded pages without crossing another owner or root.
	foreignKey := foreign
	foreignKey.ObjectID = firstKey.ObjectID
	assertPassageWrite(t, search, mustPrepare(t, foreignKey, 1, *byID[firstKey.ObjectID]), PublicationApplied)
	var orphaned []ObjectKey
	for range knowledge.SearchOperatorPageSize + 2 {
		key := root
		key.ObjectID = ids.NewKnowledgeObjectID()
		orphaned = append(orphaned, key)
		assertPassageWrite(t, search, mustPrepare(t, key, 1, *byID[firstKey.ObjectID]), PublicationApplied)
	}
	receipt := apply(t, search, read("", false), -1)
	if receipt.NextAfter == "" || receipt.Changed > knowledge.SearchOperatorPageSize {
		t.Fatal("an incomplete page had no continuation cursor")
	}
	next := apply(t, search, read(receipt.NextAfter, false), len(orphaned)-receipt.Changed)
	if next.NextAfter != "" {
		t.Fatal("completed collection advertised another page")
	}
	for _, key := range orphaned {
		assertPassageRead(t, search, key, nil)
	}
	assertPassageRead(t, search, foreignKey, byID[firstKey.ObjectID])
	apply(t, search, read("", false), 0)

	// Revoking the entire root withholds export. Explicit withdrawal remains
	// available under its old protected binding and carries no Core text.
	exec(`UPDATE projects.projects SET status='archived' WHERE project_id=$1`, root.ProjectID)
	if denied, err := ReadOperatorPage(t.Context(), core, root, "", false); !errors.Is(err, knowledge.ErrNotesSearchPublicationDenied) || len(denied.Entries) != 0 {
		t.Fatalf("revoked source exported entries (%v)", err)
	}
	assertPassageWrite(t, search, mustPrepare(t, orphaned[0], read("", true).Generation, *byID[firstKey.ObjectID]), PublicationApplied)
	apply(t, search, read("", true), 1)
	assertPassageRead(t, search, orphaned[0], nil)
	assertPassageRead(t, search, foreignKey, byID[firstKey.ObjectID])
}

func fixtureWriteOperatorPage(t *testing.T, db *sql.DB, page OperatorPage) (OperatorPageReceipt, error) {
	t.Helper()
	changes, err := page.publications(page.Source)
	if err != nil {
		return OperatorPageReceipt{}, err
	}
	tx, err := begin(t.Context(), db, false)
	if err != nil {
		return OperatorPageReceipt{}, err
	}
	defer tx.Rollback()
	version, err := openProjection(t.Context(), tx, "")
	if err != nil {
		return OperatorPageReceipt{}, err
	}
	return commitOperatorPage(t.Context(), tx, version, page, changes)
}
