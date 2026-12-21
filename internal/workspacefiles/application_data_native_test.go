package workspacefiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/boxregistry"
	pc "loom.local/loom/internal/projectcontracts"
	sr "loom.local/loom/internal/serviceregistry"
)

func nativeApplicationFixture(t *testing.T, pool, name, project, format string) sr.NativeApplicationBrowseBinding {
	t.Helper()
	allocation := filepath.Join(pool, name)
	view := filepath.Join(allocation, "exports")
	if err := os.MkdirAll(filepath.Join(view, ".loom-partial"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(view, "paper.pdf"), []byte("%PDF-fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(view, ".loom-partial", "chunk"), filepath.Join(allocation, "private.pdf")} {
		if err := os.WriteFile(path, []byte("outside the view"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../private.pdf", filepath.Join(view, "link.pdf")); err != nil {
		t.Fatal(err)
	}
	var poolStat, dataStat, viewStat unix.Stat_t
	var filesystem unix.Statfs_t
	if unix.Stat(pool, &poolStat) != nil || unix.Stat(allocation, &dataStat) != nil ||
		unix.Stat(view, &viewStat) != nil || unix.Statfs(pool, &filesystem) != nil {
		t.Fatal("cannot read fixture identity")
	}
	return sr.NativeApplicationBrowseBinding{
		Owner:       sr.ApplicationOwner{ProjectID: project, NodeID: "node_01ARZ3NDEKTSV4RRFFQ69G5FAV", Resource: "reader"},
		ProjectName: name,
		DataKey:     "exports",
		View:        pc.ApplicationDataBrowse{Label: "Exports", Subpath: "exports", Format: format},
		Data:        sr.ApplicationDataIdentity{Path: allocation, Mount: pool, Filesystem: fmt.Sprintf("%x:%v", filesystem.Type, filesystem.Fsid), PoolInode: poolStat.Ino, Inode: dataStat.Ino, UID: dataStat.Uid, GID: dataStat.Gid},
		ViewInode:   viewStat.Ino,
	}
}

func TestNativeApplicationFilesUseCurrentBoxAndBrowseCustody(t *testing.T) {
	pool, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	goodnotes := nativeApplicationFixture(t, pool, "Goodnotes", applicationCompanyProject, "files")
	zotero := nativeApplicationFixture(t, pool, "Zotero", applicationPersonalProject, "zotero-webdav")
	raw, err := json.Marshal([]sr.NativeApplicationBrowseBinding{goodnotes, zotero})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sr.DecodeNativeApplicationBrowse(raw, "other-node", pool); err == nil {
		t.Fatal("foreign node accepted")
	}
	if _, err := sr.DecodeNativeApplicationBrowse(raw, goodnotes.Owner.NodeID, filepath.Dir(pool)); err == nil {
		t.Fatal("foreign pool accepted")
	}
	reader, err := sr.DecodeNativeApplicationBrowse(raw, goodnotes.Owner.NodeID, pool)
	if err != nil {
		t.Fatal(err)
	}
	current := map[string]string{goodnotes.Owner.ProjectID: "box_company", zotero.Owner.ProjectID: "box_personal"}
	s := &Service{
		Applications: reader,
		ApplicationProjectBoxes: func(_ context.Context, _ []string) (map[string]string, error) {
			return current, nil
		},
	}
	t.Cleanup(func() { _ = s.Close() })
	ref := applicationBoxRef(goodnotes.Owner.ProjectID)
	zoteroRef := applicationBoxRef(zotero.Owner.ProjectID)
	for _, view := range []struct {
		box, ref, label, format string
	}{
		{"box_company", ref, "Goodnotes / Exports", "files"},
		{"box_personal", zoteroRef, "Zotero / Exports", "zotero-webdav"},
	} {
		ctx := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{view.box}})
		roots, err := s.ApplicationRoots(ctx, "", 0, 1)
		if err != nil || len(roots.Roots) != 1 || roots.NextCursor != 0 {
			t.Fatalf("catalog: %+v %v", roots, err)
		}
		root := roots.Roots[0]
		if root.Ref != view.ref || root.Label != view.label || root.Format != view.format || root.BoxID != view.box ||
			root.SourceKind != "application_data" || !root.ReadOnly || !root.Available {
			t.Fatalf("visible root: %+v", root)
		}
		page, err := s.List(ctx, ListInput{Root: view.ref, ShowIgnored: true})
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Name != "paper.pdf" {
			t.Fatalf("list: %+v %v", page, err)
		}
		f, _, err := s.Open(WithApplicationView(ctx, root.ViewRevision), view.ref, "paper.pdf")
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 3)
		n, readErr := f.ReadAt(data, 1)
		f.Close()
		if readErr != nil || n != 3 || string(data) != "PDF" {
			t.Fatalf("bounded read: %q, %d, %v", data, n, readErr)
		}
	}
	ctx := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{"box_company"}})
	if f, _, err := s.Open(ctx, zoteroRef, "paper.pdf"); f != nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("cross-Box open: %v %v", f, err)
	}
	for _, name := range []string{"../private.pdf", "link.pdf", ".loom-partial/chunk"} {
		if f, _, err := s.Open(ctx, ref, name); f != nil || err == nil {
			t.Fatalf("open %s: %v %v", name, f, err)
		}
	}
	current[goodnotes.Owner.ProjectID] = "box_personal"
	if f, _, err := s.Open(ctx, ref, "paper.pdf"); f != nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked open: %v %v", f, err)
	}
}

