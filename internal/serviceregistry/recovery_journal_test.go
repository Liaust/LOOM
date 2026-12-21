package serviceregistry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func recoveryJournalStore(t *testing.T) ApplicationStateStore {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return ApplicationStateStore{Root: root, OwnerUID: uint32(os.Geteuid())}
}

func recoveryJournalRead(t *testing.T, s ApplicationStateStore, p applicationRecoveryPolicy, now time.Time) applicationRecoveryJournalSnapshot {
	t.Helper()
	snapshot, err := s.readRecoveryJournal(p, now)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestRecoveryJournalObserveAndReopen(t *testing.T) {
	s := recoveryJournalStore(t)
	p, o, now := recoveryDecisionFixture()
	ctx := context.Background()
	if _, err := s.readRecoveryJournal(p, now); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("initial read: %v", err)
	}
	if entries, err := os.ReadDir(s.Root); err != nil || len(entries) != 0 {
		t.Fatalf("read changed the state directory: %v, %v", entries, err)
	}
	if _, err := s.observeRecoveryJournal(ctx, p, applicationRecoveryJournalRevision{}, o, now); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("insert without first-write authority: %v", err)
	}
	first := firstApplicationRecoveryJournalInsert(p)
	untrusted := o
	untrusted.Trusted = false
	if result, err := s.observeRecoveryJournal(ctx, p, first, untrusted, now); err != nil || result.Incident != nil {
		t.Fatalf("untrusted observation: %+v, %v", result, err)
	}
	if _, err := s.readRecoveryJournal(p, now); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("untrusted observation created state: %v", err)
	}

	failure := o
	o.Startup.State, o.Startup.ErrorCode, o.Startup.Current = "held", "application.action.active", nil
	result, err := s.observeRecoveryJournal(ctx, p, first, o, now)
	if err != nil || result.Incident == nil || result.Incident.Key != "" || result.Offer != nil {
		t.Fatalf("observe held owner: %+v, %v", result, err)
	}
	reopened := ApplicationStateStore{Root: s.Root, OwnerUID: s.OwnerUID}
	prior := recoveryJournalRead(t, reopened, p, now)
	if prior.incident.LastObserved != applicationRecoveryHold || !prior.incident.LastObservedAt.Equal(now) {
		t.Fatalf("reopened observation: %+v", prior.incident)
	}
	path := filepath.Join(s.Root, applicationRecoveryJournalKey(p)+".json")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.observeRecoveryJournal(ctx, p, first, failure, now); !errors.Is(err, errRecoveryJournalConflict) {
		t.Fatalf("attempted second first insert: %v", err)
	}
	result, err = reopened.observeRecoveryJournal(ctx, p, prior.revision, failure, now)
	if err != nil || result.Incident != nil || result.Offer != nil || result.Reason != "observation_replayed_or_late" {
		t.Fatalf("older failure passed a newer hold: %+v, %v", result, err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || recoveryJournalRead(t, reopened, p, now).revision != prior.revision {
		t.Fatalf("unchanged observation replaced the record: %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.observeRecoveryJournal(ctx, p, prior.revision, failure, now); !errors.Is(err, errRecoveryJournalMissing) {
		t.Fatalf("missing expected revision fell back to an insert: %v", err)
	}
}

func TestRecoveryJournalIndependentOwnersAndGenerations(t *testing.T) {
	s := recoveryJournalStore(t)
	original, o, now := recoveryDecisionFixture()
	otherOwner, otherGeneration := original, original
	otherOwner.Owner.Resource = "other-fixture"
	otherGeneration.Generation = strings.Repeat("d", 64)
	ctx := context.Background()
	for _, p := range []applicationRecoveryPolicy{original, otherOwner, otherGeneration} {
		o.Expectation.Owner, o.Startup.Owner, o.Boot.generation.Owner = p.Owner, p.Owner, p.Owner
		o.Generation, o.Boot.generation.ID = p.Generation, p.Generation
		o.Boot.generation.UID = applicationAccountUID(p.Owner)
		if p != original {
			if _, err := s.observeRecoveryJournal(ctx, p, firstApplicationRecoveryJournalInsert(original), o, now); !errors.Is(err, errRecoveryJournalMissing) {
				t.Fatalf("first-insert authority crossed a scope: %v", err)
			}
		}
		result, err := s.observeRecoveryJournal(ctx, p, firstApplicationRecoveryJournalInsert(p), o, now)
		if err != nil || result.Incident == nil || result.Incident.Key == "" {
			t.Fatalf("insert scoped owner and generation: %+v, %v", result, err)
		}
	}
	seen := map[applicationRecoveryJournalRevision]bool{}
	for _, p := range []applicationRecoveryPolicy{original, otherOwner, otherGeneration} {
		snapshot := recoveryJournalRead(t, s, p, now)
		if seen[snapshot.revision] || snapshot.incident.Owner != p.Owner || snapshot.incident.Generation != p.Generation {
			t.Fatal("an owner or generation shared journal state with another scope")
		}
		seen[snapshot.revision] = true
	}
	changedPolicy := original
	changedPolicy.MaxAttempts++
	if _, err := s.readRecoveryJournal(changedPolicy, now); err == nil {
		t.Fatal("changed policy served an existing budget")
	}
}

func TestRecoveryJournalRejectsInvalidState(t *testing.T) {
	for _, kind := range []string{"unknown field", "sparse", "oversized", "wrong generation", "insecure mode", "symlink", "hard link", "fifo", "insecure root"} {
		t.Run(kind, func(t *testing.T) {
			s := recoveryJournalStore(t)
			p, o, now := recoveryDecisionFixture()
			if err := s.checkRecoveryJournalRoot(p, now); err != nil {
				t.Fatal(err)
			}
			key := applicationRecoveryJournalKey(p)
			path := filepath.Join(s.Root, key+".json")
			write := func(content string) error { return os.WriteFile(path, []byte(content), 0600) }
			var err error
			switch kind {
			case "unknown field":
				err = write(`{"unexpected":true}`)
			case "sparse":
				err = write(`{"version":1}`)
			case "oversized":
				err = write(strings.Repeat(" ", applicationMaxBytes+1))
			case "wrong generation":
				incident := decideApplicationRecovery(p, nil, o, now).Incident
				incident.Generation = strings.Repeat("e", 64)
				err = s.write(key, incident)
			case "insecure mode":
				err = os.WriteFile(path, []byte("{}"), 0644)
			case "symlink":
				err = os.Symlink(filepath.Join(s.Root, "absent"), path)
			case "hard link":
				other := filepath.Join(s.Root, "linked")
				if err := os.WriteFile(other, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				err = os.Link(other, path)
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "insecure root":
				err = os.Chmod(s.Root, 0755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.readRecoveryJournal(p, now); err == nil || errors.Is(err, errRecoveryJournalMissing) {
				t.Fatalf("invalid state presented as usable or absent: %v", err)
			}
			if result, err := s.observeRecoveryJournal(context.Background(), p, firstApplicationRecoveryJournalInsert(p), o, now); err == nil || result.Incident != nil {
				t.Fatalf("invalid state was replaced as a first insert: %+v, %v", result, err)
			}
		})
	}
}

func TestRecoveryJournalObserveConcurrentCompareAndSwap(t *testing.T) {
	s := recoveryJournalStore(t)
	p, o, now := recoveryDecisionFixture()
	ctx := context.Background()
	if _, err := s.observeRecoveryJournal(ctx, p, firstApplicationRecoveryJournalInsert(p), o, now); err != nil {
		t.Fatal(err)
	}
	prior := recoveryJournalRead(t, s, p, now)
	later := now.Add(time.Second)
	recoveryDecisionObserveAt(&o, later)
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	for range cap(outcomes) {
		go func() {
			<-start
			_, err := s.observeRecoveryJournal(ctx, p, prior.revision, o, later)
			outcomes <- err
		}()
	}
	close(start)
	a, b := <-outcomes, <-outcomes
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, errRecoveryJournalConflict) {
		t.Fatalf("CAS outcomes: %v, %v", a, b)
	}
	after := recoveryJournalRead(t, s, p, later)
	if after.revision == prior.revision || !after.incident.LastObservedAt.Equal(later) {
		t.Fatal("successful observer failed to advance the watermark")
	}
}
