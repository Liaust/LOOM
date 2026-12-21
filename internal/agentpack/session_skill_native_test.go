package agentpack

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type nativeSkillOwnerFunc func(context.Context, SkillOfferBinding, []NativeSkillTarget) (NativeSkillSessionReceipt, error)

func (f nativeSkillOwnerFunc) ReadNativeSkillEvidence(ctx context.Context, binding SkillOfferBinding, targets []NativeSkillTarget) (NativeSkillSessionReceipt, error) {
	return f(ctx, binding, targets)
}

func sessionNativeFixture(t *testing.T, reader *SessionSkillReader, offer *ReviewedSkillOffer) (*NativeSkillSessionReceipt, NativeSkillObservation) {
	t.Helper()
	local := readFixtureInventory(t, reader.ReleaseRoot.Path, SkillInventoryOptions{Name: "fixture-skill"}).Skills[0]
	shared := NativeSkillObservation{
		Kind: NativeSkillShared, SourceRevision: *local.SourceRevision,
		ReviewRevision: ReviewedSkillRevision(offer.Binding.Pack, local),
	}
	receipt := &NativeSkillSessionReceipt{Binding: offer.Binding}
	reader.Loader = NativeSkillLoader{
		Runtime: offer.Binding.Authorization.Scope.Runtime, ProfileID: offer.Binding.Authorization.Scope.ProfileID,
		Owner: nativeSkillOwnerFunc(func(context.Context, SkillOfferBinding, []NativeSkillTarget) (NativeSkillSessionReceipt, error) {
			return *receipt, nil
		}),
	}
	return receipt, shared
}

func requireSessionSkillStates(t *testing.T, reader SessionSkillReader, scope SkillSessionScope, installed, loaded SessionSkillState) SessionSkillEvidence {
	t.Helper()
	results, err := reader.Read(context.Background(), scope, "fixture-skill")
	if err != nil || len(results) != 1 || results[0].Installed != installed || results[0].Loaded != loaded {
		t.Fatalf("expected installed=%s, loaded=%s: %#v (%v)", installed, loaded, results, err)
	}
	return results[0]
}

func TestSessionSkillProjectsNativeInstallationAndLoadIndependently(t *testing.T) {
	reader, auth, offer := sessionSkillFixture(t)
	receipt, shared := sessionNativeFixture(t, &reader, offer)
	absent := NativeSkillObservation{Kind: NativeSkillAbsent}
	private := NativeSkillObservation{Kind: NativeSkillPrivateOverride}
	different := shared
	different.SourceRevision = "sha256:" + strings.Repeat("a", 64)
	incomplete := NativeSkillObservation{Kind: NativeSkillShared, SourceRevision: shared.SourceRevision}
	for _, test := range []struct {
		name                    string
		installed, loaded       NativeSkillObservation
		wantInstalled, wantLoad SessionSkillState
	}{
		{"neither reported", NativeSkillObservation{}, NativeSkillObservation{}, SessionSkillNotReported, SessionSkillNotReported},
		{"disk only", shared, NativeSkillObservation{}, SessionSkillReviewedShared, SessionSkillNotReported},
		{"explicit absence", absent, absent, SessionSkillAbsent, SessionSkillAbsent},
		{"unloaded on disk", shared, absent, SessionSkillReviewedShared, SessionSkillAbsent},
		{"native load only", NativeSkillObservation{}, shared, SessionSkillNotReported, SessionSkillReviewedShared},
		{"exact shared load", shared, shared, SessionSkillReviewedShared, SessionSkillReviewedShared},
		{"other installed bytes", different, different, SessionSkillDifferentRevision, SessionSkillDifferentRevision},
		{"same-name private override", private, private, SessionSkillPrivateOverride, SessionSkillPrivateOverride},
		{"private load overrides shared install", shared, private, SessionSkillReviewedShared, SessionSkillPrivateOverride},
		{"conflicting installation", different, shared, SessionSkillDifferentRevision, SessionSkillUnverified},
		{"incomplete shared receipt", shared, incomplete, SessionSkillReviewedShared, SessionSkillUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			receipt.Skills = []NativeSessionSkill{{Name: "fixture-skill", Installed: test.installed, Loaded: test.loaded}}
			requireSessionSkillStates(t, reader, auth.Scope, test.wantInstalled, test.wantLoad)
		})
	}
}

