package cloudstorage

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/backup"
	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/hermesprofile"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
)

func TestWholeRootArchiveWithLocalBorg(t *testing.T) {
	binary, err := exec.LookPath("borg")
	if err != nil {
		t.Skip("Borg is required for the local archive fixture")
	}
	fixture := newDirectArchiveCloudFixture(t)
	fixture.cfg.Snapshots.Borg.Binary = binary
	fixture.cfg.Snapshots.Borg.Repository = filepath.Join(t.TempDir(), "repository")
	runner := NewBorgCommandRunner(fixture.cfg)
	if runtime.GOOS == "darwin" {
		// As in the native recovery fixture, macOS refuses to reapply its
		// protected provenance xattr to the read-only package members.
		runner.Exec = func(ctx context.Context, binary string, command BorgCommand, env []string) ([]byte, error) {
			if command.Name() == "extract" && command.Dir != "" {
				index := slices.Index(command.Args, "extract") + 1
				command.Args = slices.Insert(slices.Clone(command.Args), index, "--noxattrs")
			}
			return defaultBorgExec(ctx, binary, command, env)
		}
	}
	if _, err := runner.Run(t.Context(), BorgCommand{Args: []string{"init", "--encryption", "none"}}); err != nil {
		t.Fatal(err)
	}
	backend := BorgSnapshotBackend{Runner: runner}
	historical := directArchiveV2Request(fixture)
	old, err := backend.ArchiveCanonicalRoots(t.Context(), DirectArchiveInput{Config: fixture.cfg, RequestV2: &historical})
	if err != nil || !old.Committed {
		t.Fatalf("historical capture: %v", err)
	}
	box := historical.Roots[0].Path
	storage := filepath.Join(t.TempDir(), "storage")
	company := filepath.Join(t.TempDir(), "company")
	companyStorage := filepath.Join(storage, "Boxes", "company")
	imports := filepath.Join(storage, "imports")
	files := []string{
		filepath.Join(box, "NewCategory", "item"), filepath.Join(box, "loose"),
		filepath.Join(company, "Elsewhere", "item"), filepath.Join(company, "loose"),
		filepath.Join(storage, "Uncatalogued", "item"), filepath.Join(storage, "loose"),
		filepath.Join(companyStorage, "Uncatalogued", "item"), filepath.Join(companyStorage, "loose"),
		filepath.Join(imports, "retained"),
	}
	excluded := []string{
		filepath.Join(box, ".loom-acceptance", "excluded"),
		filepath.Join(storage, "exports", "generated"),
		filepath.Join(storage, "Boxes", "company-extra", "other-owner"),
	}
	for _, file := range append(append([]string(nil), files...), excluded...) {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("fixture payload\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(box, "external-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	request := historical
	request.ArchiveRef = backupstrategy.DirectArchiveCoreRefPrefix + "fixture"
	request.RecoveryProfile = backupstrategy.RecoveryProfileCoreOnly
	request.ProvenancePackage = backupstrategy.DirectArchiveProvenancePackage{}
	request.Roots = []backupstrategy.DirectArchiveRoot{
		{Name: backupstrategy.MainBoxArchiveRoot, Path: box}, {Name: backupstrategy.UserStorageArchiveRoot, Path: storage},
		{Name: "box_company_source", Path: company}, {Name: "box_company_archive", Path: companyStorage},
		{Name: "imports", Path: imports},
	}
	request.Exclusions = []backupstrategy.DirectArchiveExclusion{
		{Root: backupstrategy.MainBoxArchiveRoot, RelativePath: ".loom-acceptance"},
		{Root: backupstrategy.UserStorageArchiveRoot, RelativePath: "exports"},
	}
	var verifyCore func(string)
	if os.Getenv("LOOM_TEST_DB_URL") != "" {
		request.OperationalPackage, verifyCore = wholeRootCoreFixture(t)
	}
	profile, policy, verifyProfile := wholeRootProfileFixture(t)
	request.Roots = append(request.Roots, profile)
	current, err := backend.ArchiveCanonicalRoots(t.Context(), DirectArchiveInput{Config: fixture.cfg, RequestV2: &request, HermesPolicy: &policy})
	if err != nil || !current.Committed {
		t.Fatalf("whole-root capture: %v", err)
	}
	for _, root := range backupcoverage.CloudRootsFromManifest(old.ManifestV2, old.ManifestSHA256) {
		if root.Name == backupstrategy.MainBoxArchiveRoot || root.Name == backupstrategy.UserStorageArchiveRoot {
			t.Fatal("old archive acquired whole-root evidence")
		}
	}
	rootHistory := backupcoverage.CloudRootsFromManifest(current.ManifestV2, current.ManifestSHA256)
	if len(rootHistory) != len(request.Roots)-1 || slices.ContainsFunc(rootHistory, func(root backupcoverage.CloudRootEvidence) bool { return root.Name == "agents" }) {
		t.Fatal("root receipt broadened profile-specific recovery into whole agent-state coverage")
	}

	target := filepath.Join(t.TempDir(), "fetch")
	fetched, err := backend.Fetch(t.Context(), SnapshotFetchInput{Config: fixture.cfg, NodeID: request.NodeID, Ref: current.Archive, To: target})
	if err != nil || fetched.ExtractionVerification == nil || fetched.ExtractionVerification.Status != SnapshotStatusSucceeded {
		t.Fatalf("isolated verified fetch: %v", err)
	}
	target = fetched.TargetDir
	if fetched.RecoveryProfile != backupstrategy.RecoveryProfileCoreOnly || fetched.Checks["provenance_package"] != "" {
		t.Fatal("Core-only fetch did not preserve the authenticated package profile")
	}
	receiptPath := filepath.Join(t.TempDir(), "verified-fetch.json")
	writeReceipt := func(v SnapshotFetchResult) {
		t.Helper()
		raw, err := json.Marshal(response.Success("fixture", v))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(receiptPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeReceipt(fetched)
	proof, err := ReadWholeRootRecovery(receiptPath, time.Now())
	if err != nil || proof.ManifestSHA256 != current.ManifestSHA256 || proof.ManifestV2.ArchiveRef != request.ArchiveRef {
		t.Fatalf("the real extraction did not establish exact recovery: %v", err)
	}
	for _, alter := range []func(*SnapshotFetchResult){
		func(v *SnapshotFetchResult) { v.Ref = "wrong" },
		func(v *SnapshotFetchResult) { v.RecoveryProfile = "" },
		func(v *SnapshotFetchResult) { v.DirectArchiveManifestSHA256 = strings.Repeat("a", 64) },
		func(v *SnapshotFetchResult) { v.Copy.DryRun = true },
		func(v *SnapshotFetchResult) { v.ExtractionVerification = nil },
	} {
		wrong := fetched
		alter(&wrong)
		writeReceipt(wrong)
		if _, err := ReadWholeRootRecovery(receiptPath, time.Now()); err == nil {
			t.Fatal("inexact or incomplete extraction was accepted")
		}
	}
	if verifyCore != nil {
		restored, err := backup.RunDirectArchiveRestoreDrill(t.Context(), backup.DirectArchiveRestoreDrillInput{
			ArchiveRoot: target, ExpectedManifestSHA256: current.ManifestSHA256,
			ExpectedRepository: fetched.Repository, ExpectedArchive: fetched.Archive,
			V2UserSymlinkTargets: fetched.V2UserSymlinkTargets,
			OperationalRestore: func(_ context.Context, step backup.DirectArchiveRecoveryStepInput) (backup.DirectArchiveRecoveryStepResult, error) {
				verifyCore(step.PackageDir)
				return backup.DirectArchiveRecoveryStepResult{Status: SnapshotStatusSucceeded, PackageID: step.PackageID,
					ManifestSHA256: step.ManifestSHA256, SchemaHead: step.SchemaHead}, nil
			},
		})
		if err != nil {
			t.Fatalf("restore Core-only archive: %v", err)
		}
		drill := CloudRestoreDrillResult{Status: restored.Status, Backend: fetched.Backend, Repository: fetched.Repository,
			Archive: fetched.Archive, Ref: fetched.Ref, StagingDir: target, Fetch: fetched, DirectResult: &restored}
		proof := SummarizeRestoreProof(drill, fetched.Ref)
		if proof.Status != RestoreProofRestored || proof.DirectManifestSHA256 != current.ManifestSHA256 || proof.RecoveryProfile != fetched.RecoveryProfile {
			t.Fatalf("strict proof did not bind the exact restored Core-only archive: %+v fetch_match=%t packages_match=%t ref_match=%t archive_match=%t root_match=%t fetch_checks=%v plan_checks=%v",
				proof, matchesRestoreFetch(drill, fetched.Ref), matchesRestoredPackages(&restored), restored.Plan.ArchiveRef == fetched.Ref,
				restored.Plan.Archive == fetched.Archive, restored.Plan.ArchiveRoot == fetched.TargetDir, fetched.Checks, restored.Plan.Extraction.Checks)
		}
		t.Log("restored the authenticated Core-only archive and matched its schema, fixture row and strict proof")
	}
	replay, err := backend.ArchiveCanonicalRoots(t.Context(), DirectArchiveInput{Config: fixture.cfg, RequestV2: &request, HermesPolicy: &policy})
	if err != nil || !replay.Idempotent || replay.ManifestSHA256 != current.ManifestSHA256 {
		t.Fatalf("replay did not bind the same Core-only archive: %v", err)
	}
	verified, err := backend.Verify(t.Context(), SnapshotVerifyInput{Config: fixture.cfg, NodeID: request.NodeID, Ref: current.Archive,
		SnapshotVerifyOptions: SnapshotVerifyOptions{Profile: SnapshotVerifyProfileMetadata, RootEvidence: true}})
	summary := SummarizeSnapshotRecoverySet(verified)
	if err != nil || summary.RecoveryProfile != backupstrategy.RecoveryProfileCoreOnly || !summary.OperationalPackage || summary.ProvenancePackage {
		t.Fatalf("metadata verification did not preserve the Core-only recovery profile: %v", err)
	}

	legacyTarget := filepath.Join(t.TempDir(), "legacy-fetch")
	legacy, err := backend.Fetch(t.Context(), SnapshotFetchInput{Config: fixture.cfg, NodeID: historical.NodeID, Ref: old.Archive, To: legacyTarget})
	if err != nil || legacy.Status != SnapshotStatusSucceeded || legacy.RecoveryProfile != "" || legacy.Checks["provenance_package"] != SnapshotStatusSucceeded {
		t.Fatalf("historical paired archive did not verify both packages: %v", err)
	}
	legacyInput := backup.DirectArchiveRestoreDrillInput{ArchiveRoot: legacy.TargetDir, ExpectedManifestSHA256: old.ManifestSHA256,
		ExpectedRepository: legacy.Repository, ExpectedArchive: legacy.Archive, V2UserSymlinkTargets: legacy.V2UserSymlinkTargets}
	legacyPlan, err := backup.PlanDirectArchiveRestoreDrill(t.Context(), legacyInput)
	if err != nil || legacyPlan.ProvenancePackageID != old.ProvenancePackageID {
		t.Fatalf("historical strict plan lost its ledger: %v", err)
	}
	if err := os.Rename(legacyPlan.ProvenancePackageDir, legacyPlan.ProvenancePackageDir+".displaced"); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.PlanDirectArchiveRestoreDrill(t.Context(), legacyInput); err == nil {
		t.Fatal("historical strict plan accepted a missing ledger")
	}

	inventory, err := borgRetentionInventory(t.Context(), runner, fixture.cfg)
	if err != nil || len(inventory) != 2 {
		t.Fatalf("authenticate mixed Borg retention inventory: %v", err)
	}
	plan, err := PlanGFSRetention(request.NodeID, fixture.cfg.Snapshots.Borg.Repository, "fixture", inventory, time.Now())
	if err != nil || plan.ArchiveGlob != directArchiveCoreRetentionGlob(request.NodeID) || plan.LatestKeptRef != current.ArchiveRef ||
		len(plan.Kept) != 2 || len(plan.Remove) != 0 {
		t.Fatalf("Core-only retention did not protect the paired archive: %+v, %v", plan, err)
	}
	archivedPath := func(source string) string {
		return filepath.Join(target, strings.TrimPrefix(source, string(filepath.Separator)))
	}
	if fetched.ExtractionVerification.Checks["native_recovery_packages"] != SnapshotStatusSucceeded {
		t.Fatal("fetch did not validate the authenticated profile payload")
	}
	verifyProfile(archivedPath(profile.Path))
	for _, file := range files {
		if actual, err := os.ReadFile(archivedPath(file)); err != nil || string(actual) != "fixture payload\n" {
			t.Fatalf("captured file %s: %v", filepath.Base(file), err)
		}
	}
	for _, file := range append(excluded, outside) {
		if _, err := os.Lstat(archivedPath(file)); !os.IsNotExist(err) {
			t.Fatalf("excluded file %s: %v", filepath.Base(file), err)
		}
	}
	if got, err := os.Readlink(archivedPath(link)); err != nil || got != outside {
		t.Fatalf("external link was not preserved as a leaf: %v", err)
	}
	manifest, err := readAuthenticatedDirectArchiveManifest(t.Context(), runner, fixture.cfg, current.Archive)
	if err != nil {
		t.Fatal(err)
	}
	nativePackage := manifest.ManifestV2.HermesRecovery[0]
	profileFile := filepath.Join(archivedPath(nativePackage.Path), hermesprofile.PayloadFile)
	if err := os.Chmod(profileFile, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profileFile, []byte("edited after extraction"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(profileFile, 0440); err != nil {
		t.Fatal(err)
	}
	manifest.V2UserSymlinkTargets = fetched.V2UserSymlinkTargets
	verification, err := backupstrategy.VerifyExtractedDirectArchive(t.Context(), target, manifest)
	if err != nil || verification.Status == SnapshotStatusSucceeded || !slices.Contains(verification.Errors, "extracted native recovery package does not match authenticated archive evidence") {
		t.Fatalf("changed native package was accepted: %v", err)
	}

}

// Build a retained native ZIP in the owner's compatible format. This fixture
// exercises the production signed reader; capture of a running profile belongs
// to the platform's installed Hermes publisher.
func wholeRootProfileFixture(t *testing.T, parent ...string) (backupstrategy.DirectArchiveRoot, hermesprofile.Policy, func(string)) {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is required for the native profile fixture")
	}
	base := t.TempDir()
	if len(parent) != 0 {
		base = parent[0]
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(base, ".loom-acceptance", "profile")
	const id = "native-fixture"
	packageDir := filepath.Join(workspace, "recovery", id)
	if err := os.MkdirAll(packageDir, 0750); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(base, "profile-state.db")
	if err := exec.CommandContext(t.Context(), sqlite, state, `CREATE TABLE memory (body TEXT); INSERT INTO memory VALUES ('retained-profile-state');`).Run(); err != nil {
		t.Fatal(err)
	}
	stateBytes, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	manifest := hermesprofile.Manifest{Schema: hermesprofile.Schema, ID: id, Version: hermesprofile.Version, Revision: hermesprofile.Revision, Workspace: workspace, Profile: filepath.Join(workspace, ".hermes"), BinarySHA256: strings.Repeat("a", 64), CreatedAt: time.Now().UTC()}
	var payload bytes.Buffer
	writer := zip.NewWriter(&payload)
	for _, entry := range []struct {
		name string
		data []byte
	}{{"SOUL.md", []byte("fixture profile")}, {"config.yaml", []byte("memory: {}\n")}, {"state.db", stateBytes}} {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(0600)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatal(err)
		}
		size, sha := int64(len(entry.data)), digest(entry.data)
		manifest.Inventory = append(manifest.Inventory, hermesprofile.File{Path: entry.name, Size: size, SHA256: sha, Mode: 0600})
		manifest.Sources = append(manifest.Sources, hermesprofile.Source{Path: entry.name, Identity: hermesprofile.Identity{Mode: unix.S_IFREG | 0600, Size: size, Links: 1}, SHA256: sha, OnlineDatabase: entry.name == "state.db"})
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	manifest.Payload = hermesprofile.File{Path: hermesprofile.PayloadFile, Size: int64(payload.Len()), SHA256: digest(payload.Bytes()), Mode: 0440}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := json.Marshal(struct {
		Manifest  json.RawMessage `json:"manifest"`
		Signature string          `json:"signature"`
	}{raw, hex.EncodeToString(ed25519.Sign(key, raw))})
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{hermesprofile.ManifestFile: signed, hermesprofile.PayloadFile: payload.Bytes()} {
		if err := os.WriteFile(filepath.Join(packageDir, name), data, 0440); err != nil {
			t.Fatal(err)
		}
	}
	return backupstrategy.DirectArchiveRoot{Name: "agents", Path: workspace}, hermesprofile.Policy{Workspace: workspace, Enabled: true, PublicKey: pub}, func(extracted string) {
		restored, err := filepath.EvalSymlinks(filepath.Join(extracted, "recovery", id))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hermesprofile.Verify(t.Context(), restored, workspace, pub); err != nil {
			t.Fatal(err)
		}
		archive, err := zip.OpenReader(filepath.Join(restored, hermesprofile.PayloadFile))
		if err != nil {
			t.Fatal(err)
		}
		defer archive.Close()
		entry, err := archive.Open("state.db")
		if err != nil {
			t.Fatal(err)
		}
		defer entry.Close()
		data, err := io.ReadAll(io.LimitReader(entry, 1<<20))
		if err != nil || len(data) >= 1<<20 {
			t.Fatalf("read verified native fixture: %v", err)
		}
		destination := filepath.Join(t.TempDir(), "restored-profile.db")
		if err := os.WriteFile(destination, data, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := exec.CommandContext(t.Context(), sqlite, "-readonly", destination, "SELECT body FROM memory;").Output()
		if err != nil || strings.TrimSpace(string(got)) != "retained-profile-state" {
			t.Fatalf("incorrect recovered profile state %q: %v", got, err)
		}
		t.Log("verified archived native profile and read its recovered SQLite state")
	}
}

func wholeRootCoreFixture(t *testing.T) (backupstrategy.DirectArchiveOperationalPackage, func(string)) {
	t.Helper()
	ctx := t.Context()
	source, sourceURL, _ := testpg.NewWithURL(t)
	target, targetURL := testpg.NewEmpty(t)
	if _, err := source.ExecContext(ctx, `CREATE TABLE public.protection_probe (revision text PRIMARY KEY); INSERT INTO public.protection_probe VALUES ('known-before-capture')`); err != nil {
		t.Fatal(err)
	}
	migrationsDir := filepath.Join("..", "..", "migrations")
	schemaHead, err := migrations.LatestVersion(migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	pkg := createDirectOperationalPackageWithDump(t, t.TempDir(), "protection-core", schemaHead, func(ctx context.Context, destination string) error {
		return exec.CommandContext(ctx, "pg_dump", "--format=custom", "--no-owner", "--no-acl", "--file", destination, "--dbname", sourceURL).Run()
	})
	if _, err := source.ExecContext(ctx, `UPDATE public.protection_probe SET revision='newer-live-fixture'`); err != nil {
		t.Fatal(err)
	}
	return backupstrategy.DirectArchiveOperationalPackage{Path: pkg.PackageDir, ManifestSHA256: pkg.ManifestSHA256, PackageID: pkg.Verification.PackageID, ExpectedSchemaHead: &schemaHead}, func(dir string) {
		verification, err := backupstrategy.VerifyOperationalPackage(ctx, backupstrategy.OperationalPackageVerificationInput{
			PackageDir: dir, ExpectedPackageID: pkg.Verification.PackageID, ExpectedManifestSHA256: pkg.ManifestSHA256, ExpectedSchemaHead: &schemaHead,
		})
		if err != nil || verification.Status != SnapshotStatusSucceeded || verification.Manifest == nil {
			t.Fatalf("fetched Core package verification failed: %v", err)
		}
		for _, artifact := range verification.Manifest.Artifacts {
			if artifact.Kind == backupstrategy.OperationalArtifactPostgresDump {
				if err := exec.CommandContext(ctx, "pg_restore", "--exit-on-error", "--no-owner", "--no-acl", "--dbname", targetURL, filepath.Join(dir, artifact.Path)).Run(); err != nil {
					t.Fatalf("restore into the isolated Core target: %v", err)
				}
			}
		}
		var restored string
		if err := target.QueryRowContext(ctx, `SELECT revision FROM public.protection_probe`).Scan(&restored); err != nil || restored != "known-before-capture" {
			t.Fatalf("wrong Core recovery point: %q, %v", restored, err)
		}
		status := migrations.Status(ctx, targetURL, migrationsDir)
		if status.Status != "ok" || status.CurrentVersion != schemaHead || status.Pending != 0 {
			t.Fatalf("restored Core schema did not match: %+v", status)
		}
	}
}

func TestWholeRootArchiveRejectsNestedMounts(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roots := []backupstrategy.DirectArchiveRoot{{Name: backupstrategy.MainBoxArchiveRoot, Path: root}}
	held := filepath.Join(root, "managed")
	foreign := filepath.Join(root, "surprise")
	if err := rejectNestedArchiveMounts(roots, []string{held}, []string{root, filepath.Join(held, "mounted")}); err != nil {
		t.Fatal(err)
	}
	if err := rejectNestedArchiveMounts(roots, []string{held}, []string{foreign}); err == nil {
		t.Fatal("an unrelated submount was silently accepted")
	}
}

func TestWholeRootArchiveLinuxMountTable(t *testing.T) {
	table := `11 2 8:1 / / rw - ext4 /dev/fixture rw
12 11 8:1 /box/.loom /box/.loom rw - ext4 /dev/fixture rw
13 11 8:1 /foreign /box/side rw - ext4 /dev/fixture rw
14 11 8:3 / /box/other\040disk rw - ext4 /dev/second rw
15 14 8:3 /nested /box/other\040disk/nested rw - ext4 /dev/second rw
`
	mounts, err := parseArchiveMounts(strings.NewReader(table))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(mounts)
	if want := []string{"/", "/box/other disk", "/box/side"}; !slices.Equal(mounts, want) {
		t.Fatalf("foreign submounts = %v, want %v", mounts, want)
	}
}

func TestWholeRootArchiveDetectsSourceReplacement(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "box")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, filepath.Join(parent, "previous-box")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if sameArchiveSourceRoots([]os.FileInfo{before}, []os.FileInfo{after}) {
		t.Fatal("same path replaced by a different directory was accepted")
	}
}
