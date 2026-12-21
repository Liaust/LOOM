package hermesprofile_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/hermesprofile"

	_ "modernc.org/sqlite"
)

func TestMinaEnvironmentPolicyCoverageRetainedEvidence(t *testing.T) {
	testRetainedMinaPolicy(t, "")
}

func TestRetainedMinaPolicyPinnedNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the pinned native Hermes fixture requires Linux")
	}
	binary := os.Getenv("LOOM_TEST_HERMES_BINARY")
	if binary == "" {
		t.Skip("set LOOM_TEST_HERMES_BINARY to the pinned Hermes binary with its packaged SQLite helper")
	}
	testRetainedMinaPolicy(t, binary)
}

func testRetainedMinaPolicy(t *testing.T, binary string) {
	ctx := t.Context()
	for _, k := range []string{
		"LOOM_CONFIG_FILE", "LOOM_BOXES_FILE", "LOOM_MORATHUSTRA_ENABLED",
		"LOOM_MORATHUSTRA_RECOVERY_ENABLED", "LOOM_MORATHUSTRA_RECOVERY_PUBLIC_KEY",
		"LOOM_MINA_ENABLED",
	} {
		t.Setenv(k, "")
	}
	// Published all-zero test seed used by the frozen packages.
	private := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	public := private.Public().(ed25519.PublicKey)
	retainedIDs := []string{"retained-v1", "retained-v2"}
	t.Setenv("LOOM_MINA_SELECTED", "true")
	t.Setenv("LOOM_MINA_RECOVERY_ENABLED", "true")
	t.Setenv("LOOM_MINA_RECOVERY_PUBLIC_KEY", hex.EncodeToString(public))
	t.Setenv("LOOM_MINA_RECOVERY_RETAINED_MORATHUSTRA_IDS", `["retained-v1","retained-v2"]`)
	policy := minaCoveragePolicy(t)
	if !policy.Enabled || policy.Identity != hermesprofile.MinaIdentity || policy.Workspace != hermesprofile.MinaWorkspaceRoot ||
		!bytes.Equal(policy.PublicKey, public) || !slices.Equal(policy.RetainedMorathustra, retainedIDs) {
		t.Fatal("backup coverage did not receive the exact configured MINA policy")
	}

	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(temp, ".loom-acceptance", "mina")
	profile := filepath.Join(root, ".hermes")
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"SOUL.md": "Synthetic runtime fixture\n", "config.yaml": "model: {}\n"} {
		if err := os.WriteFile(filepath.Join(profile, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	databasePath := filepath.Join(profile, "state.db")
	db := openRetainedMinaDB(t, databasePath)
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("enable fixture WAL mode: %q, %v", journal, err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE fixture (value TEXT); INSERT INTO fixture VALUES ('retained')"); err != nil {
		t.Fatal(err)
	}
	if wal, err := os.Stat(databasePath + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("expected committed fixture WAL data: %v", err)
	}

	type retainedPackage struct {
		evidence          hermesprofile.Evidence
		manifest, payload []byte
	}
	var retained []retainedPackage
	var latest time.Time
	for _, version := range []string{"v1", "v2"} {
		dir, manifest, payload := hermesprofile.WriteFrozenLegacyPackage(t, root, version)
		evidence, err := hermesprofile.Verify(ctx, dir, hermesprofile.WorkspaceRoot, public)
		if err != nil || evidence.ID != "retained-"+version {
			t.Fatalf("authenticate retained %s: %v", version, err)
		}
		retained = append(retained, retainedPackage{evidence, manifest, payload})
		if evidence.CreatedAt.After(latest) {
			latest = evidence.CreatedAt
		}
	}
	policy.Workspace = root // Change physical custody only. Signed origins stay canonical.
	roots := []backupstrategy.DirectArchiveRoot{{Name: "agents", Path: filepath.Dir(root)}}
	if _, _, err := backupstrategy.HermesArchiveBoundary(ctx, roots, nil, policy, latest.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "lacks fresh") {
		t.Fatalf("retained-only evidence met MINA freshness: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	in := hermesprofile.PublishInput{
		Identity: hermesprofile.MinaIdentity, Workspace: root, ID: "mina-runtime",
		CreatedAt: now, PrivateKey: private, Binary: binary,
	}
	var current hermesprofile.Evidence
	if binary == "" {
		snapshotPath := filepath.Join(temp, "snapshot.db")
		current, err = hermesprofile.PublishWithPortableFixture(ctx, in, func(ctx context.Context, out io.Writer) error {
			// SQLite builds a standalone snapshot including committed WAL data.
			if _, err := db.ExecContext(ctx, "VACUUM INTO ?", snapshotPath); err != nil {
				return err
			}
			snapshot, err := os.Open(snapshotPath)
			if err != nil {
				return err
			}
			defer snapshot.Close()
			_, err = io.Copy(out, snapshot)
			return err
		})
	} else {
		in.Runner = hermesprofile.RunFixtureBackup
		current, err = hermesprofile.Publish(ctx, in)
	}
	if err != nil {
		t.Fatal(err)
	}
	checkRetainedMinaDatabase(t, current.Path)
	if _, err := hermesprofile.Verify(ctx, current.Path, hermesprofile.WorkspaceRoot, public); err == nil {
		t.Fatal("MINA evidence accepted as Morathustra evidence")
	}

	checkAt := now.Add(time.Minute)
	if latest.After(now) {
		checkAt = latest.Add(time.Minute)
	}
	wantEvidence := []hermesprofile.Evidence{current, retained[0].evidence, retained[1].evidence}
	wantExclusions := []backupstrategy.DirectArchiveExclusion{
		{Root: "agents", RelativePath: "mina/.hermes"},
		{Root: "agents", RelativePath: "mina/recovery/.staging"},
	}
	exclusions, evidence, err := backupstrategy.HermesArchiveBoundary(ctx, roots, nil, policy, checkAt)
	if err != nil || !reflect.DeepEqual(evidence, wantEvidence) || !slices.Equal(exclusions, wantExclusions) {
		t.Fatalf("configured archive boundary: got %d packages and exclusions %v, error %v", len(evidence), exclusions, err)
	}

	t.Run("bad_retained_bindings", func(t *testing.T) {
		for _, ids := range [][]string{nil, {"retained-v1"}, {"retained-v1", "retained-v2", "unknown"}, {"retained-v1", "retained-v1"}} {
			bad := policy
			bad.RetainedMorathustra = ids
			if _, err := hermesprofile.Check(ctx, bad, checkAt); err == nil {
				t.Fatalf("accepted invalid retained binding %q", ids)
			}
		}
	})
	t.Run("bad_custody", func(t *testing.T) {
		dir := retained[0].evidence.Path
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(dir, 0750); err != nil {
				t.Error(err)
			}
		})
		if _, err := hermesprofile.Check(ctx, policy, checkAt); err == nil || !strings.Contains(err.Error(), "custody") {
			t.Fatalf("accepted retained package with incorrect directory mode: %v", err)
		}
	})
	t.Run("disabled_with_verification_key", func(t *testing.T) {
		t.Setenv("LOOM_MINA_RECOVERY_ENABLED", "false")
		disabled := minaCoveragePolicy(t)
		disabled.Workspace = root
		exclusions, evidence, err := backupstrategy.HermesArchiveBoundary(ctx, roots, nil, disabled, checkAt)
		if err != nil || !reflect.DeepEqual(evidence, wantEvidence) || !slices.Equal(exclusions, wantExclusions) {
			t.Fatalf("disabled publisher did not retain verified archive evidence: %v", err)
		}
	})
	t.Run("disabled_without_verification_key", func(t *testing.T) {
		t.Setenv("LOOM_MINA_RECOVERY_ENABLED", "false")
		t.Setenv("LOOM_MINA_RECOVERY_PUBLIC_KEY", "")
		t.Setenv("LOOM_MINA_RECOVERY_RETAINED_MORATHUSTRA_IDS", "")
		disabled := minaCoveragePolicy(t)
		if disabled.Enabled || len(disabled.PublicKey) != 0 {
			t.Fatal("expected disabled MINA policy without a verification key")
		}
		// With no verification key the disabled boundary only calculates path exclusions.
		roots := []backupstrategy.DirectArchiveRoot{{Name: "agents", Path: filepath.Dir(hermesprofile.MinaWorkspaceRoot)}}
		exclusions, evidence, err := backupstrategy.HermesArchiveBoundary(ctx, roots, nil, disabled, checkAt)
		want := []backupstrategy.DirectArchiveExclusion{
			{Root: "agents", RelativePath: "mina/.hermes"},
			{Root: "agents", RelativePath: "mina/recovery"},
			{Root: "agents", RelativePath: "morathustra/.hermes"},
			{Root: "agents", RelativePath: "morathustra/recovery"},
		}
		if err != nil || len(evidence) != 0 || !slices.Equal(exclusions, want) {
			t.Fatalf("disabled transition exclusions %v, error %v", exclusions, err)
		}
	})
	for _, pkg := range retained {
		for name, want := range map[string][]byte{hermesprofile.ManifestFile: pkg.manifest, hermesprofile.PayloadFile: pkg.payload} {
			got, err := os.ReadFile(filepath.Join(pkg.evidence.Path, name))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("frozen package %s changed: %s: %v", pkg.evidence.ID, name, err)
			}
		}
	}
}

func minaCoveragePolicy(t *testing.T) hermesprofile.Policy {
	t.Helper()
	cfg, err := config.Load(config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	opts := backupcoverage.OptionsFromConfig(cfg)
	if opts.HermesPolicyError != nil {
		t.Fatal(opts.HermesPolicyError)
	}
	return opts.HermesRecovery
}

func openRetainedMinaDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func checkRetainedMinaDatabase(t *testing.T, pkg string) {
	t.Helper()
	archive, err := zip.OpenReader(filepath.Join(pkg, hermesprofile.PayloadFile))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	data, err := fs.ReadFile(&archive.Reader, "state.db")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db := openRetainedMinaDB(t, uri.String())
	var integrity, value string
	if err := db.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("archived SQLite integrity: %q, %v", integrity, err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT value FROM fixture").Scan(&value); err != nil || value != "retained" {
		t.Fatalf("archived SQLite lost the committed row: %q, %v", value, err)
	}
}
