package searchstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestSearchStoreRankingReturnsOnlyCurrentCoreCitations(t *testing.T) {
	search := fixtureRankingStore(t)
	coreDB, request := testpg.New(t)
	core := knowledge.NewService(coreDB)
	key, projection := fixtureRankableCoreSource(t, coreDB, request)
	assertPassageWrite(t, search, mustPrepare(t, key, 1, projection), PublicationApplied)
	// The second root matches, but authority initially grants only the first.
	hiddenKey := key
	hiddenKey.RootID, hiddenKey.ObjectID = ids.NewNotesSourceRootID(), ids.NewKnowledgeObjectID()
	hidden := fixtureProjection()
	hidden.Chunks[0].Text = "orchid orchid orchid orchid"
	assertPassageWrite(t, search, mustPrepare(t, hiddenKey, 1, hidden), PublicationApplied)

	query := RankedPassageQuery{
		Target: fixtureAdmissionTarget(key), RootIDs: []string{key.RootID, hiddenKey.RootID, key.RootID},
		Text: "orchid", Limit: 2,
	}
	wantRoots := []string{key.RootID, hiddenKey.RootID}
	rank := fixtureRanker(search, "")
	t.Run("admit ordered references using current Core metadata", func(t *testing.T) {
		callCount := 0
		authorize := func(ctx context.Context, req requestctx.Context, target knowledge.NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
			if req != request || target != query.Target || !slices.Equal(roots, wantRoots) {
				t.Fatal("authority received the wrong request or proposals")
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("ranking authority is unbounded")
			}
			callCount++
			return map[string]bool{key.RootID: true}, nil
		}
		page, err := searchRankedPassages(t.Context(), core, request, query, authorize, rank)
		if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 2 || callCount != 3 {
			t.Fatalf("admission returned %s with %d hits and %d authority calls: %v", page.State, len(page.Hits), callCount, err)
		}
		want := make([]string, len(projection.Chunks))
		for i, chunk := range projection.Chunks {
			want[i] = chunk.ID
		}
		if fixturePassageRows(t, search, key)[0][0] > fixturePassageRows(t, search, key)[1][0] {
			slices.Reverse(want)
		}
		for i, hit := range page.Hits {
			if hit.Title != "Current Core title" || hit.RelativePath != "current.md" ||
				hit.Kind != knowledge.NotesSearchAdmissionCitation ||
				hit.Reference != fixtureCandidate(key, projection, want[i]) ||
				hit.Citation == nil || hit.Citation.SourceRef != key.ObjectID+"#"+want[i] ||
				hit.Citation.Label != "current.md > Core heading" {
				t.Fatalf("unexpected Core citation at position %d: %+v", i, hit)
			}
		}
		wire, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range []string{"Replica title", "Replica locator", "replica.md", "Orchid", "Core fixture body",
			hiddenKey.RootID, "\"score\"", "\"count\"", "\"timing\"", "passage_sha256",
			fixtureRankedCandidate(key, projection, projection.Chunks[0]).PassageSHA256} {
			if strings.Contains(string(wire), private) {
				t.Fatalf("returned private field %q", private)
			}
		}
	})

	for _, revokeAt := range []int{2, 3} {
		t.Run(fmt.Sprintf("root grant revoked at check %d", revokeAt), func(t *testing.T) {
			calls := 0
			authorize := func(_ context.Context, _ requestctx.Context, _ knowledge.NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
				if !slices.Equal(roots, wantRoots) {
					t.Fatal("authority proposals changed")
				}
				calls++
				return map[string]bool{key.RootID: calls < revokeAt, hiddenKey.RootID: calls > 1}, nil
			}
			checkRank := func(ctx context.Context, q RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
				if !slices.Equal(q.RootIDs, []string{key.RootID}) {
					t.Fatal("ranker received a root outside the initial grant")
				}
				return rank(ctx, q)
			}
			page, err := searchRankedPassages(t.Context(), core, request, query, authorize, checkRank)
			if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 0 || calls != revokeAt {
				t.Fatalf("revoked search returned %s with %d hits after %d checks: %v", page.State, len(page.Hits), calls, err)
			}
		})
	}

	allow := func(_ context.Context, _ requestctx.Context, _ knowledge.NotesSearchAdmissionTarget, _ []string) (map[string]bool, error) {
		return map[string]bool{key.RootID: true}, nil
	}
	t.Run("Core passed as Search returns unavailable", func(t *testing.T) {
		page, err := SearchRankedPassages(t.Context(), coreDB, core, request, query, allow)
		if err != nil || page.State != knowledge.NotesSearchAdmissionUnavailable || len(page.Hits) != 0 {
			t.Fatalf("wrong target returned %s, error %v", page.State, err)
		}
	})
	t.Run("authority unavailable after a miss", func(t *testing.T) {
		miss := query
		miss.Text = "unmatchedword"
		calls := 0
		fail := func(ctx context.Context, req requestctx.Context, target knowledge.NotesSearchAdmissionTarget, roots []string) (map[string]bool, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("private authority failure")
			}
			return allow(ctx, req, target, roots)
		}
		page, err := searchRankedPassages(t.Context(), core, request, miss, fail, rank)
		if err != nil || page.State != knowledge.NotesSearchAdmissionUnavailable || len(page.Hits) != 0 {
			t.Fatalf("failed authority returned %s, error %v", page.State, err)
		}
	})
	t.Run("cancel during ranking", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cancelRank := func(ctx context.Context, q RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
			refs, err := rank(ctx, q)
			cancel()
			return refs, err
		}
		page, err := searchRankedPassages(ctx, core, request, query, allow, cancelRank)
		if !errors.Is(err, context.Canceled) || len(page.Hits) != 0 {
			t.Fatalf("canceled rank returned %s, error %v", page.State, err)
		}
	})
	t.Run("stale publication in Search", func(t *testing.T) {
		_, err := coreDB.ExecContext(t.Context(), `
INSERT INTO knowledge.knowledge_object_versions
    (knowledge_object_version_id,knowledge_object_id,version_number,source_hash,source_revision,source_path)
SELECT $1,knowledge_object_id,version_number+1,source_hash,'synthetic:new-custody',source_path
FROM knowledge.knowledge_object_versions WHERE knowledge_object_version_id=$2`,
			ids.NewKnowledgeObjectVersionID(), projection.VersionID)
		if err != nil {
			t.Fatal(err)
		}
		page, err := searchRankedPassages(t.Context(), core, request, query, allow, rank)
		if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 0 {
			t.Fatalf("stale publication returned %s with %d hits: %v", page.State, len(page.Hits), err)
		}
	})
}

