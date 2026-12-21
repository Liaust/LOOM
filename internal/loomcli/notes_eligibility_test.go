package loomcli

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/knowledge"
)

func TestNotesEligibilityCommandOfflineHumanAndJSON(t *testing.T) {
	socket, stop := startStorageCommandServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("offline eligibility attempted to use the daemon")
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer stop()
	scope := []string{"--socket", socket, "--config", filepath.Join(t.TempDir(), "missing.yaml")}
	args := append(scope, "notes", "pipelines", "eligibility", "document", "--scope=approved", "--visibility=permitted",
		"--host=pdf-ocr", "--available=ocr", "--pdf-page=native_text", "--pause=paused")
	out, stderr, err := executeRootCommand(args...)
	if err != nil || stderr != "" {
		t.Fatalf("offline command failed: %s %v", stderr, err)
	}
	for _, want := range []string{"Hypothetical eligibility for document (pdf)", "processing pause paused", "Native page text is available. OCR is unnecessary.", "Policy fingerprint sha256:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}

	paused := notesEligibilityJSON(t, args...)
	unpausedArgs := append(slices.Clone(args[:len(args)-1]), "--pause=unpaused")
	unpaused := notesEligibilityJSON(t, unpausedArgs...)
	if paused.Mode != "hypothetical" || paused.Pause != knowledge.EligibilityPaused || unpaused.Pause != knowledge.EligibilityUnpaused ||
		paused.PolicyFingerprint != unpaused.PolicyFingerprint || !slices.Equal(paused.Stages, unpaused.Stages) {
		t.Fatalf("pausing must preserve eligibility and change only pause evidence: %+v %+v", paused, unpaused)
	}
	assertNotesEligibility(t, paused, knowledge.EligibilityMetadata, "eligible")
	assertNotesEligibility(t, paused, knowledge.EligibilityLexicalNative, "eligible")
	assertNotesEligibility(t, paused, knowledge.EligibilityPageOCR, "native_page_text_available")
}

func TestNotesEligibilityCases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		stage  knowledge.EligibilityStage
		reason string
	}{
		{"metadata independent of content scope", []string{"notes", "--visibility=permitted"}, knowledge.EligibilityMetadata, "eligible"},
		{"scope unknown by default", []string{"notes", "--visibility=permitted"}, knowledge.EligibilityLexicalNative, "scope_authorization_unknown"},
		{"names permitted with denied scope", []string{"notes", "--visibility=permitted", "--scope=denied"}, knowledge.EligibilityMetadata, "eligible"},
		{"content denied with denied scope", []string{"notes", "--visibility=permitted", "--scope=denied"}, knowledge.EligibilityLexicalNative, "scope_denied"},
		{"approved content", []string{"notes", "--visibility=permitted", "--scope=approved"}, knowledge.EligibilityLexicalNative, "eligible"},
		{"unknown visibility", []string{"notes", "--scope=approved"}, knowledge.EligibilityMetadata, "visibility_unknown"},
		{"private visibility overrides approval", []string{"notes", "--scope=approved", "--visibility=private"}, knowledge.EligibilityMetadata, "private_source"},
		{"protected file rule overrides approval", []string{"notes", "--scope=approved", "--visibility=permitted", "--file-rules=protected"}, knowledge.EligibilityMetadata, "excluded_by_files_policy"},
		{"workspace default PDF is metadata only", []string{"document", "--scope=approved", "--visibility=permitted", "--file-rules=workspace"}, knowledge.EligibilityLexicalNative, "files_policy_metadata_only"},
		{"workspace default note can be lexical", []string{"notes", "--scope=approved", "--visibility=permitted", "--file-rules=workspace"}, knowledge.EligibilityLexicalNative, "eligible"},
		{"notes opt-in required", []string{"notes", "--scope=approved", "--visibility=permitted", "--host=vectors", "--available=vectors"}, knowledge.EligibilitySemanticVectors, "selection_required"},
		{"source-linked report vectors", []string{"research_report", "--scope=approved", "--visibility=permitted", "--source-linked-section", "--host=vectors", "--available=vectors"}, knowledge.EligibilitySemanticVectors, "eligible"},
		{"PDF scan unavailable without runtime evidence", []string{"document", "--scope=approved", "--visibility=permitted", "--pdf-page=image_only", "--host=pdf-ocr"}, knowledge.EligibilityPageOCR, "runtime_availability_unknown"},
		{"PDF scan with OCR", []string{"document", "--scope=approved", "--visibility=permitted", "--pdf-page=image_only", "--host=pdf-ocr", "--available=ocr"}, knowledge.EligibilityPageOCR, "eligible"},
		{"explicit empty host list", []string{"document", "--scope=approved", "--visibility=permitted", "--pdf-page=image_only", "--host=", "--available=ocr"}, knowledge.EligibilityPageOCR, "disabled_by_host"},
		{"explicit empty runtime list", []string{"document", "--scope=approved", "--visibility=permitted", "--pdf-page=image_only", "--host=pdf-ocr", "--available="}, knowledge.EligibilityPageOCR, "runtime_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"notes", "pipelines", "eligibility"}, tc.args...)
			preview := notesEligibilityJSON(t, args...)
			if preview.Pause != knowledge.EligibilityPauseUnknown {
				t.Fatalf("omitted pause evidence = %s", preview.Pause)
			}
			assertNotesEligibility(t, preview, tc.stage, tc.reason)
		})
	}
}

