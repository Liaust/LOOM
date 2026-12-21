package cloudstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/hermesprofile"
)

const hermesFixtureArchive = "fixture-archive"

func TestBorgHermesFrozenRecoveryExactMultiplePackages(t *testing.T) {
	fixture := newDirectArchiveCloudFixture(t)
	root := strings.TrimPrefix(hermesprofile.WorkspaceRoot, "/") + "/recovery"
	packages, namespace := hermesBatchFixture(root, 2)
	roots := hermesFixturePackageRoots(packages)
	prepared := backupstrategy.PreparedDirectArchiveManifest{
		Manifest: backupstrategy.DirectArchiveManifest{HermesRecovery: packages},
	}

	for _, test := range []struct {
		name      string
		wantError string
		wantCalls int
	}{
		{name: "exact", wantCalls: 2},
		{name: "swapped-digests", wantError: "differs from authenticated evidence", wantCalls: 2},
		{name: "missing", wantError: "recovery is incomplete", wantCalls: 2},
		{name: "duplicate", wantError: "duplicate archived Hermes entry", wantCalls: 2},
		{name: "wrong-kind", wantError: "unsafe archived Hermes entry", wantCalls: 2},
		{name: "namespace-extra", wantError: "undeclared frozen Hermes recovery entry", wantCalls: 1},
		{name: "hash-extra", wantError: "differs from authenticated evidence", wantCalls: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			metadata := slices.Clone(namespace)
			hashItems := slices.Clone(namespace[1:])
			switch test.name {
			case "exact":
				// Borg may interleave matching results. Match by full path.
				hashItems[0], hashItems[3] = hashItems[3], hashItems[0]
			case "swapped-digests":
				hashItems[2].SHA256, hashItems[5].SHA256 = hashItems[5].SHA256, hashItems[2].SHA256
			case "missing":
				hashItems = hashItems[:len(hashItems)-1]
			case "duplicate":
				hashItems = append(hashItems, hashItems[len(hashItems)-1])
			case "wrong-kind":
				hashItems[5].Type = "l"
			case "namespace-extra":
				metadata = append(metadata, directArchiveListItem{Path: root + "/rogue", Type: "d", Mode: "drwxr-x---", Healthy: true})
			case "hash-extra":
				hashItems = append(hashItems, namespace[0])
			}

			calls := 0
			runner := BorgCommandRunner{Config: fixture.cfg, StreamExec: func(_ context.Context, _ string, command BorgCommand, _ []string, w io.Writer) error {
				calls++
				switch calls {
				case 1:
					if err := checkHermesFixtureList(command, hermesFixtureArchive, false, []string{root}); err != nil {
						return err
					}
					return writeHermesFixtureItems(w, metadata)
				case 2:
					if err := checkHermesFixtureList(command, hermesFixtureArchive, true, roots); err != nil {
						return err
					}
					return writeHermesFixtureItems(w, hashItems)
				default:
					return fmt.Errorf("unexpected extra list")
				}
			}}
			err := verifyArchivedHermesRecovery(context.Background(), runner, hermesFixtureArchive, prepared)
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("want %q, got %v", test.wantError, err)
			}
			if calls != test.wantCalls {
				t.Fatalf("want %d Borg lists, got %d", test.wantCalls, calls)
			}
		})
	}
}