func TestSearchStoreRankingRequiresCurrentCoreText(t *testing.T) {
	search := fixtureRankingStore(t)
	coreDB, request := testpg.New(t)
	core := knowledge.NewService(coreDB)
	key, projection := fixtureRankableCoreSource(t, coreDB, request)
	projection.Chunks = projection.Chunks[:1]
	chunk := projection.Chunks[0]
	query := RankedPassageQuery{
		Target: fixtureAdmissionTarget(key), RootIDs: []string{key.RootID}, Text: "orchid", Limit: 1,
	}
	allow := func(_ context.Context, _ requestctx.Context, _ knowledge.NotesSearchAdmissionTarget, _ []string) (map[string]bool, error) {
		return map[string]bool{key.RootID: true}, nil
	}
	rank := fixtureRanker(search, "")

	cases := []struct {
		name, text, queryText string
	}{
		{"replica-only term", "Orchid lichen", "lichen"},
		{"Unicode normalization", "Orchid cafe\u0301\nwith two  spaces", "orchid"},
		{"case", "orchid café\nwith two  spaces", "orchid"},
		{"whitespace", "Orchid café\nwith two spaces", "orchid"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			projection.Chunks[0].Text = tc.text
			assertPassageWrite(t, search, mustPrepare(t, key, int64(i+1), projection), PublicationApplied)
			q := query
			q.Text = tc.queryText
			checkedRank := func(ctx context.Context, q RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
				refs, err := rank(ctx, q)
				if err != nil || !slices.Equal(refs, []knowledge.RankedNotesSearchCandidate{fixtureRankedCandidate(key, projection, projection.Chunks[0])}) {
					t.Fatalf("expected the altered replica body to rank, got %d references: %v", len(refs), err)
				}
				return refs, nil
			}
			page, err := searchRankedPassages(t.Context(), core, request, q, allow, checkedRank)
			if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 0 {
				t.Fatalf("altered replica body returned %s with %d citations: %v", page.State, len(page.Hits), err)
			}
		})
	}

	projection.Chunks[0] = chunk
	assertPassageWrite(t, search, mustPrepare(t, key, int64(len(cases)+1), projection), PublicationApplied)
	for _, missing := range []string{"digest", "chunk ID"} {
		t.Run("missing "+missing, func(t *testing.T) {
			incompleteRank := func(ctx context.Context, q RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
				refs, err := rank(ctx, q)
				if err != nil || len(refs) != 1 {
					t.Fatalf("expected a rank before removing proof, got %d references: %v", len(refs), err)
				}
				if missing == "digest" {
					refs[0].PassageSHA256 = ""
				} else {
					refs[0].KnowledgeChunkID = ""
				}
				return refs, nil
			}
			page, err := searchRankedPassages(t.Context(), core, request, query, allow, incompleteRank)
			if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 0 {
				t.Fatalf("incomplete proof returned %s with %d hits: %v", page.State, len(page.Hits), err)
			}
		})
	}

	t.Run("Core body replaced after Search recheck", func(t *testing.T) {
		replaceCoreText := func(ctx context.Context, q RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
			refs, err := rank(ctx, q)
			if err != nil || len(refs) != 1 {
				t.Fatalf("expected a rank before replacement, got %d references: %v", len(refs), err)
			}
			// Preserve the index-prefixed chunk hash and all identity metadata.
			_, err = coreDB.ExecContext(ctx, `UPDATE knowledge.knowledge_chunks SET chunk_text=$2 WHERE knowledge_chunk_id=$1`,
				chunk.ID, "Core fixture body")
			return refs, err
		}
		page, err := searchRankedPassages(t.Context(), core, request, query, allow, replaceCoreText)
		if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 0 {
			t.Fatalf("replaced Core body returned %s with %d citations: %v", page.State, len(page.Hits), err)
		}
		plain := []knowledge.NotesSearchCandidate{fixtureCandidate(key, projection, chunk.ID)}
		page, err = core.AdmitNotesSearchCandidates(t.Context(), request, query.Target, plain, allow)
		if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 1 ||
			page.Hits[0].Kind != knowledge.NotesSearchAdmissionCitation {
			t.Fatalf("legacy exact admission returned %s with %d citations: %v", page.State, len(page.Hits), err)
		}
	})
}

