package knowledge

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/testpg"
)

type fileReferenceBatchFixture struct {
	*declarationEnrollmentDBFixture
	t            *testing.T
	root         SourceRoot
	scope, boxID string
}

func newFileReferenceBatchFixture(t *testing.T) *fileReferenceBatchFixture {
	t.Helper()
	db, _ := testpg.New(t)
	enrollment := declarationEnrollmentOn(t, db)
	enrollment.report(enrollment.analysis.Report.WatchedRoots[0])
	enrollment.correlate(t)
	root := enrollment.reconcile(t, SourceRootStatusActive)
	f := &fileReferenceBatchFixture{declarationEnrollmentDBFixture: enrollment, t: t, root: root, scope: ids.NewScopeID(), boxID: ids.NewBoxID()}
	f.exec(`INSERT INTO scopes.scopes(scope_id,scope_type,scope_key,slug,display_name,home_node_id,status)
 VALUES($1,'box_area','fixture:filename','filename-fixture','Filename fixture',$2,'active')`, f.scope, root.NodeID)
	f.exec(`UPDATE projects.projects SET metadata=metadata||jsonb_build_object('home_box_id',$2::text) WHERE project_id=$1`,
		root.ProjectID, f.boxID)
	return f
}

func (f *fileReferenceBatchFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fileReferenceBatchFixture) addBoxRoot(sourcePath, boxID, suffix string) SourceRoot {
	f.t.Helper()
	root := SourceRoot{NotesSourceRootID: ids.NewNotesSourceRootID(), RootKind: RootKindBoxNotes,
		NodeID: f.root.NodeID, NodeKey: f.root.NodeKey, SourcePath: sourcePath, BackendRootKey: "filename-box-" + suffix}
	report := ids.NewWatchedRootID()
	registration := "box_watch_root_registration_" + suffix
	config := mustJSON(f.t, map[string]any{"root_key": root.BackendRootKey, "include": []string{"**/*"}})
	f.exec(`INSERT INTO watched_roots.roots(watched_root_id,node_id,root_key,status,config_hash,config_json)
 VALUES($1,$2,$3,'healthy','fixture-config',$4)`, report, root.NodeID, root.BackendRootKey, config)
	f.exec(`INSERT INTO box.watch_root_registrations(box_watch_root_registration_id,box_id,box_root_path,box_contract_path,
 node_id,owner_node_key,area_key,local_root_key,backend_root_key,root_relative_path,config_hash,config_json,watched_root_id,activation_status)
 VALUES($1,$2,$3,'synthetic',$4,$5,'notes','notes',$6,'.','fixture-config',$7,$8,'reported')`,
		registration, boxID, sourcePath, root.NodeID, root.NodeKey, root.BackendRootKey, config, report)
	f.exec(`INSERT INTO knowledge.notes_source_roots(notes_source_root_id,root_kind,node_id,node_key,backend_root_key,source_path,
 root_relative_path,box_watch_root_registration_id,metadata)
 VALUES($1,'box_notes',$2,$3,$4,$5,'.',$6,jsonb_build_object('box_id',$7::text,'registration_metadata','{}'::jsonb))`,
		root.NotesSourceRootID, root.NodeID, root.NodeKey, root.BackendRootKey, sourcePath, registration, boxID)
	root.BoxWatchRootRegistrationID = &registration
	return root
}

func (f *fileReferenceBatchFixture) addFile(root SourceRoot, relative string) string {
	f.t.Helper()
	id := ids.NewObjectID()
	name := filepath.Base(relative)
	f.exec(`INSERT INTO objects.objects(object_id,object_type,name,home_scope_id,state_class,status)
 VALUES($1,'file',$2,$3,'canonical','active')`, id, name, f.scope)
	f.exec(`INSERT INTO files.file_metadata(object_id,logical_name,source_node_id,managed_source_path,source_presence)
 VALUES($1,$2,$3,$4,'present')`, id, name, root.NodeID, filepath.Join(root.SourcePath, relative))
	return id
}

func (f *fileReferenceBatchFixture) makePathPrivate(root SourceRoot, relative string) {
	f.t.Helper()
	f.exec(`INSERT INTO knowledge.knowledge_objects(knowledge_object_id,notes_source_root_id,source_node_id,source_node_key,
 source_path,relative_path,title,file_class,source_hash,source_revision,metadata)
 VALUES($1,$2,$3,$4,$5,$6,$6,'markdown',$7,'fixture','{"private_no_index":true}')`,
		ids.NewKnowledgeObjectID(), root.NotesSourceRootID, root.NodeID, root.NodeKey, filepath.Join(root.SourcePath, relative), relative, textHashURI("synthetic private metadata"))
}