func TestBorgHermesFrozenRecoveryBoundsHashBatches(t *testing.T) {
	fixture := newDirectArchiveCloudFixture(t)
	workspace := strings.TrimPrefix(hermesprofile.WorkspaceRoot, "/")
	for _, test := range []struct {
		name         string
		root         string
		batchSizes   []int
		wrongPackage bool
	}{
		{name: "prefix-count", root: workspace + "/recovery", batchSizes: []int{32, 1}},
		{name: "argv-bytes", root: workspace + strings.Repeat("/"+strings.Repeat("x", 198), 15) + "/recovery", batchSizes: []int{5, 5, 1}},
		{name: "wrong-batch", root: workspace + "/recovery", batchSizes: []int{32, 1}, wrongPackage: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			count := 0
			for _, size := range test.batchSizes {
				count += size
			}
			packages, namespace := hermesBatchFixture(test.root, count)
			roots := hermesFixturePackageRoots(packages)
			prepared := backupstrategy.PreparedDirectArchiveManifest{
				ManifestV2: &backupstrategy.DirectArchiveManifestV2{HermesRecovery: packages},
			}

			listed := 0
			calls := 0
			runner := BorgCommandRunner{Config: fixture.cfg, StreamExec: func(_ context.Context, _ string, command BorgCommand, _ []string, w io.Writer) error {
				calls++
				if calls == 1 {
					if err := checkHermesFixtureList(command, hermesFixtureArchive, false, []string{test.root}); err != nil {
						return err
					}
					return writeHermesFixtureItems(w, namespace)
				}
				if calls-2 >= len(test.batchSizes) {
					return fmt.Errorf("unexpected hash batch")
				}
				size := test.batchSizes[calls-2]
				if err := checkHermesFixtureList(command, hermesFixtureArchive, true, roots[listed:listed+size]); err != nil {
					return err
				}
				argBytes := 0
				for _, arg := range command.Args {
					argBytes += len(arg) + 1
				}
				if argBytes > 16<<10 {
					return fmt.Errorf("hash command exceeds argv byte budget: %d", argBytes)
				}
				items := namespace[1+3*listed : 1+3*(listed+size)]
				listed += size
				if test.wrongPackage {
					items = slices.Clone(items)
					items[len(items)-1] = namespace[len(namespace)-1]
				}
				return writeHermesFixtureItems(w, items)
			}}
			err := verifyArchivedHermesRecovery(context.Background(), runner, hermesFixtureArchive, prepared)
			if test.wrongPackage {
				if err == nil || !strings.Contains(err.Error(), "differs from authenticated evidence") || calls != 2 {
					t.Fatalf("want the first hash batch to reject the other package, got %v after %d lists", err, calls)
				}
			} else if err != nil || listed != count || calls != 1+len(test.batchSizes) {
				t.Fatalf("listed %d of %d after %d commands: %v", listed, count, calls, err)
			}
		})
	}
}

