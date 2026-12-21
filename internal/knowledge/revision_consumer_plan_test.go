package knowledge

import (
	"errors"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
)

func TestKnowledgeRevisionStageDelta(t *testing.T) {
	target := KnowledgeRevisionTarget{ScopeID: ids.NewScopeID(), BoxID: ids.NewBoxID()}
	objectID, before, after := ids.NewObjectID(), ids.NewObjectVersionID(), ids.NewObjectVersionID()
	content := "sha256:" + strings.Repeat("a", 64)
	first := testKnowledgeRevisionCurrent(target, objectID, before, content)
	_, original, err := planKnowledgeRevision(target, objectID, first)
	if err != nil {
		t.Fatal(err)
	}
	oldText := testKnowledgeRevisionStage(t, original, EligibilityLexicalNative).Key
	oldMetadata := testKnowledgeRevisionStage(t, original, EligibilityMetadata).Key

	for _, tc := range []struct {
		name       string
		modify     func(*KnowledgeRevisionCurrent)
		wantAction KnowledgeRevisionStageAction
		wantReason string
	}{
		{"moved same bytes", nil, KnowledgeRevisionStageReuse, "matching_result"},
		{"different bytes", func(c *KnowledgeRevisionCurrent) { c.ContentHash = "sha256:" + strings.Repeat("b", 64) }, KnowledgeRevisionStagePlan, "eligible"},
		{"changed policy", func(c *KnowledgeRevisionCurrent) { c.Eligibility.Selected = true }, KnowledgeRevisionStagePlan, "eligible"},
		{"changed processor", func(c *KnowledgeRevisionCurrent) {
			c.Processors[EligibilityLexicalNative] = KnowledgeRevisionProcessor{Version: "v2", InputFingerprint: "native-input-v1"}
		}, KnowledgeRevisionStagePlan, "eligible"},
		{"changed stage inputs", func(c *KnowledgeRevisionCurrent) {
			c.Processors[EligibilityLexicalNative] = KnowledgeRevisionProcessor{Version: "v1", InputFingerprint: "different-input"}
		}, KnowledgeRevisionStagePlan, "eligible"},
		{"unverified result", func(c *KnowledgeRevisionCurrent) {
			c.Proofs[EligibilityLexicalNative] = KnowledgeRevisionStageProof{Key: oldText}
		}, KnowledgeRevisionStagePlan, "eligible"},
		{"wrong Box result", func(c *KnowledgeRevisionCurrent) {
			proof := c.Proofs[EligibilityLexicalNative]
			proof.Key.Target.BoxID = ids.NewBoxID()
			c.Proofs[EligibilityLexicalNative] = proof
		}, KnowledgeRevisionStagePlan, "eligible"},
		{"wrong stage result", func(c *KnowledgeRevisionCurrent) {
			c.Proofs[EligibilityLexicalNative] = KnowledgeRevisionStageProof{Key: oldMetadata, Verified: true}
		}, KnowledgeRevisionStagePlan, "eligible"},
		{"missing processor", func(c *KnowledgeRevisionCurrent) { delete(c.Processors, EligibilityLexicalNative) }, KnowledgeRevisionStageDefer, "processor_evidence_unknown"},
		{"paused", func(c *KnowledgeRevisionCurrent) { c.Eligibility.Pause = EligibilityPaused }, KnowledgeRevisionStageDefer, "paused"},
		{"pause unknown", func(c *KnowledgeRevisionCurrent) { c.Eligibility.Pause = "" }, KnowledgeRevisionStageDefer, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := testKnowledgeRevisionCurrent(target, objectID, after, content)
			current.Proofs = map[EligibilityStage]KnowledgeRevisionStageProof{
				EligibilityLexicalNative: {Key: oldText, Verified: true},
				EligibilityMetadata:      {Key: oldMetadata, Verified: true},
			}
			if tc.modify != nil {
				tc.modify(&current)
			}
			withdrawal, stages, err := planKnowledgeRevision(target, objectID, current)
			if err != nil || withdrawal != "" {
				t.Fatalf("current revision was not selected: %q, %v", withdrawal, err)
			}
			text := testKnowledgeRevisionStage(t, stages, EligibilityLexicalNative)
			if text.Key.VersionID != after || text.Action != tc.wantAction || text.ReasonCode != tc.wantReason || text.AllowsCompletion(oldText) {
				t.Fatalf("unexpected current delta or accepted stale completion: %+v", text)
			}
			if text.AllowsCompletion(text.Key) != (tc.wantAction == KnowledgeRevisionStagePlan) {
				t.Fatalf("unexpected current completion decision: %+v", text)
			}
			if tc.wantAction == KnowledgeRevisionStageReuse && (text.ReuseFrom == nil || *text.ReuseFrom != oldText) {
				t.Fatalf("reuse lost its verified source: %+v", text)
			}
			if metadata := testKnowledgeRevisionStage(t, stages, EligibilityMetadata); metadata.Action == KnowledgeRevisionStageReuse {
				t.Fatalf("revision-specific metadata reused across move: %+v", metadata)
			}
		})
	}
}

