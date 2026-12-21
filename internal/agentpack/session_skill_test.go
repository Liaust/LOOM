package agentpack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type skillSessionAuthorityFunc func(context.Context, SkillSessionScope) (SkillSessionAuthorization, error)

func (f skillSessionAuthorityFunc) AuthorizeSkillSessionRead(ctx context.Context, scope SkillSessionScope) (SkillSessionAuthorization, error) {
	return f(ctx, scope)
}

type skillReleaseOwnerFunc func(context.Context, SkillSessionAuthorization, SkillPackVersion) (ReviewedSkillOffer, error)

func (f skillReleaseOwnerFunc) ReadReviewedSkillOffer(ctx context.Context, auth SkillSessionAuthorization, pack SkillPackVersion) (ReviewedSkillOffer, error) {
	return f(ctx, auth, pack)
}

func sessionSkillFixture(t *testing.T) (SessionSkillReader, *SkillSessionAuthorization, *ReviewedSkillOffer) {
	t.Helper()
	root := copyPackFixture(t)
	inventory := readFixtureInventory(t, root, SkillInventoryOptions{})
	pack := SkillPackVersion{Name: inventory.PackName, Version: inventory.PackVersion}
	auth := &SkillSessionAuthorization{
		Scope: SkillSessionScope{
			ActorID: "fixture-actor", Runtime: "fixture-runtime", ProfileID: "fixture-profile",
			SessionID: "fixture-session", BoxID: "fixture-box", Audience: "project-agent",
		},
		Revision: "read-1",
	}
	offer := &ReviewedSkillOffer{
		Binding: SkillOfferBinding{Authorization: *auth, Pack: pack, Revision: "offer-1"},
		Skills: []ReviewedSkillEntry{{
			Name: "fixture-skill", ReviewRevision: ReviewedSkillRevision(pack, inventory.Skills[0]), Offered: true,
		}},
	}
	reader := SessionSkillReader{
		ReleaseRoot: ResolvedRoot{Path: root, Source: RootExplicit},
		Authority:   skillSessionAuthorityFunc(func(context.Context, SkillSessionScope) (SkillSessionAuthorization, error) { return *auth, nil }),
		Releases: skillReleaseOwnerFunc(func(context.Context, SkillSessionAuthorization, SkillPackVersion) (ReviewedSkillOffer, error) {
			return *offer, nil
		}),
	}
	return reader, auth, offer
}

func TestSessionSkillReviewedOfferAndExactLookup(t *testing.T) {
	reader, auth, offer := sessionSkillFixture(t)
	ctx := context.Background()
	for _, offered := range []bool{true, false} {
		offer.Skills[0].Offered = offered
		summary, err := reader.Read(ctx, auth.Scope, "")
		want := []SessionSkillEvidence{{
			Ref:         SkillReference{Pack: "fixture-pack", Name: "fixture-skill"},
			PackVersion: "1.0.0", Version: "1.0.0", ReviewRevision: offer.Skills[0].ReviewRevision, Offered: offered,
			Installed: SessionSkillNotReported, Loaded: SessionSkillNotReported,
		}}
		if err != nil || !reflect.DeepEqual(summary, want) {
			t.Fatalf("summary = %#v (%v), want %#v", summary, err, want)
		}
		one, err := reader.Read(ctx, auth.Scope, "fixture-skill")
		if err != nil || !reflect.DeepEqual(one, summary) {
			t.Fatalf("exact lookup = %#v (%v), want %#v", one, err, summary)
		}
	}
	for _, name := range []string{"fixture", "unknown-skill", "Fixture-Skill"} {
		results, err := reader.Read(ctx, auth.Scope, name)
		if err != nil || len(results) != 0 {
			t.Fatalf("unexpected result for %q: %#v (%v)", name, results, err)
		}
	}
}

func TestSessionSkillChecksScopeAuthorityAndApprovedRelease(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*SessionSkillReader, *SkillSessionScope, *ReviewedSkillOffer)
	}{
		{"anonymous", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.ActorID = "" }},
		{"different actor", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.ActorID = "other" }},
		{"different runtime", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.Runtime = "other" }},
		{"different profile", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.ProfileID = "other" }},
		{"different session", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.SessionID = "other" }},
		{"different Box", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.BoxID = "other" }},
		{"self-selected role", func(_ *SessionSkillReader, s *SkillSessionScope, _ *ReviewedSkillOffer) { s.Audience = "morathustra" }},
		{"different variant", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) {
			o.Binding.Pack.Version = "2.0.0"
		}},
		{"different pack", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) {
			o.Binding.Pack.Name = "other-pack"
		}},
		{"different offer scope", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) {
			o.Binding.Authorization.Scope.BoxID = "other"
		}},
		{"old offer authorization", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) {
			o.Binding.Authorization.Revision = "old-read"
		}},
		{"wrong digest", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) {
			o.Skills[0].ReviewRevision = "sha256:" + strings.Repeat("1", 64)
		}},
		{"no reviewed entry", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) { o.Skills = nil }},
		{"duplicate approval", func(_ *SessionSkillReader, _ *SkillSessionScope, o *ReviewedSkillOffer) {
			o.Skills = append(o.Skills, o.Skills[0])
		}},
		{"denied", func(r *SessionSkillReader, _ *SkillSessionScope, _ *ReviewedSkillOffer) {
			r.Authority = skillSessionAuthorityFunc(func(context.Context, SkillSessionScope) (SkillSessionAuthorization, error) {
				return SkillSessionAuthorization{}, errors.New("fixture denial")
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader, auth, offer := sessionSkillFixture(t)
			requested := auth.Scope
			test.change(&reader, &requested, offer)
			for _, name := range []string{"", "fixture-skill"} {
				results, err := reader.Read(context.Background(), requested, name)
				if err != nil || len(results) != 0 {
					t.Fatalf("unexpected disclosure: %#v (%v)", results, err)
				}
			}
		})
	}
}

