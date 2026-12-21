package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/testpg"
)

func TestInteractiveFileSearchPostgres(t *testing.T) {
	db, dsn, request := testpg.NewWithURL(t)
	f := searchAdmissionFixtureOn(t, db, request)
	const body = "An orchid growing under glass."
	f.exec(`UPDATE knowledge.knowledge_chunks SET chunk_text=$2,chunk_hash=$3 WHERE knowledge_chunk_id=$1`,
		f.ref.KnowledgeChunkID, body, hashChunkText(1, body))
	f.exec(`UPDATE files.file_metadata SET managed_source_path=$2,source_presence='present' WHERE object_id=$1`, f.fileID, f.sourcePath)
	// Supply an already published synthetic document through the current
	// projection shape. The search calls exercise reads only.
	f.exec(`INSERT INTO search.search_documents(search_document_id,source_kind,source_id,source_version_id,object_id,object_version_id,
		title,body,body_hash,tsv,index_version,metadata)
		VALUES($1,'knowledge_chunk',$2,$3,$4,$5,'Current Core title',$6,$7,
			to_tsvector('simple','current.md Current Core title '||$6),'knowledge_bm25_v1',
			jsonb_build_object('knowledge_object_id',$8::text,'source_path',$9::text,'relative_path','current.md'))`,
		ids.NewSearchDocumentID(), f.ref.KnowledgeChunkID, f.ref.KnowledgeObjectVersionID, f.fileID, f.fileVersionID,
		body, textHashURI(body), f.ref.KnowledgeObjectID, f.sourcePath)

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	trace := &interactiveSearchCancelTrace{}
	cfg.Tracer = trace
	readDB := stdlib.OpenDB(*cfg)
	defer readDB.Close()
	readDB.SetMaxOpenConns(1)
	s := NewService(readDB, WithNotesSearchBackend(NotesSearchBackendNative))
	input := NotesSearchInput{Mode: NotesSearchModeLexical, SourceNodeKey: request.OriginNodeKey,
		SourceLifecycle: SourceLifecycleFilterActive, Limit: 30}
	check := func(ctx context.Context, label, query, path, content string) {
		t.Helper()
		trace.timings = nil
		searchInput := input
		searchInput.Query, searchInput.Path = query, path
		started := time.Now()
		out, err := s.SearchFiles(ctx, searchInput)
		if err != nil || out.Mode != NotesSearchModeLexical {
			t.Fatalf("%s: unexpected search mode or error (%s, %v)", label, out.Mode, err)
		}
		t.Logf("%s: %d results in %s", label, len(out.Results), time.Since(started).Round(time.Microsecond))
		if label == "unquoted body" || strings.HasPrefix(label, "quoted") {
			t.Logf("  SQL: %v", trace.timings)
		}
		if content == "" {
			if len(out.Results) != 0 {
				t.Fatalf("%s: expected no result", label)
			}
			return
		}
		if len(out.Results) != 1 || out.Results[0].FileID != f.fileID || out.Results[0].Path != f.sourcePath || out.Results[0].Content != content {
			t.Fatalf("%s: current file or match attribution changed", label)
		}
		excerpt := out.Results[0].Excerpt
		if (content == "metadata_only" && excerpt != "") || (content == "indexed_text" && !strings.Contains(excerpt, "under glass")) {
			t.Fatalf("%s: excerpt does not match the evidence", label)
		}
	}
	ctx := t.Context()
	check(ctx, "short pathname hit", "current", "", "metadata_only")
	check(ctx, "repeated pathname hit", "current", "", "metadata_only")
	check(ctx, "unquoted body", "under glass", "", "indexed_text")
	check(ctx, "quoted body", `"under glass"`, "", "indexed_text")
	check(ctx, "quoted body on repeat", `"under glass"`, "", "indexed_text")
	check(ctx, "quoted body with exact path", `"under glass"`, "current.md", "indexed_text")
	check(ctx, "quoted body in physical folder", `"under glass"`, filepath.Dir(f.sourcePath), "indexed_text")
	check(ctx, "physical folder boundary", `"under glass"`, filepath.Dir(f.sourcePath)+"-elsewhere", "")
	check(ctx, "quoted punctuation hit", `"under glass."`, "", "indexed_text")
	check(ctx, "quoted punctuation miss", `"under glass!"`, "", "")
	check(ctx, "quoted miss", `"glass under"`, "", "")
	check(ctx, "different path", `"under glass"`, "elsewhere.md", "")
	check(ctx, "synonym-only paraphrase", "botanical specimen cultivated indoors", "", "")
	check(ctx, "literal miss", "volcanogenic", "", "")

	tx, err := readDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, setting := range []string{"8", "2"} {
		if _, err := tx.ExecContext(ctx, `SELECT set_config('join_collapse_limit',$1,true)`, setting); err != nil {
			t.Fatal(err)
		}
		idsJSON := `["` + f.ref.KnowledgeObjectID + `"]`
		admitted, err := s.loadNotesVisibleObjectIDs(ctx, NotesSearchInput{readTx: tx, candidateObjectIDsJSON: idsJSON})
		if err != nil || admitted != idsJSON {
			t.Fatalf("exact admission changed under planner setting %s (%v)", setting, err)
		}
		var restored string
		if err := tx.QueryRowContext(ctx, `SHOW join_collapse_limit`).Scan(&restored); err != nil || restored != setting {
			t.Fatalf("admission left a planner setting changed: got %s want %s (%v)", restored, setting, err)
		}
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	superseded, cancel := context.WithCancel(ctx)
	defer cancel()
	trace.cancelCandidateQuery = cancel
	input.Query = "orchid"
	if out, err := s.SearchFiles(superseded, input); !trace.canceled || !errors.Is(err, context.Canceled) || len(out.Results) != 0 {
		t.Fatalf("superseded query reached a result (%v)", err)
	}
	check(ctx, "second query after cancellation", "orchid", "", "indexed_text")
	trace.beforeCommit = func() {
		f.exec(`UPDATE files.file_metadata SET index_policy='private_no_index' WHERE object_id=$1`, f.fileID)
	}
	check(ctx, "visibility withdrawn during search", "orchid", "", "")
	if trace.beforeCommit != nil {
		t.Fatal("withdrawal did not race the search snapshot")
	}
	check(ctx, "repeat after visibility changes", "orchid", "", "")
}

func TestFileSearchScopesCurrentPhysicalFolderBeforeRankingPostgres(t *testing.T) {
	db, request := testpg.New(t)
	for _, fixture := range []struct{ original, physical, body string }{
		{"/synthetic/Box/Documents/report.pdf", "/synthetic/Storage/Filed/report.pdf", "Orchid growing under glass."},
		{"/synthetic/Storage/Filed/decoy.pdf", "/synthetic/Storage/Filed-other/decoy.pdf", "Orchid orchid orchid orchid."},
	} {
		key := strings.TrimSuffix(filepath.Base(fixture.original), ".pdf")
		f := searchAdmissionFixtureWithRoot(t, db, request, fixture.original, textHashURI(fixture.body), key, key)
		f.exec(`UPDATE files.file_metadata SET managed_source_path=$2,source_presence='present' WHERE object_id=$1`, f.fileID, fixture.physical)
		f.exec(`UPDATE knowledge.knowledge_chunks SET chunk_text=$2,chunk_hash=$3 WHERE knowledge_chunk_id=$1`,
			f.ref.KnowledgeChunkID, fixture.body, hashChunkText(1, fixture.body))
		f.exec(`INSERT INTO search.search_documents(search_document_id,source_kind,source_id,source_version_id,object_id,object_version_id,
		 title,body,body_hash,tsv,index_version,metadata)
		 VALUES($1,'knowledge_chunk',$2,$3,$4,$5,'Fixture report',$6,$7,to_tsvector('simple',$6),'knowledge_bm25_v1',
		 jsonb_build_object('knowledge_object_id',$8::text,'source_path',$9::text,'relative_path',$10::text))`,
			ids.NewSearchDocumentID(), f.ref.KnowledgeChunkID, f.ref.KnowledgeObjectVersionID, f.fileID, f.fileVersionID,
			fixture.body, textHashURI(fixture.body), f.ref.KnowledgeObjectID, fixture.original, filepath.Base(fixture.original))
	}
	s := NewService(db, WithNotesSearchBackend(NotesSearchBackendNative))
	input := NotesSearchInput{Query: "orchid", Mode: NotesSearchModeLexical, SourceLifecycle: SourceLifecycleFilterAll, Limit: 1}
	out, err := s.SearchFiles(t.Context(), input)
	if err != nil || len(out.Results) != 1 || out.Results[0].Path != "/synthetic/Storage/Filed-other/decoy.pdf" {
		t.Fatalf("expected the stronger out-of-scope hit before applying the folder: %+v (%v)", out, err)
	}
	input.Path = "/synthetic/Storage/Filed"
	out, err = s.SearchFiles(t.Context(), input)
	if err != nil || out.Limit != 1 || len(out.Results) != 1 || out.Results[0].Path != input.Path+"/report.pdf" ||
		out.Results[0].Content != "indexed_text" || out.Results[0].Lifecycle != "active" {
		t.Fatalf("expected the current in-scope file, independent of lifecycle: %+v (%v)", out, err)
	}
}

type interactiveSearchCancelTrace struct {
	cancelCandidateQuery context.CancelFunc
	beforeCommit         func()
	canceled             bool
	timings              []string
	statement            string
	started              time.Time
}

func (trace *interactiveSearchCancelTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.started = time.Now()
	trace.statement = "other"
	switch {
	case strings.Contains(data.SQL, "candidate_pool AS MATERIALIZED"):
		trace.statement = "candidates"
	case strings.Contains(data.SQL, "LIMIT 201) scoped"):
		trace.statement = "scope probe"
	case strings.Contains(data.SQL, "visible_objects AS MATERIALIZED"):
		trace.statement = "hydration"
	case strings.Contains(data.SQL, "files.file_metadata f JOIN objects.objects o"):
		trace.statement = "file metadata"
	case strings.Contains(data.SQL, "exact_files AS MATERIALIZED"):
		trace.statement = "final access"
	}
	if trace.beforeCommit != nil && data.SQL == "commit" {
		beforeCommit := trace.beforeCommit
		trace.beforeCommit = nil
		beforeCommit()
	}
	if trace.cancelCandidateQuery != nil && strings.Contains(data.SQL, "candidate_pool AS MATERIALIZED") {
		trace.canceled = true
		trace.cancelCandidateQuery()
		trace.cancelCandidateQuery = nil
	}
	return ctx
}

func (trace *interactiveSearchCancelTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	if trace.statement != "other" {
		trace.timings = append(trace.timings, trace.statement+"="+time.Since(trace.started).Round(time.Microsecond).String())
	}
}