func (f *fileReferenceBatchFixture) selectCandidates(ctx context.Context, input NotesSearchInput) []metadataFileCandidate {
	f.t.Helper()
	selected, err := f.service.selectMetadataFileCandidates(ctx, input, "", maxMetadataReferenceCandidates)
	if err != nil {
		f.t.Fatal(err)
	}
	return selected
}

func (f *fileReferenceBatchFixture) admit(ctx context.Context, input NotesSearchInput, root SourceRoot, selected []metadataFileCandidate) ([]string, error) {
	f.t.Helper()
	var candidates []metadataReferenceCandidate
	for i, c := range selected {
		if c.root == root.NotesSourceRootID {
			candidates = append(candidates, c.reference(i))
		}
	}
	ordinals, err := f.service.admitMetadataReferenceBatch(ctx, input, metadataReferenceRoot{root.NotesSourceRootID, root.NodeKey}, candidates)
	ids := make([]string, 0, len(ordinals))
	for _, i := range ordinals {
		ids = append(ids, selected[i].hit.FileID)
	}
	slices.Sort(ids)
	return ids, err
}

func TestFileReferenceBatchSharedFence(t *testing.T) {
	f := newFileReferenceBatchFixture(t)
	other := f.addBoxRoot(t.TempDir(), f.boxID, "other")
	first := f.addFile(f.root, "batch-first.md")
	second := f.addFile(f.root, "batch-second.md")
	f.addFile(f.root, "batch-private.md")
	f.addFile(f.root, "credentials/batch-excluded.md")
	f.addFile(f.root, "retired/batch-archive.md")
	external := f.addFile(other, "batch-other.md")
	input := NotesSearchInput{Query: "batch"}
	selected := f.selectCandidates(t.Context(), input)
	if len(selected) != 6 {
		t.Fatalf("selected %d candidates, want 6", len(selected))
	}
	f.makePathPrivate(f.root, "batch-private.md")
	f.exec(`WITH evidence AS (
 SELECT $1::text AS id, $2::text AS actor, $3::text AS digest, $4::text AS source_path, now() AS at,
 '{"presence":"present"}'::jsonb AS present, '{"presence":"absent"}'::jsonb AS absent
 )
 INSERT INTO storage.workspace_archive_operations(workspace_archive_operation_id,schema_version,evidence_kind,operation_kind,
 workspace_kind,object_id,slug,phase,terminal_status,plan_digest,plan_json,source_root,source_relative_path,
 source_identity_json,source_parent_identity_json,destination_root,destination_relative_path,
 destination_identity_json,destination_parent_identity_json,inventory_digest,actor_id,reason,planned_at,intent_committed_at)
 SELECT id,'storage.workspace_archive_operation.v1','physical_workspace_move','archive','topic','topic_fixture','fixture-topic',
 'archive_intent_committed','running',digest,jsonb_build_object(
 'schema_version','storage.workspace_archive_plan.v1','evidence_kind','physical_workspace_move','operation_id',id,
 'operation_kind','archive','kind','topic','object_id','topic_fixture','slug','fixture-topic','plan_digest',digest,
 'source',jsonb_build_object('path',jsonb_build_object('root','box','relative_path','Topics/fixture-topic','absolute_path',source_path),
 'identity',present,'parent_identity',present),
 'destination',jsonb_build_object('path',jsonb_build_object('root','storage','relative_path','archive/topics/fixture-topic/content'),
 'identity',absent,'parent_identity',present),
 'inventory',jsonb_build_object('digest',digest),'actor_id',actor,'reason','filename fixture custody','planned_at',at),
 'box','Topics/fixture-topic',present,present,'storage','archive/topics/fixture-topic/content',absent,present,
 digest,actor,'filename fixture custody',at,at FROM evidence`,
		"workspace_archive_operation_01ARZ3NDEKTSV4RRFFQ69G5FAV", f.req.ActorID, textHashURI("filename fixture archive"), filepath.Join(f.root.SourcePath, "retired"))

	want := []string{first, second}
	slices.Sort(want)
	project, err := f.admit(t.Context(), input, f.root, selected)
	if err != nil || !slices.Equal(project, want) {
		t.Fatalf("project admission = %v, %v; want %v", project, err, want)
	}
	if err := f.service.WithWritableNotesSourcePaths(t.Context(), f.root.NotesSourceRootID, f.root.NodeKey,
		[]string{"batch-first.md", "batch-second.md"}, func(SourceRoot, string) error { return nil }); err != nil {
		t.Fatalf("two allowed write paths should share admission: %v", err)
	}
	if err := f.service.WithWritableNotesSourcePaths(t.Context(), f.root.NotesSourceRootID, f.root.NodeKey,
		[]string{"batch-first.md", "batch-private.md"}, func(SourceRoot, string) error {
			t.Fatal("two-path write admitted a private destination")
			return nil
		}); !errors.Is(err, ErrNotesCustodyPaused) {
		t.Fatalf("two-path write privacy fence = %v", err)
	}
	box, err := f.admit(t.Context(), input, other, selected)
	if err != nil || !slices.Equal(box, []string{external}) {
		t.Fatalf("Box admission = %v, %v", box, err)
	}
	f.exec(`UPDATE projects.project_watched_root_registrations SET activation_status='disabled'
 WHERE project_watched_root_registration_id=$1`, f.root.ProjectWatchedRootRegistrationID)
	project, err = f.admit(t.Context(), input, f.root, selected)
	if !errors.Is(err, ErrNotesCustodyPaused) || len(project) != 0 {
		t.Fatalf("withdrawn project admission = %v, %v", project, err)
	}
	box, err = f.admit(t.Context(), input, other, selected)
	if err != nil || !slices.Equal(box, []string{external}) {
		t.Fatalf("unrelated Box admission after withdrawal = %v, %v", box, err)
	}
}