func TestSessionSkillRejectsStaleOrConflictingNativeReceipts(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*NativeSkillSessionReceipt)
	}{
		{"other actor", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Scope.ActorID = "other" }},
		{"other runtime", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Scope.Runtime = "other" }},
		{"other profile", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Scope.ProfileID = "other" }},
		{"replay from another session", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Scope.SessionID = "previous-session" }},
		{"other Box", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Scope.BoxID = "other" }},
		{"other audience", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Scope.Audience = "other" }},
		{"old authorization", func(r *NativeSkillSessionReceipt) { r.Binding.Authorization.Revision = "old-read" }},
		{"old offer", func(r *NativeSkillSessionReceipt) { r.Binding.Revision = "old-offer" }},
		{"different pack revision", func(r *NativeSkillSessionReceipt) { r.Binding.Pack.Version = "0.1.0" }},
		{"duplicate claim", func(r *NativeSkillSessionReceipt) {
			r.Skills = append(r.Skills, NativeSessionSkill{Name: r.Skills[0].Name})
		}},
		{"oversized receipt", func(r *NativeSkillSessionReceipt) { r.Skills = make([]NativeSessionSkill, maxInventorySkills+1) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader, auth, offer := sessionSkillFixture(t)
			receipt, shared := sessionNativeFixture(t, &reader, offer)
			receipt.Skills = []NativeSessionSkill{{Name: "fixture-skill", Installed: shared, Loaded: shared}}
			test.change(receipt)
			requireSessionSkillStates(t, reader, auth.Scope, SessionSkillUnverified, SessionSkillUnverified)
		})
	}
}

func TestSessionSkillRequiresBoundLoaderAndCurrentDisclosure(t *testing.T) {
	for _, test := range []struct {
		name       string
		configure  func(*SessionSkillReader, *ReviewedSkillOffer)
		newReport  func(*SkillSessionAuthorization, *ReviewedSkillOffer) error
		wantCalls  int
		wantHidden bool
	}{
		{name: "unsupported runtime", configure: func(r *SessionSkillReader, _ *ReviewedSkillOffer) { r.Loader.Runtime = "other-runtime" }},
		{name: "other loader profile", configure: func(r *SessionSkillReader, _ *ReviewedSkillOffer) { r.Loader.ProfileID = "other-profile" }},
		{name: "not offered", configure: func(_ *SessionSkillReader, o *ReviewedSkillOffer) { o.Skills[0].Offered = false }},
		{name: "missing report", wantCalls: 1},
		{name: "failing owner", wantCalls: 1, newReport: func(*SkillSessionAuthorization, *ReviewedSkillOffer) error {
			return errors.New("synthetic internal details")
		}},
		{name: "authority withdrawn during native read", wantCalls: 1, wantHidden: true, newReport: func(a *SkillSessionAuthorization, _ *ReviewedSkillOffer) error { a.Revision = ""; return nil }},
		{name: "authority changed during native read", wantCalls: 1, wantHidden: true, newReport: func(a *SkillSessionAuthorization, _ *ReviewedSkillOffer) error { a.Revision = "read-2"; return nil }},
		{name: "release changed during native read", wantCalls: 1, wantHidden: true, newReport: func(_ *SkillSessionAuthorization, o *ReviewedSkillOffer) error {
			o.Binding.Revision = "offer-2"
			return nil
		}},
		{name: "contradictory offer under same revision", wantCalls: 1, wantHidden: true, newReport: func(_ *SkillSessionAuthorization, o *ReviewedSkillOffer) error {
			o.Skills[0].Offered = false
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader, auth, offer := sessionSkillFixture(t)
			receipt, shared := sessionNativeFixture(t, &reader, offer)
			calls := 0
			reader.Loader.Owner = nativeSkillOwnerFunc(func(_ context.Context, binding SkillOfferBinding, targets []NativeSkillTarget) (NativeSkillSessionReceipt, error) {
				calls++
				want := []NativeSkillTarget{{Name: "fixture-skill", SourceRevision: shared.SourceRevision, ReviewRevision: shared.ReviewRevision}}
				if binding != receipt.Binding || !reflect.DeepEqual(targets, want) {
					t.Fatal("loader did not receive an exact binding and approved target")
				}
				if test.newReport != nil {
					receipt.Skills = []NativeSessionSkill{{Name: "fixture-skill", Loaded: shared}}
					return *receipt, test.newReport(auth, offer)
				}
				return *receipt, nil
			})
			if test.configure != nil {
				test.configure(&reader, offer)
			}
			if test.wantHidden {
				if rows, err := reader.Read(context.Background(), auth.Scope, ""); err != nil || len(rows) != 0 {
					t.Fatalf("changed evidence disclosed stale data: %#v (%v)", rows, err)
				}
			} else {
				requireSessionSkillStates(t, reader, auth.Scope, SessionSkillNotReported, SessionSkillNotReported)
			}
			if calls != test.wantCalls {
				t.Fatalf("loader calls = %d, want %d", calls, test.wantCalls)
			}
		})
	}
}