func TestSessionSkillBindsAudienceAndCatalogueToReviewedFiles(t *testing.T) {
	reader, auth, offer := sessionSkillFixture(t)
	root := reader.ReleaseRoot.Path
	before := readFixtureInventory(t, root, SkillInventoryOptions{}).Skills[0]
	replaceFile(t, filepath.Join(root, "catalogue.yaml"), "intended_roles: [project-agent, morathustra]", "intended_roles: [project-agent]")
	after := readFixtureInventory(t, root, SkillInventoryOptions{}).Skills[0]
	if *before.SourceRevision != *after.SourceRevision || ReviewedSkillRevision(offer.Binding.Pack, before) == ReviewedSkillRevision(offer.Binding.Pack, after) {
		t.Fatal("an audience-only change must change the review digest but not the source digest")
	}
	results, err := reader.Read(context.Background(), auth.Scope, "fixture-skill")
	if err != nil || len(results) != 0 {
		t.Fatalf("tampered declaration was approved: %#v (%v)", results, err)
	}
	// An owner-approved digest alone still does not override the declaration.
	offer.Skills[0].ReviewRevision = ReviewedSkillRevision(offer.Binding.Pack, after)
	auth.Scope.Audience = "morathustra"
	offer.Binding.Authorization = *auth
	results, err = reader.Read(context.Background(), auth.Scope, "")
	if err != nil || len(results) != 0 {
		t.Fatalf("wrong audience saw an approved entry: %#v (%v)", results, err)
	}
}

func TestSessionSkillSummaryFiltersAudienceBeforeNativeRead(t *testing.T) {
	reader, auth, offer := sessionSkillFixture(t)
	root := reader.ReleaseRoot.Path
	metadata, err := os.ReadFile(filepath.Join(root, inventoryFixtureSkill, "agents", "openai.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ name, role string }{{"a-fixture", "project-agent"}, {"b-fixture", "morathustra"}} {
		dir := filepath.Join(root, "skills", entry.name)
		if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+entry.name+"\ndescription: Synthetic audience fixture.\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "agents", "openai.yaml"), []byte(strings.ReplaceAll(string(metadata), "fixture-skill", entry.name)), 0o600); err != nil {
			t.Fatal(err)
		}
		replaceFile(t, filepath.Join(root, "manifest.yaml"), "templates: []",
			"  - {name: "+entry.name+", version: 1.0.0, path: skills/"+entry.name+", visibility: shared_core, hash: release-generated}\ntemplates: []")
		replaceFile(t, filepath.Join(root, "catalogue.yaml"), "\nskills:\n", "\nskills:\n"+
			"  - {name: "+entry.name+", version: 1.0.0, status: accepted, visibility: shared_core, intended_roles: ["+entry.role+"], safety_class: inspect, positive_triggers: [Read.], negative_triggers: [Write.]}\n")
	}
	inventory := readFixtureInventory(t, root, SkillInventoryOptions{})
	offer.Skills = nil
	for i := len(inventory.Skills) - 1; i >= 0; i-- {
		skill := inventory.Skills[i]
		offer.Skills = append(offer.Skills, ReviewedSkillEntry{
			Name: skill.Ref.Name, ReviewRevision: ReviewedSkillRevision(offer.Binding.Pack, skill), Offered: true,
		})
	}
	var requested []string
	reader.Loader = NativeSkillLoader{
		Runtime: auth.Scope.Runtime, ProfileID: auth.Scope.ProfileID,
		Owner: nativeSkillOwnerFunc(func(_ context.Context, binding SkillOfferBinding, targets []NativeSkillTarget) (NativeSkillSessionReceipt, error) {
			for _, target := range targets {
				requested = append(requested, target.Name)
			}
			return NativeSkillSessionReceipt{Binding: binding}, nil
		}),
	}
	for _, test := range []struct {
		name string
		want []string
	}{{"", []string{"a-fixture", "fixture-skill"}}, {"a-fixture", []string{"a-fixture"}}, {"b-fixture", nil}} {
		requested = nil
		rows, err := reader.Read(context.Background(), auth.Scope, test.name)
		var names []string
		for _, row := range rows {
			names = append(names, row.Ref.Name)
		}
		if err != nil || !reflect.DeepEqual(names, test.want) || !reflect.DeepEqual(requested, test.want) {
			t.Fatalf("selection %q = %v, native targets = %v, want %v (%v)", test.name, names, requested, test.want, err)
		}
	}
}
