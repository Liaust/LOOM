package searchstore

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

func TestRankedReaderExplicitPeerAndUnavailable(t *testing.T) {
	socket := url.QueryEscape(t.TempDir())
	dsn := "postgresql://loom_search_reader@/loom_search?port=55432&host=" + socket
	for _, invalid := range []string{
		"", "postgresql:///loom_search?port=55432&host=" + socket,
		"postgresql://loom_search_writer@/loom_search?port=55432&host=" + socket,
		"postgresql://loom_search_reader@/core?port=55432&host=" + socket,
		"postgresql://loom_search_reader@/loom_search?host=" + socket,
		"postgresql://loom_search_reader@/loom_search?port=55432&host=localhost",
		dsn + "&host=localhost", dsn + "&service=fixture",
	} {
		if reader, err := OpenRankedReader(invalid); !errors.Is(err, ErrTarget) || reader != nil {
			t.Fatalf("invalid peer binding accepted: %v", err)
		}
	}
	t.Setenv("PGSERVICE", "synthetic")
	if reader, err := OpenRankedReader(dsn); !errors.Is(err, ErrTarget) || reader != nil {
		t.Fatal("a PostgreSQL service profile can affect the reader binding")
	}
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGPASSWORD", "synthetic")
	reader, err := OpenRankedReader(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	if reader.db.Stats().OpenConnections != 0 {
		t.Fatal("construction opened a Search connection")
	}

	key := fixtureKey()
	key.BoxID = "box_example"
	query := RankedPassageQuery{Target: fixtureAdmissionTarget(key), RootIDs: []string{key.RootID}, Text: "orchid", Limit: 1}
	req := requestctx.Context{ActorID: ids.NewActorID(), OriginNodeID: ids.NewNodeID(), ScopeID: key.ScopeID}
	allow := func(context.Context, requestctx.Context, knowledge.NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		return map[string]bool{key.RootID: true}, nil
	}
	admit := func(context.Context, []knowledge.RankedNotesSearchCandidate) (knowledge.NotesSearchAdmissionPage, error) {
		t.Fatal("unavailable Search reached Core candidate admission")
		return knowledge.NotesSearchAdmissionPage{}, nil
	}
	page, err := reader.Search(t.Context(), req, query, allow, admit)
	if err != nil || page.State != knowledge.NotesSearchAdmissionUnavailable || len(page.Hits) != 0 {
		t.Fatalf("unavailable Search returned %+v (%v)", page, err)
	}
}