func TestKnowledgeRevisionCurrentVisibility(t *testing.T) {
	target := KnowledgeRevisionTarget{ScopeID: ids.NewScopeID(), BoxID: ids.NewBoxID()}
	objectID, versionID := ids.NewObjectID(), ids.NewObjectVersionID()
	current := testKnowledgeRevisionCurrent(target, objectID, versionID, "sha256:"+strings.Repeat("a", 64))
	if !KnowledgeRevisionVisible(target, objectID, versionID, current.Access) ||
		KnowledgeRevisionVisible(target, objectID, ids.NewObjectVersionID(), current.Access) ||
		KnowledgeRevisionVisible(target, ids.NewObjectID(), versionID, current.Access) ||
		KnowledgeRevisionVisible(KnowledgeRevisionTarget{ScopeID: target.ScopeID, BoxID: ids.NewBoxID()}, objectID, versionID, current.Access) {
		t.Fatal("read check did not require the exact permitted identity and current version")
	}

	current.Eligibility.Pause = EligibilityPaused
	current.Access.Visibility = EligibilityVisibilityPrivate
	current.Access.VersionID = ""
	withdrawal, stages, err := planKnowledgeRevision(target, objectID, current)
	if err != nil || withdrawal != "private" || len(stages) != 0 || KnowledgeRevisionVisible(target, objectID, versionID, current.Access) {
		t.Fatalf("verified withdrawal under pause: %q, %+v, %v", withdrawal, stages, err)
	}
	current.Access.Visibility = EligibilityVisibilityUnknown
	if _, _, err := planKnowledgeRevision(target, objectID, current); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("unknown visibility selected work: %v", err)
	}
	current.Access.Visibility = EligibilityVisibilityPermitted
	current.Access.VersionID = versionID
	current.Access.Scope = EligibilityScopeDenied
	if _, _, err := planKnowledgeRevision(target, objectID, current); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("revoked scope selected work: %v", err)
	}
	current.Access.Scope = EligibilityScopeApproved
	current.Access.Verified = false
	if _, _, err := planKnowledgeRevision(target, objectID, current); !errors.Is(err, ErrKnowledgeRevisionUnverified) {
		t.Fatalf("unverified evidence selected work: %v", err)
	}
}

func testKnowledgeRevisionCurrent(target KnowledgeRevisionTarget, objectID, versionID, hash string) KnowledgeRevisionCurrent {
	return KnowledgeRevisionCurrent{
		Access:      KnowledgeRevisionVisibility{Target: target, ObjectID: objectID, VersionID: versionID, Scope: EligibilityScopeApproved, Visibility: EligibilityVisibilityPermitted, Verified: true},
		ContentHash: hash,
		Eligibility: EligibilityInput{Class: EligibilityNotes, Pause: EligibilityUnpaused},
		Processors: map[EligibilityStage]KnowledgeRevisionProcessor{
			EligibilityLexicalNative: {Version: "v1", InputFingerprint: "native-input-v1"},
			EligibilityMetadata:      {Version: "v1", InputFingerprint: "metadata-input-v1"},
		},
	}
}

func testKnowledgeRevisionStage(t *testing.T, stages []KnowledgeRevisionStageDelta, stage EligibilityStage) KnowledgeRevisionStageDelta {
	t.Helper()
	for _, delta := range stages {
		if delta.Key.Stage == stage {
			return delta
		}
	}
	t.Fatalf("stage %s not found", stage)
	return KnowledgeRevisionStageDelta{}
}