// Seed the minimum synced source and current custody evidence used by Core's
// admission API. The Search projection deliberately has different display text.
func fixtureRankableCoreSource(t *testing.T, db *sql.DB, request requestctx.Context) (ObjectKey, Projection) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	key := fixtureKey()
	scopeKey := "loom_box:" + key.BoxID + ":notes"
	exec(`INSERT INTO scopes.scopes(scope_id,scope_type,scope_key,slug,display_name,home_node_id,status,metadata)
VALUES ($1,'box_area',$2,'ranking-notes','Ranking Notes',$3,'active',
jsonb_build_object('box_id',$4::text,'box_area','notes','owner_node_id',$3::text,'owner_node_key',$5::text))`,
		key.ScopeID, scopeKey, request.OriginNodeID, key.BoxID, request.OriginNodeKey)
	exec(`INSERT INTO knowledge.notes_source_roots(notes_source_root_id,root_kind,node_id,node_key,backend_root_key,source_path,root_relative_path,metadata)
VALUES ($1,'box_notes',$2,$3,'ranking-notes','/synthetic/ranking','notes',jsonb_build_object('box_id',$4::text))`,
		key.RootID, request.OriginNodeID, request.OriginNodeKey, key.BoxID)
	return key, fixtureRankableCoreDocument(t, db, request, key, scopeKey, "current.md", "Current Core title", "Orchid café\nwith two  spaces")
}

