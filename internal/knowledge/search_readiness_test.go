package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/testpg"
)

func TestSearchReadinessMissingBM25DoesNotOpenProjection(t *testing.T) {
	db, _ := testpg.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE knowledge.notes_bm25_documents IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	service := NewService(db, WithNotesSearchBackend(NotesSearchBackendBM25))
	result, err := service.SearchNotes(ctx, NotesSearchInput{Query: "readiness fixture", Mode: NotesSearchModeLexical})
	if !errors.Is(err, ErrNotesBM25Unavailable) || result.Results != nil {
		t.Fatalf("expected unavailable before opening the locked projection: %+v %v", result, err)
	}
}

func TestSearchReadinessProbesOnlyOnBM25Demand(t *testing.T) {
	_, url, _ := testpg.NewWithURL(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	trace := &searchReadinessTrace{}
	cfg.Tracer = trace
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	for _, tc := range []struct {
		name, backend, query, mode string
		wantProbes                 int
	}{
		{"native", NotesSearchBackendNative, "readiness fixture", NotesSearchModeLexical, 0},
		{"literal", NotesSearchBackendBM25, "source.md", NotesSearchModeLexical, 0},
		{"semantic only", NotesSearchBackendBM25, "readiness fixture", NotesSearchModeSemantic, 0},
		{"lexical BM25", NotesSearchBackendBM25, "readiness fixture", NotesSearchModeLexical, 1},
		{"hybrid with lexical lane", NotesSearchBackendBM25, "readiness fixture", NotesSearchModeHybrid, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := NewService(db, WithNotesSearchBackend(tc.backend))
			input := NotesSearchInput{Query: tc.query, Mode: tc.mode, RequireCurrent: true, SourceLifecycle: SourceLifecycleFilterAll}
			for range 2 {
				before := trace.probes
				result, err := service.SearchNotes(t.Context(), input)
				if tc.wantProbes == 0 && err != nil {
					t.Fatal(err)
				}
				if tc.wantProbes > 0 && (!errors.Is(err, ErrNotesBM25Unavailable) || result.Results != nil) {
					t.Fatalf("expected unavailable instead of lexical fallback: %+v %v", result, err)
				}
				if got := trace.probes - before; got != tc.wantProbes || trace.outsideTx {
					t.Fatalf("probes=%d want=%d outside transaction=%t", got, tc.wantProbes, trace.outsideTx)
				}
			}
		})
	}
}

type searchReadinessTrace struct {
	probes    int
	outsideTx bool
}

func (trace *searchReadinessTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == notesBM25ReadinessSQL {
		trace.probes++
		trace.outsideTx = trace.outsideTx || conn.PgConn().TxStatus() != 'T'
	}
	return ctx
}

func (*searchReadinessTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestSearchReadinessProbeTimeoutAndCancellation(t *testing.T) {
	db, _ := testpg.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE pg_catalog.pg_extension IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want error
	}{
		{"probe deadline", ErrNotesBM25Unavailable},
		{"request deadline", context.DeadlineExceeded},
		{"request cancellation", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			request := ctx
			switch tc.want {
			case context.DeadlineExceeded:
				var end context.CancelFunc
				request, end = context.WithTimeout(ctx, notesBM25ReadinessTimeout/2)
				defer end()
			case context.Canceled:
				var stop context.CancelFunc
				request, stop = context.WithCancel(ctx)
				stop()
			}
			if err := requireNotesBM25(request, tx); !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestSearchReadinessExactAndFilenameReads(t *testing.T) {
	db, _ := testpg.New(t)
	fixture := declarationEnrollmentOn(t, db)
	fixture.report(fixture.analysis.Report.WatchedRoots[0])
	fixture.correlate(t)
	root := fixture.reconcile(t, SourceRootStatusActive)
	ctx := t.Context()
	fileID := ids.NewObjectID()
	path := filepath.Join(root.SourcePath, "source.md")
	if _, err := db.ExecContext(ctx, `INSERT INTO objects.objects(object_id,object_type,name,state_class,status)
 VALUES($1,'file','source.md','canonical','active')`, fileID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO files.file_metadata(object_id,logical_name,managed_source_path,source_node_id,source_presence,index_policy)
 VALUES($1,'source.md',$2,$3,'present','metadata_only')`, fileID, path, root.NodeID); err != nil {
		t.Fatal(err)
	}
	service := NewService(db, WithNotesSearchBackend(NotesSearchBackendBM25), WithFileSourceReader(currentTextReader{"fixture content"}))
	filename := ParseNotesSearchInput(`"source"`)
	filename.Mode = NotesSearchModeLexical
	result, err := service.SearchFiles(ctx, filename)
	if err != nil || len(result.Results) != 1 || result.Results[0].FileID != fileID || result.Results[0].Content != "metadata_only" {
		t.Fatalf("filename search did not return the metadata-only file: %+v %v", result, err)
	}
	result, err = service.SearchFiles(ctx, NotesSearchInput{Query: "source", Mode: NotesSearchModeLexical})
	if !errors.Is(err, ErrNotesBM25Unavailable) || result.Results != nil {
		t.Fatalf("content search silently returned filename results: %+v %v", result, err)
	}
	read, err := service.ReadFile(ctx, FileReadInput{Ref: fileID})
	if err != nil || read.Text != "fixture content" {
		t.Fatalf("exact read failed: %+v %v", read, err)
	}
	excluded := boxregistry.WithSelection(ctx, boxregistry.ResolvedSelection{BoxIDs: []string{"another-fixture-box"}})
	result, err = service.SearchFiles(excluded, filename)
	if err != nil || len(result.Results) != 0 {
		t.Fatalf("filename search exposed an unselected Box: %+v %v", result, err)
	}
	read, err = service.ReadFile(excluded, FileReadInput{Ref: fileID})
	if err == nil || read.Text != "" {
		t.Fatalf("exact read exposed an unselected Box: %+v %v", read, err)
	}
}

func TestSearchReadinessEngineErrorsAreSafe(t *testing.T) {
	engineError := &pgconn.PgError{Code: "XX000", Message: "synthetic backend detail"}
	if err := notesBM25ReadError(t.Context(), engineError); err != ErrNotesBM25Unavailable {
		t.Fatalf("unsafe or unclassified engine error: %v", err)
	}
	if err := notesBM25ReadError(t.Context(), sql.ErrConnDone); err != sql.ErrConnDone {
		t.Fatalf("connection failure was misclassified: %v", err)
	}
}