func TestNotesEligibilityRejectsMalformedInputs(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"/fictional/private-input"},
		{"notes", "/fictional/private-input"},
		{"notes", "--family=/fictional/private-input"},
		{"notes", "--scope=/fictional/private-input"},
		{"notes", "--pause=/fictional/private-input"},
		{"notes", "--pdf-page=image_only"},
		{"notes", "--box=/fictional/private-input"},
		{"notes", "--all-boxes"},
		{"notes", "--file-rules=/fictional/private-input"},
		{"notes", "--host=pdf-ocr,pdf-ocr"},
		{"notes", "--available=/fictional/private-input"},
		{"notes", "--selected=/fictional/private-input"},
	} {
		out, stderr, err := executeRootCommand(append([]string{"notes", "pipelines", "eligibility"}, args...)...)
		if err == nil || out != "" || strings.Contains(stderr+err.Error(), "/fictional/private-input") {
			t.Fatalf("expected a bounded error, got stdout=%q stderr=%q err=%v", out, stderr, err)
		}
	}
}

func notesEligibilityJSON(t *testing.T, args ...string) knowledge.EligibilityPreview {
	t.Helper()
	out, stderr, err := executeRootCommand(append([]string{"--json"}, args...)...)
	if err != nil || stderr != "" {
		t.Fatalf("eligibility JSON failed: %s %v", stderr, err)
	}
	var preview knowledge.EligibilityPreview
	if err := json.Unmarshal([]byte(out), &preview); err != nil || preview.SchemaVersion != knowledge.EligibilitySchemaVersion || preview.Mode != "hypothetical" || len(preview.Stages) != 6 {
		t.Fatalf("expected one versioned eligibility result, got %q: %v", out, err)
	}
	for _, forbidden := range []string{"sample.", "private_no_index", "missing.yaml", "raw_path"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("synthetic path or raw metadata leaked: %s", out)
		}
	}
	return preview
}

func assertNotesEligibility(t *testing.T, preview knowledge.EligibilityPreview, stage knowledge.EligibilityStage, want string) {
	t.Helper()
	for _, decision := range preview.Stages {
		if decision.Stage == stage {
			if decision.ReasonCode != want || decision.Eligible != (want == "eligible") {
				t.Fatalf("%s = %+v, want %s", stage, decision, want)
			}
			return
		}
	}
	t.Fatalf("missing %s from %+v", stage, preview.Stages)
}