func fixtureRankableCoreDocument(t *testing.T, db *sql.DB, request requestctx.Context, key ObjectKey, scopeKey, name, title, body string) Projection {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	file, version, replica := ids.NewObjectID(), ids.NewObjectVersionID(), ids.NewReplicaID()
	p := fixtureProjection()
	p.SourceRevision = "object_version:" + version
	p.SourceHash = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("Core fixture body")))
	p.Title, p.RelativePath = "Replica title", "replica.md"
	p.Chunks[0].Text, p.Chunks[0].Locator = body, "Replica locator"
	p.Chunks = append(p.Chunks, Chunk{ID: ids.NewKnowledgeChunkID(), Text: body, Locator: "Replica locator"})
	slices.SortFunc(p.Chunks, func(a, b Chunk) int { return strings.Compare(a.ID, b.ID) })

	sourceURI := "watched-root://ranking-notes/" + name
	sourcePath := "/synthetic/ranking/" + name
	exec(`INSERT INTO objects.objects(object_id,object_type,name,home_scope_id,state_class,status)
VALUES ($1,'file',$3,$2,'canonical','active')`, file, key.ScopeID, name)
	exec(`INSERT INTO objects.object_versions(object_version_id,object_id,version_number,content_hash,source_node_id,source_path,status)
VALUES ($1,$2,1,$3,$4,$5,'active')`, version, file, p.SourceHash, request.OriginNodeID, sourceURI)
	exec(`INSERT INTO files.file_metadata(object_id,logical_name,source_node_id,source_path,latest_version_id,index_policy)
VALUES ($1,$5,$2,$3,$4,'text_later')`, file, request.OriginNodeID, sourceURI, version, name)
	exec(`INSERT INTO objects.object_scope_links(object_scope_link_id,object_id,scope_id,relationship_type)
VALUES ($1,$2,$3,'primary')`, ids.NewObjectScopeLinkID(), file, key.ScopeID)
	exec(`INSERT INTO sync.replicas(replica_id,replicated_kind,replicated_id,source_node_id,replica_node_id,replica_mode,freshness_state,storage_ref)
VALUES ($1,'object_version',$2,$3,$3,'main_snapshot','fresh',$4)`, replica, version, request.OriginNodeID, p.SourceHash)
	exec(`INSERT INTO knowledge.knowledge_objects(knowledge_object_id,notes_source_root_id,source_node_id,source_node_key,
source_path,relative_path,title,file_class,source_hash,source_revision,canonical_file_id,metadata)
VALUES ($1,$2,$3,$4,$5,$13,$14,'markdown',$6,$7,$8,
jsonb_build_object('source_root',jsonb_build_object('source_path','/synthetic/ranking','root_relative_path','notes'),
'synced_object',jsonb_build_object('object_id',$8::text,'object_version_id',$9::text,'replica_id',$10::text,
'scope_key',$11::text,'source_path',$12::text,'logical_name',$13::text)))`,
		key.ObjectID, key.RootID, request.OriginNodeID, request.OriginNodeKey, sourcePath,
		p.SourceHash, p.SourceRevision, file, version, replica, scopeKey, sourceURI, name, title)
	exec(`INSERT INTO knowledge.knowledge_object_versions(knowledge_object_version_id,knowledge_object_id,version_number,source_hash,source_revision,source_path)
VALUES ($1,$2,1,$3,$4,$5)`, p.VersionID, key.ObjectID, p.SourceHash, p.SourceRevision, sourcePath)
	for i, chunk := range p.Chunks {
		index := i + 1
		hash := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(fmt.Sprintf("%d\n%s", index, chunk.Text))))
		exec(`INSERT INTO knowledge.knowledge_chunks(knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,
chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status,indexed_at)
VALUES ($1,$2,$3,$4,$5,$6,'Core heading','fixture','indexed',now())`, chunk.ID, key.ObjectID, p.VersionID, index, chunk.Text, hash)
	}
	exec(`UPDATE knowledge.knowledge_objects SET lexical_version_id=$2,lexical_published_at=now() WHERE knowledge_object_id=$1`,
		key.ObjectID, p.VersionID)
	return p
}
