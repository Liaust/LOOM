package knowledge

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestSearchCitationUsesSingleRetainedPagePostgres(t *testing.T) {
	db, _ := testpg.NewEmpty(t)
	rows, err := db.QueryContext(t.Context(), `SELECT `+notesCitationLocationSQL(`kc.heading`)+`
		FROM (VALUES
			(1,'{"source_locators":["page:2"]}'::jsonb,'Glasshouse notes'),
			(2,'{"source_locators":["page:2","page:3"]}'::jsonb,'Shared heading'),
			(3,'{}'::jsonb,'Document heading')) AS kc(position,metadata,heading)
		ORDER BY kc.position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []string{"page:2", "Shared heading", "Document heading"} {
		var got string
		if !rows.Next() {
			t.Fatalf("missing expected location %q (%v)", want, rows.Err())
		}
		if err := rows.Scan(&got); err != nil || got != want {
			t.Fatalf("location = %q, want %q (%v)", got, want, err)
		}
	}
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("unexpected extra location or error (%v)", rows.Err())
	}
}

func TestScopedSearchAnswersPostgres(t *testing.T) {
	db, request := testpg.New(t)
	dir := t.TempDir()
	const name, first, passageText = "brief.pdf", "Field report introduction.", "An orchid growing under glass."
	const page, locator = 83, "page:83"
	pages := make([]string, page)
	pages[0], pages[page-2], pages[page-1] = first, strings.Repeat(" ", 9<<20), passageText
	pdf := boxSourcePDF(pages)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pdf, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brief-draft.pdf"), boxSourcePDF([]string{"Draft copy."}), 0600); err != nil {
		t.Fatal(err)
	}
	f := useProjectSearchScope(searchAdmissionFixtureAt(t, db, request, path, textHashURI(string(pdf))))
	f.exec(`INSERT INTO projects.project_memberships(project_membership_id,project_id,scope_id,actor_id,role,status)
		VALUES($1,$2,$3,$4,'owner','active')`, ids.NewProjectMembershipID(), f.target.ProjectID, f.target.ScopeID, request.ActorID)
	f.exec(`UPDATE knowledge.knowledge_objects SET file_class='pdf' WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID)
	f.exec(`UPDATE files.file_metadata SET managed_source_path=$2,source_presence='present' WHERE object_id=$1`, f.fileID, path)
	f.exec(`UPDATE knowledge.knowledge_chunks SET chunk_index=2,chunk_text=$2,chunk_hash=$3,structural_path='Glasshouse notes',
		metadata=jsonb_build_object('source_locators',jsonb_build_array($4::text)) WHERE knowledge_chunk_id=$1`,
		f.ref.KnowledgeChunkID, passageText, hashChunkText(2, passageText), locator)
	pageOne := ids.NewKnowledgeChunkID()
	f.exec(`INSERT INTO knowledge.knowledge_chunks(knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,
		chunk_index,chunk_text,chunk_hash,structural_path,chunker_version,status,metadata)
		VALUES($1,$2,$3,1,$4,$5,'page:1','fixture','indexed','{"source_locators":["page:1"]}')`,
		pageOne, f.ref.KnowledgeObjectID, f.ref.KnowledgeObjectVersionID, first, hashChunkText(1, first))
	// Start from a retained, already published PDF. No indexing worker runs.
	f.exec(`INSERT INTO search.search_documents(search_document_id,source_kind,source_id,source_version_id,object_id,object_version_id,
		title,body,body_hash,tsv,index_version,metadata)
		SELECT CASE WHEN chunk_index=1 THEN $6 ELSE $7 END,'knowledge_chunk',knowledge_chunk_id,knowledge_object_version_id,$2,$3,
		$4,chunk_text,'sha256:'||encode(sha256(convert_to(chunk_text,'UTF8')),'hex'),
		to_tsvector('simple',$4 || ' ' || chunk_text),'knowledge_bm25_v1',
		jsonb_build_object('knowledge_object_id',$1::text,'source_path',$5::text,'relative_path',$4::text)
		FROM knowledge.knowledge_chunks WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, f.fileID, f.fileVersionID, name, path,
		ids.NewSearchDocumentID(), ids.NewSearchDocumentID())

	ctx := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{Origin: "explicit", BoxIDs: []string{f.target.BoxID}})
	readOriginal := func(name string) {
		t.Helper()
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		const span = 64 << 10
		entry, err := file.Stat()
		if err != nil || entry.Size() != int64(len(pdf)) || entry.Size() <= span {
			t.Fatalf("exact original path did not contain the large PDF (%v)", err)
		}
		lateBytes := make([]byte, span)
		if _, err := file.ReadAt(lateBytes, entry.Size()-span); err != nil ||
			!bytes.Equal(lateBytes, pdf[len(pdf)-span:]) || !bytes.Contains(lateBytes, []byte(passageText)) {
			t.Fatalf("exact original path did not return the expected late range (%v)", err)
		}
	}
	readOriginal(name)

	input := NotesSearchInput{Mode: NotesSearchModeLexical, ProjectID: f.target.ProjectID,
		NotesSourceRootID: f.ref.NotesSourceRootID, SourceLifecycle: SourceLifecycleFilterActive, Path: name, Limit: 10}
	query := func(label, text string) FileSearchResultSet {
		t.Helper()
		in := input
		in.Query = text
		started := time.Now()
		out, err := f.service.SearchFiles(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d results in %s", label, len(out.Results), time.Since(started).Round(time.Microsecond))
		return out
	}
	if out := query("near-miss name", "breif.pdf"); len(out.Results) != 0 {
		t.Fatal("near-miss name was returned as the exact file")
	}
	assertPage := func(out FileSearchResultSet, at string) {
		t.Helper()
		if len(out.Results) != 1 || out.Results[0].FileID != f.fileID || out.Results[0].Path != at || out.Results[0].Content != "indexed_text" ||
			!strings.Contains(out.Results[0].Excerpt, "under glass") {
			t.Fatalf("phrase did not find the correct PDF and text")
		}
		hit := out.Results[0]
		if hit.Location != locator || hit.PDFPage != page || hit.PassageFollowup == nil {
			t.Fatal("compact search lost the verified PDF page and exact passage")
		}
		if cite := hit.PassageFollowup; cite.KnowledgeChunkID != f.ref.KnowledgeChunkID ||
			cite.KnowledgeObjectVersionID != f.ref.KnowledgeObjectVersionID || cite.SourceHash != f.ref.SourceHash {
			t.Fatal("citation changed its exact source identity")
		}
	}
	chunkIdentity := func() string {
		t.Helper()
		var identity string
		if err := db.QueryRowContext(ctx, `SELECT string_agg(knowledge_chunk_id||':'||xmin::text,',' ORDER BY chunk_index)
			FROM knowledge.knowledge_chunks WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID).Scan(&identity); err != nil {
			t.Fatal(err)
		}
		return identity
	}
	priorChunks := chunkIdentity()
	assertPage(query("exact phrase", `"under glass"`), path)
	assertPage(query("repeat", `"under glass"`), path)
	assertPage(query("literal substring without whole lexemes", `"nder gla"`), path)
	if out := query("lexical miss", "volcanogenic"); len(out.Results) != 0 || !strings.Contains(out.Notice, "coverage") {
		t.Error("an empty search did not qualify index coverage")
	}
	if out := query("synonym-only paraphrase", "botanical specimen cultivated indoors"); len(out.Results) != 0 {
		t.Fatal("synonym-only paraphrase yielded an unexpected lexical hit")
	}
	if out := query("filename-only hit", "brief"); len(out.Results) != 1 || out.Results[0].Content != "metadata_only" ||
		out.Results[0].Location != "" || out.Results[0].PDFPage != 0 || out.Results[0].PassageFollowup != nil || out.Results[0].Excerpt != "" {
		t.Fatal("filename-only evidence acquired a body or passage location")
	}
	otherBox := boxregistry.WithSelection(ctx, boxregistry.ResolvedSelection{Origin: "explicit", BoxIDs: []string{ids.NewBoxID()}})
	wrongScope := input
	wrongScope.Query = `"under glass"`
	if out, err := f.service.SearchFiles(otherBox, wrongScope); err != nil || len(out.Results) != 0 {
		t.Fatalf("another Box could see the scoped search result (%v)", err)
	}

	const renamed = "greenhouse.pdf"
	newPath, uri := filepath.Join(dir, renamed), "watched-root://"+f.backendRootKey+"/"+renamed
	if err := os.Rename(path, newPath); err != nil {
		t.Fatal(err)
	}
	// Reuse the current Core revision and existing lexical rows. The fixture
	// supplies only the ordinary owner observations for the changed path.
	f.exec(`UPDATE objects.object_versions SET source_path=$2 WHERE object_version_id=$1`, f.fileVersionID, uri)
	f.exec(`UPDATE files.file_metadata SET source_path=$2,managed_source_path=$3,logical_name=$4 WHERE object_id=$1`, f.fileID, uri, newPath, renamed)
	f.exec(`UPDATE knowledge.knowledge_objects SET source_path=$2,relative_path=$3,
		metadata=jsonb_set(jsonb_set(metadata,'{synced_object,source_path}',to_jsonb($4::text)),'{synced_object,logical_name}',to_jsonb($3::text))
		WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, newPath, renamed, uri)
	f.exec(`UPDATE knowledge.knowledge_object_versions SET source_path=$2 WHERE knowledge_object_version_id=$1`, f.ref.KnowledgeObjectVersionID, newPath)
	readOriginal(renamed)
	input.Path = renamed
	assertPage(query("phrase after rename", `"under glass"`), newPath)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old path should be gone (%v)", err)
	}
	var work int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM knowledge.pipeline_runs`).Scan(&work); err != nil || work != 0 || chunkIdentity() != priorChunks {
		t.Fatalf("repeat or rename triggered work or rewrote passages (runs=%d, %v)", work, err)
	}

	saved := NotesPassageInput{KnowledgeObjectID: f.ref.KnowledgeObjectID, KnowledgeObjectVersionID: f.ref.KnowledgeObjectVersionID,
		KnowledgeChunkID: f.ref.KnowledgeChunkID, SourceHash: f.ref.SourceHash, SourceLifecycle: SourceLifecycleFilterActive}
	if p, err := f.service.GetNotesPassage(ctx, saved); err != nil || p.Text != passageText || p.PDFPage != page || p.Historical {
		t.Fatalf("exact citation did not resolve its retained text (%v)", err)
	}
	candidate := RankedNotesSearchCandidate{NotesSearchCandidate: f.ref, PassageSHA256: textHashURI(passageText)}
	checkRanking := func(want int, denyLate bool) {
		t.Helper()
		checks := 0
		page, err := f.service.AdmitRankedNotesSearchCandidates(ctx, request, f.target, []RankedNotesSearchCandidate{candidate},
			func(context.Context, requestctx.Context, NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
				checks++
				return map[string]bool{f.ref.NotesSourceRootID: !denyLate || checks == 1}, nil
			})
		if err != nil || len(page.Hits) != want || page.State != NotesSearchAdmissionChecked {
			t.Errorf("current Core guard admitted %d ranked hits, wanted %d (%v)", len(page.Hits), want, err)
			return
		}
		if denyLate && checks != 2 {
			t.Error("ranked result did not reach the late authorization check")
		}
		if want == 1 && (page.Hits[0].Citation == nil || page.Hits[0].Citation.Label != renamed+" > "+locator) {
			t.Error("ranked admission lost the current PDF path or page")
		}
	}
	checkRanking(1, false)
	checkRanking(0, true)
	f.exec(`UPDATE search.search_documents SET summary='orchid calendar',tsv=tsv || to_tsvector('simple','orchid calendar')
		WHERE source_id=$1`, f.ref.KnowledgeChunkID)
	if out := query("quoted title with incidental body word", `"orchid calendar"`); len(out.Results) != 1 ||
		out.Results[0].PDFPage != 0 || out.Results[0].Content != "metadata_only" || out.Results[0].Excerpt != "" {
		t.Fatal("a metadata phrase acquired an unrelated page destination")
	}
	f.exec(`UPDATE knowledge.knowledge_chunks SET structural_path='page:9',metadata='{}' WHERE knowledge_chunk_id=$1`, f.ref.KnowledgeChunkID)
	if out := query("page-like heading", `"under glass"`); len(out.Results) != 1 || out.Results[0].PDFPage != 0 {
		t.Fatal("a heading was treated as a verified page locator")
	}
	f.exec(`UPDATE files.file_metadata SET source_presence='missing' WHERE object_id=$1`, f.fileID)
	if out := query("phrase after withdrawal", `"under glass"`); len(out.Results) != 0 {
		t.Error("withdrawn content returned a search hit")
	}
	checkRanking(0, false)
	if _, err := f.service.GetNotesPassage(ctx, saved); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("withdrawn file returned a saved passage (%v)", err)
	}
}
