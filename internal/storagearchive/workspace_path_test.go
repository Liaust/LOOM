package storagearchive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"loom.local/loom/internal/storagecatalog"
	"loom.local/loom/internal/testpg"
)

func TestWorkspacePathMovePreservesDirectoryAndSupportsExactRecovery(t *testing.T) {
	for _, kind := range []string{"relocate_project", "retain_child"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			roots := TrustedWorkspaceRoots{BoxRoot: filepath.Join(root, "box"), StorageRoot: filepath.Join(root, "storage")}
			for _, directory := range []string{filepath.Join(roots.BoxRoot, "Projects/original/old/empty"), filepath.Join(roots.BoxRoot, "Collections/group"), filepath.Join(roots.StorageRoot, "Projects")} {
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			from, to, destRoot := "Projects/original", "Collections/group/new", WorkspaceRootBox
			if kind == "retain_child" {
				from, to, destRoot = "Projects/original/old", "Projects/old", WorkspaceRootStorage
			}
			source, err := pathOperationRef(roots, WorkspaceRootBox, from)
			if err != nil {
				t.Fatal(err)
			}
			destination, err := pathOperationRef(roots, destRoot, to)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(source.AbsolutePath, "note.md"), []byte("unchanged note"), 0640); err != nil {
				t.Fatal(err)
			}
			original, err := os.Stat(filepath.Join(source.AbsolutePath, "note.md"))
			if err != nil {
				t.Fatal(err)
			}
			p := WorkspacePathPlan{Schema: WorkspacePathSchema, Kind: kind, Move: RetainedRelocationPlan{Source: source, Destination: destination}}
			service := WorkspacePathService{Roots: roots}
			if err = service.validateRefs(p); err != nil {
				t.Fatal(err)
			}
			p.Move.Inventory, err = inventoryRetainedSchema(context.Background(), roots, source, NoFollowInventorySchemaVersion)
			if err != nil {
				t.Fatal(err)
			}
			a, err := openHeldDirectoryChain(roots.BoxRoot, filepath.ToSlash(filepath.Dir(from)), nil)
			if err != nil {
				t.Fatal(err)
			}
			p.Move.SourceAncestors = a.evidence
			a.Close()
			b, err := openHeldDirectoryChain(pathOperationRoot(roots, destRoot), filepath.ToSlash(filepath.Dir(to)), nil)
			if err != nil {
				t.Fatal(err)
			}
			p.Move.DestinationAncestors = b.evidence
			b.Close()
			if _, err = proveRetainedUnmoved(context.Background(), roots, p.Move); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if _, err = moveRetained(context.Background(), roots, p.Move); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = os.Lstat(source.AbsolutePath); !os.IsNotExist(err) {
				t.Fatal("old source still exists")
			}
			data, err := os.ReadFile(filepath.Join(destination.AbsolutePath, "note.md"))
			if err != nil || string(data) != "unchanged note" {
				t.Fatal("content changed", err)
			}
			moved, err := os.Stat(filepath.Join(destination.AbsolutePath, "note.md"))
			if err != nil || !os.SameFile(original, moved) {
				t.Fatal("filing replaced the original inode", err)
			}
			if _, err = proveRetainedUnmoved(context.Background(), roots, p.Move); err == nil {
				t.Fatal("completed move cancelled")
			}
		})
	}
}

func TestWorkspacePathDigestBindsDependenciesAndLargeJSONIntegers(t *testing.T) {
	a := WorkspacePathPlan{Schema: WorkspacePathSchema, Dependencies: "one"}
	b := a
	b.Dependencies = "two"
	if workspacePathDigest(a) == workspacePathDigest(b) {
		t.Fatal("dependencies not bound")
	}
	if jsonValue([]byte(`9007199254740992`)) == jsonValue([]byte(`9007199254740993`)) {
		t.Fatal("JSON precision lost")
	}
}

func TestWorkspacePathDigestSurvivesJSONBKeyOrder(t *testing.T) {
	p := WorkspacePathPlan{Schema: WorkspacePathSchema, ProjectSnapshot: json.RawMessage(`{"z":9007199254740993,"a":{"y":1,"x":2}}`), Notes: json.RawMessage(`{"z":[],"a":"kept"}`)}
	want := workspacePathDigest(p)
	p.ProjectSnapshot = json.RawMessage(`{"a":{"x":2,"y":1},"z":9007199254740993}`)
	p.Notes = json.RawMessage(`{"a":"kept","z":[]}`)
	if workspacePathDigest(p) != want {
		t.Fatal("stored JSONB value changed the review hash")
	}
}

func TestWorkspacePathRetiredReviewPostgres(t *testing.T) {
	db, req := testpg.New(t)
	f := newWorkspaceMoveFixture(t)
	ctx := t.Context()
	owner := WorkspacePathService{Roots: f.roots, Catalog: storagecatalog.NewService(db)}
	from, to := "Topics/topic-one", "Library/old-topic"
	if _, err := owner.Plan(ctx, "retain_child", "project_fixture", from, to, req.ActorID, "fixture"); err == nil {
		t.Fatal("new retained-child review was accepted")
	}
	source, err := pathOperationRef(f.roots, WorkspaceRootBox, from)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := pathOperationRef(f.roots, WorkspaceRootStorage, to)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := inventoryRetainedSchema(ctx, f.roots, source, NoFollowInventorySchemaVersion)
	if err != nil {
		t.Fatal(err)
	}
	plan := WorkspacePathPlan{Schema: WorkspacePathSchema, Kind: "retain_child", ProjectID: "project_fixture", Move: RetainedRelocationPlan{
		ID: "workspace_path_operation_fixture", Schema: RetainedRelocationSchema, CustodyID: "project-child:fixture",
		Source: source, Destination: destination, Original: source.AbsolutePath, Actor: req.ActorID, Inventory: inventory,
	}}
	plan.Digest = workspacePathDigest(plan)
	plan.Move.Digest = plan.Digest
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Catalog.SaveRetainedRelocation(ctx, storagecatalog.RetainedRelocation{
		ID: plan.Move.ID, CustodyID: plan.Move.CustodyID, Original: source.AbsolutePath, Source: source.AbsolutePath,
		Destination: destination.AbsolutePath, Digest: plan.Digest, Plan: raw,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := owner.Apply(ctx, plan.Move.ID, plan.Digest); !errors.Is(err, ErrWorkspaceArchiveNotCommitted) {
		t.Fatalf("uncommitted retention review crossed the recovery boundary: %v", err)
	}
	if _, saved, err := owner.Load(ctx, plan.Move.ID, plan.Digest); err != nil || saved.State != "planned" {
		t.Fatalf("historical review changed or became unreadable: %+v %v", saved, err)
	}
	if _, err := os.Stat(filepath.Join(source.AbsolutePath, "payload.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(destination.AbsolutePath); !os.IsNotExist(err) {
		t.Fatal("retired review moved the original", err)
	}
}