func TestNativeApplicationFilesRefuseMissingReplacedAndLinkedRoots(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(view, retained string) error
	}{
		{"missing", func(_, _ string) error { return nil }},
		{"replaced", func(view, _ string) error {
			if err := os.Mkdir(view, 0700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(view, "paper.pdf"), []byte("different directory"), 0600)
		}},
		{"linked", func(view, retained string) error { return os.Symlink(retained, view) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			pool, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			binding := nativeApplicationFixture(t, pool, "Goodnotes", applicationCompanyProject, "files")
			ref := applicationBoxRef(binding.Owner.ProjectID)
			view := filepath.Join(binding.Data.Path, binding.View.Subpath)
			retained := view + "-retained"
			if err := os.Rename(view, retained); err != nil {
				t.Fatal(err)
			}
			if err := change.edit(view, retained); err != nil {
				t.Fatal(err)
			}
			reader, err := sr.NewNativeApplicationBrowse([]sr.NativeApplicationBrowseBinding{binding})
			if err != nil {
				t.Fatal(err)
			}
			s := &Service{Applications: reader}
			const changed = "application.browse.custody_changed"
			f, _, err := s.Open(t.Context(), ref, "paper.pdf")
			if f != nil || err == nil || err.Error() != changed {
				t.Fatalf("open changed root: %v %v", f, err)
			}
			roots, err := s.ApplicationRoots(t.Context(), "", 0, 1)
			if err != nil || len(roots.Roots) != 1 || roots.Roots[0].Available || roots.Roots[0].Reason != changed {
				t.Fatalf("unavailable root: %+v %v", roots, err)
			}
		})
	}
}

func TestNativeApplicationFilesUseConfiguredBoxWithoutProjectLookup(t *testing.T) {
	pool, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binding := nativeApplicationFixture(t, pool, "legacy-exports", applicationCompanyProject, "files")
	binding.BoxID = "box_company"
	reader, err := sr.NewNativeApplicationBrowse([]sr.NativeApplicationBrowseBinding{binding})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Applications: reader}
	t.Cleanup(func() { _ = service.Close() })
	company := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{"box_company"}})
	personal := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{BoxIDs: []string{"box_personal"}})
	page, err := service.ApplicationRoots(company, "", 0, 10)
	if err != nil || len(page.Roots) != 1 || page.Roots[0].Ref != applicationBoxRef(binding.Owner.ProjectID) || page.Roots[0].BoxID != binding.BoxID {
		t.Fatal(page, err)
	}
	ref := page.Roots[0].Ref
	if root, err := service.ApplicationRoot(company, ref); err != nil || !root.ReadOnly {
		t.Fatal(root, err)
	}
	if _, err := service.ApplicationRoot(personal, ref); !errors.Is(err, fs.ErrPermission) {
		t.Fatal("source visible in wrong Box", err)
	}
	if page, err := service.ApplicationRoots(personal, "", 0, 10); err != nil || len(page.Roots) != 0 {
		t.Fatal("source listed in wrong Box", page, err)
	}
	legacy := binding
	legacy.BoxID = ""
	legacy.DataKey = "other"
	if _, err := sr.NewNativeApplicationBrowse([]sr.NativeApplicationBrowseBinding{binding, legacy}); err == nil {
		t.Fatal("explicit membership inherited by a second legacy binding")
	}
}