func TestFileReferenceBatchFilenameSearch(t *testing.T) {
	f := newFileReferenceBatchFixture(t)
	externalBoxID := ids.NewBoxID()
	ancestor := f.addBoxRoot(filepath.Dir(f.root.SourcePath), externalBoxID, "ancestor")
	local := f.addBoxRoot(t.TempDir(), f.boxID, "local")
	shared := f.addFile(f.root, "batch-shared.md")
	second := f.addFile(local, "batch-local.pdf")
	third := f.addFile(ancestor, "batch-external.md")
	input := NotesSearchInput{Query: "batch"}
	selected := f.selectCandidates(t.Context(), input)
	var matches []metadataFileCandidate
	for _, c := range selected {
		if c.hit.FileID == shared {
			matches = append(matches, c)
		}
	}
	if len(matches) != 2 {
		t.Fatalf("shared file selected %d times, want 2", len(matches))
	}

	check := func(ctx context.Context, term NotesSearchInput, chosenRoot string, want ...string) {
		t.Helper()
		page, err := f.service.SearchFiles(ctx, term)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, hit := range page.Results {
			got = append(got, hit.FileID)
			if hit.Content != "metadata_only" || hit.Lifecycle != "active" || hit.Excerpt != "" {
				t.Fatalf("unexpected metadata hit: %+v", hit)
			}
			if hit.FileID == shared && hit.sourceRoot != chosenRoot {
				t.Fatalf("first admitted root = %q; want %q", hit.sourceRoot, chosenRoot)
			}
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("ordered file IDs = %v; want %v", got, want)
		}
	}
	check(t.Context(), input, matches[0].root, shared, second, third)

	firstRoot := f.root
	if matches[0].root == ancestor.NotesSourceRootID {
		firstRoot = ancestor
	}
	f.makePathPrivate(firstRoot, matches[0].relative)
	check(t.Context(), input, matches[1].root, shared, second, third)

	ownBox := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{f.boxID}})
	if firstRoot.NotesSourceRootID == f.root.NotesSourceRootID {
		check(ownBox, input, "", second)
	} else {
		check(ownBox, input, f.root.NotesSourceRootID, shared, second)
	}
	check(ownBox, NotesSearchInput{Query: "batch", NotesSourceRootID: local.NotesSourceRootID, Path: "local"}, "", second)

	exact, err := f.service.resolveMetadataFileRead(ownBox, second)
	if err != nil || exact.fileID != second || exact.rootID != local.NotesSourceRootID || exact.relative != "batch-local.pdf" {
		t.Fatalf("exact reference = %+v, %v", exact, err)
	}
	if err := f.service.WithWritableNotesSource(ownBox, local.NotesSourceRootID, local.NodeKey, exact.relative, func(SourceRoot, string) error {
		t.Fatal("reference-only PDF admitted for writing")
		return nil
	}); err == nil {
		t.Fatal("write admission accepted a reference-only PDF")
	}
	cancelled, cancel := context.WithCancel(ownBox)
	cancel()
	if page, err := f.service.metadataFileResults(cancelled, input, "", 10); !errors.Is(err, context.Canceled) || len(page) != 0 {
		t.Fatalf("canceled filename search = %v, %v", page, err)
	}
}

