package cloudstorage

import (
	"context"
	"crypto/sha256"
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
	"loom.local/loom/internal/backupstrategy"
	"loom.local/loom/internal/testpg"
)

func TestFilesystemArchiveWithLocalBorg(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("LOOM_TEST_BORG_DISKS") != "1" {
		t.Skip("explicit Mac fixture uses two disposable disk images")
	}
	borg, err := exec.LookPath("borg")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mount := func(name, target string) {
		t.Helper()
		image := filepath.Join(parent, name+".dmg")
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(ctx, "hdiutil", "create", "-quiet", "-size", "40m", "-fs", "HFS+", "-volname", name, image).CombinedOutput(); err != nil {
			t.Fatalf("create fixture disk: %s (%v)", out, err)
		}
		if out, err := exec.CommandContext(ctx, "hdiutil", "attach", "-quiet", "-nobrowse", "-owners", "on", "-mountpoint", target, image).CombinedOutput(); err != nil {
			t.Fatalf("mount fixture disk: %s (%v)", out, err)
		}
		t.Cleanup(func() {
			if err := exec.Command("hdiutil", "detach", "-quiet", target).Run(); err != nil {
				t.Errorf("detach owned fixture disk: %v", err)
			}
		})
	}
	system := filepath.Join(parent, "system")
	mount("loom-system-fixture", system)
	data := filepath.Join(system, "data")
	mount("loom-data-fixture", data)
	foreign := filepath.Join(data, "foreign")
	mount("loom-foreign-fixture", foreign)

	fixture := newDirectArchiveCloudFixture(t)
	cfg := fixture.cfg
	cfg.StateDir = filepath.Join(parent, "cloud-state")
	cfg.Snapshots.Borg.Binary = borg
	cfg.Snapshots.Borg.RootSelection = BorgFilesystems
	cfg.Snapshots.Borg.FilesystemRoots = []string{system, data}
	cfg.Snapshots.Borg.FilesystemExclusions = []string{filepath.Join(system, "seal"), filepath.Join(system, "generated")}
	runner := NewBorgCommandRunner(cfg)
	interrupt := false
	runner.Exec = func(ctx context.Context, binary string, command BorgCommand, env []string) ([]byte, error) {
		if command.Name() == "create" && interrupt {
			return nil, context.Canceled
		}
		if command.Name() == "extract" && command.Dir != "" {
			index := slices.Index(command.Args, "extract") + 1
			command.Args = slices.Insert(slices.Clone(command.Args), index, "--noxattrs")
		}
		return defaultBorgExec(ctx, binary, command, env)
	}
	if _, err := runner.Run(ctx, BorgCommand{Args: []string{"init", "--encryption", "repokey-blake2"}}); err != nil {
		t.Fatal(err)
	}
	backend := BorgSnapshotBackend{Runner: runner}
	oldRequest := directArchiveV2Request(fixture)
	old, err := backend.ArchiveCanonicalRoots(ctx, DirectArchiveInput{Config: cfg, RequestV2: &oldRequest})
	if err != nil || !old.Committed {
		t.Fatalf("historical paired archive: %v", err)
	}
	wanted := []string{filepath.Join(system, "loose"), filepath.Join(system, ".hidden"), filepath.Join(data, "loose"),
		filepath.Join(data, ".hidden"), filepath.Join(data, "new-category", "item"),
		filepath.Join(system, "var/lib/loom-oc-personal/research/report.md")}
	unwanted := []string{filepath.Join(system, "seal"), filepath.Join(system, "generated", "copy"), filepath.Join(foreign, "remote-item"),
		filepath.Join(system, "var/lib/postgresql/fixture"), filepath.Join(system, "var/lib/systemd/credential.secret"),
		filepath.Join(system, "etc/credstore.encrypted/loom-openbao-seal-key"), filepath.Join(system, "var/lib/loom-oc-personal/state/fixture"),
		filepath.Join(system, "var/lib/loom-oc-personal/herdr.json"), filepath.Join(system, "var/lib/loom-oc-personal/.cache/node")}
	for _, file := range append(slices.Clone(wanted), unwanted...) {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("disposable fixture content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	profileRoot, policy, verifyProfile := wholeRootProfileFixture(t, data)
	native := filepath.Join(data, "application-data", "openclaw-recovery", "latest.tar.gz")
	if err := os.MkdirAll(filepath.Dir(native), 0700); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(ctx, "tar", "-czf", native, "-C", data, "new-category/item").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(native, 0600); err != nil {
		t.Fatal(err)
	}
	nativeBytes, err := os.ReadFile(native)
	if err != nil {
		t.Fatal(err)
	}
	packages := filepath.Join(data, "backups", "operational")
	dump := func(_ context.Context, destination string) error {
		return os.WriteFile(destination, []byte("PGDMP\x01filesystem fixture"), 0600)
	}
	pgDumpCore, pgDumpKnowledge := dump, dump
	var verifySQL func(string, string)
	if os.Getenv("LOOM_TEST_DB_URL") != "" {
		pgDumpCore, pgDumpKnowledge, verifySQL = filesystemSQLFixture(t)
	}
	pkg := createDirectOperationalPackageWithDump(t, packages, "operational-disk-fixture", 128, pgDumpCore, pgDumpKnowledge)
	roots, exclusions, err := FilesystemArchiveSelection(cfg, packages)
	if err != nil {
		t.Fatal(err)
	}
	request := DirectArchiveInput{
		Config: cfg, HermesPolicy: &policy,
		RequestV2: &backupstrategy.DirectArchiveRequestV2{
			Schema:              backupstrategy.DirectArchiveRequestSchemaV2,
			VerificationProfile: backupstrategy.DirectArchiveVerificationProfileRoutineIncrementalV1,
			RecoveryProfile:     backupstrategy.RecoveryProfileCoreOnly,
			NodeID:              oldRequest.NodeID, ArchiveClass: backupstrategy.DirectArchiveClassUserData,
			ArchiveRef: backupstrategy.DirectArchiveFilesystemRefPrefix + "fixture",
			CreatedAt:  time.Now().UTC(), Roots: roots, Exclusions: exclusions,
			OperationalPackage: backupstrategy.DirectArchiveOperationalPackage{
				Path: pkg.PackageDir, PackageID: pkg.Verification.PackageID, ManifestSHA256: pkg.ManifestSHA256,
			},
		},
	}
	withoutKnowledge := createDirectOperationalPackageWithDump(t, packages, "operational-disk-missing-knowledge", 128, pgDumpCore, nil)
	missingKnowledge := *request.RequestV2
	missingKnowledge.OperationalPackage = backupstrategy.DirectArchiveOperationalPackage{
		Path: withoutKnowledge.PackageDir, PackageID: withoutKnowledge.Verification.PackageID, ManifestSHA256: withoutKnowledge.ManifestSHA256,
	}
	if attempt, err := backend.ArchiveCanonicalRoots(ctx, DirectArchiveInput{Config: cfg, HermesPolicy: &policy, RequestV2: &missingKnowledge}); err == nil ||
		attempt.Committed || !strings.Contains(err.Error(), "verified Knowledge dump") {
		t.Fatalf("filesystem archive accepted a missing Knowledge dump: %v", err)
	}
	current, err := backend.ArchiveCanonicalRoots(ctx, request)
	if err != nil || !current.Committed {
		t.Fatalf("two-disk archive: %v", err)
	}
	missing := cfg
	missing.Snapshots.Borg.FilesystemRoots = []string{system, filepath.Join(data, "new-category")}
	if _, _, err := FilesystemArchiveSelection(missing, packages); err == nil {
		t.Fatal("an existing directory passed as a missing disk")
	}
	request.RequestV2.ArchiveRef = backupstrategy.DirectArchiveFilesystemRefPrefix + "interrupted"
	interrupt = true
	if attempt, err := backend.ArchiveCanonicalRoots(ctx, request); err == nil || attempt.Committed {
		t.Fatal("interrupted upload committed")
	}
	interrupt = false
	history, err := backend.List(ctx, SnapshotListInput{Config: cfg, NodeID: oldRequest.NodeID})
	if err != nil || history.Latest == nil || history.Latest.Archive != current.Archive {
		t.Fatalf("last successful archive changed after interruption: %v", err)
	}

	fetched, err := backend.Fetch(ctx, SnapshotFetchInput{Config: cfg, NodeID: oldRequest.NodeID, Ref: current.Archive, To: filepath.Join(parent, "restore")})
	if err != nil || fetched.Status != SnapshotStatusSucceeded {
		t.Fatalf("two-disk fetch: %+v %v", fetched.ExtractionVerification, err)
	}
	for _, source := range wanted {
		content, err := os.ReadFile(filepath.Join(fetched.TargetDir, strings.TrimPrefix(source, "/")))
		if err != nil || string(content) != "disposable fixture content" {
			t.Fatalf("restored file %q: %v", filepath.Base(source), err)
		}
	}
	for _, source := range unwanted {
		if _, err := os.Lstat(filepath.Join(fetched.TargetDir, strings.TrimPrefix(source, "/"))); !os.IsNotExist(err) {
			t.Fatalf("excluded file %q reached the restore: %v", filepath.Base(source), err)
		}
	}
	verifyProfile(filepath.Join(fetched.TargetDir, strings.TrimPrefix(profileRoot.Path, "/")))
	restoredNative := filepath.Join(fetched.TargetDir, strings.TrimPrefix(native, "/"))
	nativeRestoredBytes, err := os.ReadFile(restoredNative)
	if err != nil || sha256.Sum256(nativeRestoredBytes) != sha256.Sum256(nativeBytes) {
		t.Fatalf("native export bytes changed: %v", err)
	}
	step := func(member string) backup.DirectArchiveRecoveryStep {
		return func(_ context.Context, input backup.DirectArchiveRecoveryStepInput) (backup.DirectArchiveRecoveryStepResult, error) {
			if verifySQL != nil {
				verifySQL(input.PackageDir, member)
			}
			return backup.DirectArchiveRecoveryStepResult{Status: "succeeded", PackageID: input.PackageID,
				ManifestSHA256: input.ManifestSHA256, SchemaHead: input.SchemaHead}, nil
		}
	}
	drillInput := backup.DirectArchiveRestoreDrillInput{
		ArchiveRoot: fetched.TargetDir, ExpectedManifestSHA256: current.ManifestSHA256, ExpectedRepository: fetched.Repository,
		ExpectedArchive: fetched.Archive, V2UserSymlinkTargets: fetched.V2UserSymlinkTargets,
		OperationalRestore: step("postgres.dump"),
	}
	if result, err := backup.RunDirectArchiveRestoreDrill(ctx, drillInput); err == nil || result.OperationalRecovery.Status != "" {
		t.Fatal("strict disk restore started without a Knowledge destination")
	}
	drillInput.KnowledgeRestore = step("knowledge.dump")
	restored, err := backup.RunDirectArchiveRestoreDrill(ctx, drillInput)
	if err != nil {
		t.Fatal(err)
	}
	proof := SummarizeRestoreProof(CloudRestoreDrillResult{Status: restored.Status, Backend: fetched.Backend, Repository: fetched.Repository,
		Archive: fetched.Archive, Ref: fetched.Ref, StagingDir: fetched.TargetDir, Fetch: fetched, DirectResult: &restored}, fetched.Ref)
	if proof.Status != RestoreProofRestored || proof.DirectManifestSHA256 != current.ManifestSHA256 {
		t.Fatalf("strict restore did not bind both databases to the exact archive: %+v", proof)
	}
	recordVerifiedFilesystemRestore(cfg, restored)
	statusDirectory, err := openRestoreFailureDirectory(verifiedFilesystemRestoreDirectory(cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(statusDirectory)
	evidence := readVerifiedFilesystemRestore(statusDirectory, cfg, time.Now().UTC())
	if evidence == nil || evidence.ArchiveRef != current.ArchiveRef || evidence.ManifestSHA256 != proof.DirectManifestSHA256 {
		t.Fatal("status lost the exact verified database restore")
	}
	otherRepository := cfg
	otherRepository.Snapshots.Borg.Repository = filepath.Join(parent, "other-repository")
	if readVerifiedFilesystemRestore(statusDirectory, otherRepository, time.Now().UTC()) != nil {
		t.Fatal("status attributed recovery to a different Borg repository")
	}
	if verifySQL == nil {
		t.Log("verified strict recovery orchestration with synthetic dump metadata; native SQL round trip requires the approved socket fixture")
	}
	oldFetch, err := backend.Fetch(ctx, SnapshotFetchInput{Config: cfg, NodeID: oldRequest.NodeID, Ref: old.Archive, To: filepath.Join(parent, "historical")})
	if err != nil || oldFetch.Status != SnapshotStatusSucceeded || oldFetch.Checks["provenance_package"] != SnapshotStatusSucceeded {
		t.Fatalf("old paired archive became unreadable: %v", err)
	}

	// Knowledge can be enabled before switching the Borg selection.
	paired := oldRequest
	paired.ArchiveRef = "history-knowledge-enabled"
	paired.OperationalPackage = request.RequestV2.OperationalPackage
	withSQL, err := backend.ArchiveCanonicalRoots(ctx, DirectArchiveInput{Config: cfg, RequestV2: &paired})
	if err != nil || !withSQL.Committed {
		t.Fatalf("paired archive with Knowledge: %v", err)
	}
	combined, err := backend.Fetch(ctx, SnapshotFetchInput{Config: cfg, NodeID: paired.NodeID, Ref: withSQL.Archive, To: filepath.Join(parent, "paired-sql")})
	if err != nil || combined.Status != SnapshotStatusSucceeded || combined.ExtractionVerification == nil ||
		combined.ExtractionVerification.Checks["knowledge_package"] != SnapshotStatusSucceeded {
		t.Fatalf("paired archive lost Knowledge: %v", err)
	}
	result, err := backup.RunDirectArchiveRestoreDrill(ctx, backup.DirectArchiveRestoreDrillInput{
		ArchiveRoot: combined.TargetDir, ExpectedManifestSHA256: withSQL.ManifestSHA256, ExpectedRepository: combined.Repository,
		ExpectedArchive: combined.Archive, V2UserSymlinkTargets: combined.V2UserSymlinkTargets,
		OperationalRestore: exactRecoveryStep, KnowledgeRestore: step("knowledge.dump"), ProvenanceRestore: exactRecoveryStep,
	})
	if err != nil || result.KnowledgeRecovery.Status != SnapshotStatusSucceeded || !matchesRestoredPackages(&result) {
		t.Fatalf("paired recovery failed to bind the Knowledge package: %v", err)
	}
}

func TestBorgFilesystemSelectionKeepsSameDeviceSelfBinds(t *testing.T) {
	table := `11 2 8:1 / / rw - ext4 /dev/fixture rw
12 11 8:1 /etc /etc ro - ext4 /dev/fixture rw
13 11 8:1 /home /home ro - ext4 /dev/fixture rw
14 11 8:1 /root /root ro - ext4 /dev/fixture rw
15 11 8:1 /usr /usr ro - ext4 /dev/fixture rw
16 11 8:2 / /srv/loom rw - ext4 /dev/data rw
17 16 0:44 / /srv/loom/foreign rw - nfs fixture:/data rw
`
	mounts, err := parseArchiveMounts(strings.NewReader(table))
	if err != nil {
		t.Fatal(err)
	}
	roots := []backupstrategy.DirectArchiveRoot{
		{Name: backupstrategy.SystemFilesystemArchiveRoot, Path: "/"},
		{Name: backupstrategy.DataFilesystemArchiveRoot, Path: "/srv/loom"},
	}
	var cfg Config
	cfg.Snapshots.Borg.Repository = t.TempDir()
	_, exclusions, err := filesystemArchiveSelection(cfg, roots, mounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"/etc/fixture", "/home/fixture", "/root/fixture", "/usr/fixture", "/srv/loom/fixture",
		"/var/lib/loom-oc-personal/.notes", "/var/lib/loom-oc-personal/state-of-research.md"} {
		if backupstrategy.FilesystemPackageExcluded(roots, exclusions, kept) {
			t.Errorf("durable source was excluded: %s", kept)
		}
	}
	for _, omitted := range []string{"/srv/loom/foreign/fixture", "/var/lib/postgresql/fixture", "/var/lib/loom-oc-personal/state/fixture"} {
		if !backupstrategy.FilesystemPackageExcluded(roots, exclusions, omitted) {
			t.Errorf("foreign or raw state was selected: %s", omitted)
		}
	}
}

func filesystemSQLFixture(t *testing.T) (func(context.Context, string) error, func(context.Context, string) error, func(string, string)) {
	t.Helper()
	// One volume and two databases form the owned SQL fixture. Each restore
	// uses a separate empty database and no worker or application is started.
	core, coreURL, _ := testpg.NewWithURL(t)
	knowledge, knowledgeURL := testpg.NewEmpty(t)
	for _, db := range []struct {
		exec func(context.Context, string) error
	}{
		{func(ctx context.Context, query string) error { _, err := core.ExecContext(ctx, query); return err }},
		{func(ctx context.Context, query string) error { _, err := knowledge.ExecContext(ctx, query); return err }},
	} {
		if err := db.exec(t.Context(), `CREATE TABLE public.disk_fixture (value text); INSERT INTO public.disk_fixture VALUES ('pre-capture'); CREATE VIEW public.disk_fixture_view AS SELECT value FROM public.disk_fixture`); err != nil {
			t.Fatal(err)
		}
	}
	dumpFor := func(url string) func(context.Context, string) error {
		return func(ctx context.Context, path string) error {
			return exec.CommandContext(ctx, "pg_dump", "--format=custom", "--no-owner", "--no-acl", "--file", path, "--dbname", url).Run()
		}
	}
	return dumpFor(coreURL), dumpFor(knowledgeURL), func(dir, file string) {
		target, targetURL := testpg.NewEmpty(t)
		if err := exec.CommandContext(t.Context(), "pg_restore", "--exit-on-error", "--no-owner", "--no-acl", "--dbname", targetURL, filepath.Join(dir, file)).Run(); err != nil {
			t.Fatalf("native PostgreSQL restore: %v", err)
		}
		var value string
		if err := target.QueryRowContext(t.Context(), "SELECT value FROM public.disk_fixture_view").Scan(&value); err != nil || value != "pre-capture" {
			t.Fatalf("restored view did not recover its table: %q, %v", value, err)
		}
	}
}