func TestBorgHermesFrozenRecoveryRejectsIncompleteListStreams(t *testing.T) {
	fixture := newDirectArchiveCloudFixture(t)
	root := strings.TrimPrefix(hermesprofile.WorkspaceRoot, "/") + "/recovery"
	packages, namespace := hermesBatchFixture(root, 2)
	prepared := backupstrategy.PreparedDirectArchiveManifest{
		Manifest: backupstrategy.DirectArchiveManifest{HermesRecovery: packages},
	}
	streamFailure := errors.New("fixture stream failed after writing complete rows")
	for _, phase := range []struct {
		name  string
		query int
		limit int
	}{
		{name: "namespace", query: 1, limit: 16 << 20},
		{name: "hash", query: 2, limit: 1 << 20},
	} {
		for _, scenario := range []string{"exact-limit", "hidden-extra-entry", "excess-whitespace", "truncated-json", "runner-error", "canceled"} {
			t.Run(phase.name+"/"+scenario, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				calls := 0
				runner := BorgCommandRunner{Config: fixture.cfg, StreamExec: func(ctx context.Context, _ string, _ BorgCommand, _ []string, w io.Writer) error {
					calls++
					items := namespace
					if calls == 2 {
						items = namespace[1:]
					}
					if calls != phase.query {
						return writeHermesFixtureItems(w, items)
					}
					var output bytes.Buffer
					if err := writeHermesFixtureItems(&output, items); err != nil {
						return err
					}
					switch scenario {
					case "exact-limit", "hidden-extra-entry", "excess-whitespace":
						output.Write(bytes.Repeat([]byte{' '}, phase.limit-output.Len()))
						if scenario == "hidden-extra-entry" {
							output.WriteString(`{"path":"extra"}` + "\n")
						}
						if scenario == "excess-whitespace" {
							output.WriteByte(' ')
						}
					case "truncated-json":
						output.WriteString(`{"path":`)
					}
					if _, err := w.Write(output.Bytes()); err != nil {
						return err
					}
					if scenario == "runner-error" {
						return streamFailure
					}
					if scenario == "canceled" {
						cancel()
						return ctx.Err()
					}
					return nil
				}}
				err := verifyArchivedHermesRecovery(ctx, runner, hermesFixtureArchive, prepared)
				if scenario == "exact-limit" {
					if err != nil || calls != 2 {
						t.Fatalf("exact limit rejected after %d lists: %v", calls, err)
					}
					return
				}
				if calls != phase.query || err == nil {
					t.Fatalf("expected rejection at list %d, got %v after %d lists", phase.query, err, calls)
				}
				switch scenario {
				case "hidden-extra-entry", "excess-whitespace":
					if !strings.Contains(err.Error(), "Hermes recovery list exceeds") {
						t.Fatal(err)
					}
				case "truncated-json":
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatal(err)
					}
				case "runner-error":
					if !errors.Is(err, streamFailure) {
						t.Fatal(err)
					}
				case "canceled":
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func hermesBatchFixture(root string, count int) ([]hermesprofile.Evidence, []directArchiveListItem) {
	packages := make([]hermesprofile.Evidence, 0, count)
	items := []directArchiveListItem{{Path: root, Type: "d", Mode: "drwxr-xr-x", Healthy: true}}
	for n := range count {
		id := fmt.Sprintf("package-%02d", n)
		pkgRoot := root + "/" + id
		pkg := hermesprofile.Evidence{
			ID: id, Path: "/" + pkgRoot,
			Files: []hermesprofile.File{
				{Path: hermesprofile.ManifestFile, Mode: 0440, Size: 1, SHA256: fmt.Sprintf("%064x", 2*n+1)},
				{Path: hermesprofile.PayloadFile, Mode: 0440, Size: 2, SHA256: fmt.Sprintf("%064x", 2*n+2)},
			},
		}
		packages = append(packages, pkg)
		items = append(items, directArchiveListItem{Path: pkgRoot, Type: "d", Mode: "drwxr-x---", Healthy: true})
		for _, file := range pkg.Files {
			items = append(items, directArchiveListItem{
				Path: pkgRoot + "/" + file.Path, Type: "-", Mode: "-r--r-----",
				Size: file.Size, SHA256: file.SHA256, Healthy: true,
			})
		}
	}
	return packages, items
}

func hermesFixturePackageRoots(packages []hermesprofile.Evidence) []string {
	roots := make([]string, 0, len(packages))
	for _, pkg := range packages {
		roots = append(roots, strings.TrimPrefix(pkg.Path, "/"))
	}
	return roots
}

func checkHermesFixtureList(command BorgCommand, archive string, hash bool, roots []string) error {
	format := "{path}{type}{mode}{size}{uid}{linktarget}{health}"
	if hash {
		format = "{path}{type}{mode}{size}{linktarget}{sha256}{health}"
	}
	want := []string{"list", "--json-lines", "--format", format, "::" + archive}
	for _, root := range roots {
		want = append(want, "pp:"+root)
	}
	start := slices.Index(command.Args, "list")
	if start < 0 || !slices.Equal(command.Args[start:], want) {
		return fmt.Errorf("wrong Borg list for %d exact prefixes (hash=%v)", len(roots), hash)
	}
	return nil
}

func writeHermesFixtureItems(w io.Writer, items []directArchiveListItem) error {
	enc := json.NewEncoder(w)
	for _, item := range items {
		if err := enc.Encode(item); err != nil {
			return err
		}
	}
	return nil
}