func TestFileReferenceBatchRechecksSelectedRows(t *testing.T) {
	f := newFileReferenceBatchFixture(t)
	moved := f.addFile(f.root, "batch-move.md")
	replaced := f.addFile(f.root, "batch-replace.md")
	missing := f.addFile(f.root, "batch-missing.md")
	private := f.addFile(f.root, "batch-private.md")
	live := f.addFile(f.root, "batch-current.md")
	input := NotesSearchInput{Query: "batch"}
	selected := f.selectCandidates(t.Context(), input)
	f.exec(`UPDATE files.file_metadata SET managed_source_path=$2 WHERE object_id=$1`,
		moved, filepath.Join(f.root.SourcePath, "batch-moved.md"))
	f.exec(`UPDATE files.file_metadata SET source_generation='replacement' WHERE object_id=$1`, replaced)
	f.exec(`UPDATE files.file_metadata SET source_presence='missing' WHERE object_id=$1`, missing)
	f.exec(`UPDATE objects.objects SET metadata='{"index_policy":"private_no_index"}' WHERE object_id=$1`, private)
	got, err := f.admit(t.Context(), input, f.root, selected)
	if err != nil || !slices.Equal(got, []string{live}) {
		t.Fatalf("only the current candidate should survive: %v, %v", got, err)
	}
	for _, filter := range []NotesSearchInput{{Query: "nomatch"}, {Query: "batch", Path: "outside"}, {Query: "batch", ProjectID: ids.NewProjectID()}} {
		got, err := f.admit(t.Context(), filter, f.root, selected)
		if err != nil || len(got) != 0 {
			t.Fatalf("live selector did not restrict the proposed batch: %v, %v", got, err)
		}
	}
}

func TestFileReferenceBatchMasksReboundRoot(t *testing.T) {
	f := newFileReferenceBatchFixture(t)
	root := f.addBoxRoot(t.TempDir(), f.boxID, "rebind")
	id := f.addFile(root, "batch-rebind.md")
	input := NotesSearchInput{Query: "batch"}
	selected := f.selectCandidates(t.Context(), input)
	report := ids.NewWatchedRootID()
	f.exec(`WITH retired AS (
 UPDATE watched_roots.roots SET root_key=root_key||'-retired'
 WHERE watched_root_id=(SELECT watched_root_id FROM box.watch_root_registrations WHERE box_watch_root_registration_id=$1)
 RETURNING node_id,config_hash,config_json
 )
 INSERT INTO watched_roots.roots(watched_root_id,node_id,root_key,status,config_hash,config_json)
 SELECT $2,node_id,$3,'healthy',config_hash,config_json FROM retired`, root.BoxWatchRootRegistrationID, report, root.BackendRootKey)
	f.exec(`UPDATE box.watch_root_registrations SET watched_root_id=$2 WHERE box_watch_root_registration_id=$1`,
		root.BoxWatchRootRegistrationID, report)
	stale, err := f.admit(t.Context(), input, root, selected)
	if err != nil || len(stale) != 0 {
		t.Fatalf("old watch report admitted: %v, %v", stale, err)
	}
	selected = f.selectCandidates(t.Context(), input)
	current, err := f.admit(t.Context(), input, root, selected)
	if err != nil || !slices.Equal(current, []string{id}) {
		t.Fatalf("new watch report should be usable: %v, %v", current, err)
	}

	otherBox := ids.NewBoxID()
	f.exec(`UPDATE box.watch_root_registrations SET box_id=$2 WHERE box_watch_root_registration_id=$1`,
		root.BoxWatchRootRegistrationID, otherBox)
	f.exec(`UPDATE knowledge.notes_source_roots SET metadata=metadata||jsonb_build_object('box_id',$2::text)
 WHERE notes_source_root_id=$1`, root.NotesSourceRootID, otherBox)
	stale, err = f.admit(t.Context(), input, root, selected)
	if err != nil || len(stale) != 0 {
		t.Fatalf("old Box binding admitted: %v, %v", stale, err)
	}
}