func TestSessionSkillIndependentSharedRollback(t *testing.T) {
	reader, auth, offer := sessionSkillFixture(t)
	receipt, first := sessionNativeFixture(t, &reader, offer)
	receipt.Skills = []NativeSessionSkill{{Name: "fixture-skill", Installed: first, Loaded: first}}
	requireSessionSkillStates(t, reader, auth.Scope, SessionSkillReviewedShared, SessionSkillReviewedShared)

	file := filepath.Join(reader.ReleaseRoot.Path, inventoryFixtureSkill, "references", "commands.md")
	replaceFile(t, file, "fixture", "updated fixture")
	upgraded := readFixtureInventory(t, reader.ReleaseRoot.Path, SkillInventoryOptions{}).Skills[0]
	second := NativeSkillObservation{Kind: NativeSkillShared, SourceRevision: *upgraded.SourceRevision, ReviewRevision: ReviewedSkillRevision(offer.Binding.Pack, upgraded)}
	if first.ReviewRevision == second.ReviewRevision {
		t.Fatal("expected the new source to have a separate reviewed revision")
	}
	offer.Binding.Revision = "offer-2"
	offer.Skills[0].ReviewRevision = second.ReviewRevision
	requireSessionSkillStates(t, reader, auth.Scope, SessionSkillUnverified, SessionSkillUnverified)
	receipt.Binding = offer.Binding
	receipt.Skills[0].Installed, receipt.Skills[0].Loaded = second, second
	requireSessionSkillStates(t, reader, auth.Scope, SessionSkillReviewedShared, SessionSkillReviewedShared)

	// Restore only the shared release. A runtime can retain an independent
	// installed revision and a same-name private load.
	replaceFile(t, file, "updated fixture", "fixture")
	offer.Binding.Revision = "offer-3"
	offer.Skills[0].ReviewRevision = first.ReviewRevision
	requireSessionSkillStates(t, reader, auth.Scope, SessionSkillUnverified, SessionSkillUnverified)
	receipt.Binding.Revision = "offer-1" // old receipt from the original release
	receipt.Skills[0].Installed, receipt.Skills[0].Loaded = first, first
	requireSessionSkillStates(t, reader, auth.Scope, SessionSkillUnverified, SessionSkillUnverified)
	receipt.Binding = offer.Binding
	receipt.Skills[0].Installed = second
	receipt.Skills[0].Loaded = NativeSkillObservation{Kind: NativeSkillPrivateOverride}
	row := requireSessionSkillStates(t, reader, auth.Scope, SessionSkillDifferentRevision, SessionSkillPrivateOverride)
	if row.ReviewRevision != first.ReviewRevision {
		t.Fatal("shared rollback did not restore the older reviewed identity")
	}
}

func TestSessionSkillProjectionKeepsNativeAndPrivateFieldsOut(t *testing.T) {
	reader, auth, offer := sessionSkillFixture(t)
	receipt, shared := sessionNativeFixture(t, &reader, offer)
	receipt.Skills = []NativeSessionSkill{
		{Name: "synthetic-private-name", Loaded: NativeSkillObservation{Kind: NativeSkillPrivateOverride}},
		{Name: "fixture-skill", Installed: shared, Loaded: NativeSkillObservation{Kind: NativeSkillPrivateOverride, SourceRevision: "/synthetic/profile/secret.md"}},
	}
	row := requireSessionSkillStates(t, reader, auth.Scope, SessionSkillReviewedShared, SessionSkillUnverified)
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"synthetic-private-name", "/synthetic/", "secret.md", inventoryFixtureSkill,
		auth.Scope.ActorID, auth.Scope.Runtime, auth.Scope.ProfileID, auth.Scope.SessionID, auth.Scope.BoxID,
		auth.Scope.Audience, auth.Revision, offer.Binding.Revision, shared.SourceRevision} {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("projection leaked private or native-only metadata: %s", encoded)
		}
	}
	if rows, err := reader.Read(context.Background(), auth.Scope, "synthetic-private-name"); err != nil || len(rows) != 0 {
		t.Fatalf("unapproved name was disclosed: %#v (%v)", rows, err)
	}
}
