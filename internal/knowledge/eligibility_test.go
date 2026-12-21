package knowledge

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

var allEligibilityHostStages = PipelinePolicy{
	PDFOCREnabled: true, ImageOCREnabled: true, ImageDescriptionsEnabled: true, EmbeddingsEnabled: true,
}
var allEligibilityRuntimeStages = EnrichmentStages{OCR: true, Vision: true, Embeddings: true}

func TestEligibilityClassDefaults(t *testing.T) {
	for _, tc := range []struct {
		class EligibilityClass
		want  []EligibilityStage
	}{
		{EligibilityNotes, []EligibilityStage{EligibilityMetadata, EligibilityLexicalNative, EligibilityLinksAliases}},
		{EligibilityResearchReport, []EligibilityStage{EligibilityMetadata, EligibilityLexicalNative, EligibilityLinksAliases}},
		{EligibilityEntity, []EligibilityStage{EligibilityMetadata, EligibilityLexicalNative}},
		{EligibilityDocument, []EligibilityStage{EligibilityMetadata, EligibilityLexicalNative}},
		{EligibilityCode, []EligibilityStage{EligibilityMetadata, EligibilityLexicalNative}},
		{EligibilityDataset, []EligibilityStage{EligibilityMetadata}},
		{EligibilityArchive, []EligibilityStage{EligibilityMetadata}},
		{EligibilityImageScan, []EligibilityStage{EligibilityMetadata}},
		{EligibilityScratch, []EligibilityStage{EligibilityMetadata}},
		{EligibilityRecovery, nil},
		{EligibilityPrivate, nil},
		{EligibilityUnaccepted, nil},
	} {
		t.Run(string(tc.class), func(t *testing.T) {
			preview := previewEligibilityTest(t, approvedEligibilityInput(tc.class))
			var available []EligibilityStage
			for _, stage := range preview.Stages {
				if stage.Eligible {
					available = append(available, stage.Stage)
				}
			}
			if !slices.Equal(available, tc.want) {
				t.Fatalf("eligible = %v, want %v; decisions = %+v", available, tc.want, preview.Stages)
			}
		})
	}
}

func TestEligibilityStageReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		class  EligibilityClass
		change func(*EligibilityInput)
		stage  EligibilityStage
		want   string
	}{
		{"notes opt-in", EligibilityNotes, func(i *EligibilityInput) { i.Selected = true }, EligibilitySemanticVectors, "eligible"},
		{"selected entity descriptions", EligibilityEntity, func(i *EligibilityInput) { i.Selected = true; i.FileFamily = "text" }, EligibilitySemanticVectors, "eligible"},
		{"selected entity row is not a description", EligibilityEntity, func(i *EligibilityInput) { i.Selected = true }, EligibilitySemanticVectors, "entity_description_required"},
		{"selected archive text", EligibilityArchive, func(i *EligibilityInput) { i.Selected = true; i.FileFamily = "text" }, EligibilityLexicalNative, "eligible"},
		{"selected archive metadata stays metadata", EligibilityArchive, func(i *EligibilityInput) { i.Selected = true }, EligibilityLexicalNative, "unsupported_stage"},
		{"code never has default vectors", EligibilityCode, func(i *EligibilityInput) { i.Selected = true }, EligibilitySemanticVectors, "excluded_by_class"},
		{"dataset explicitly structured stays metadata", EligibilityDataset, func(i *EligibilityInput) { i.FileFamily = "structured"; i.Selected = true }, EligibilityLexicalNative, "excluded_by_class"},
		{"report section required", EligibilityResearchReport, func(i *EligibilityInput) { i.Selected = true }, EligibilitySemanticVectors, "source_linked_section_required"},
		{"report section eligible", EligibilityResearchReport, func(i *EligibilityInput) { i.SourceLinkedSection = true }, EligibilitySemanticVectors, "eligible"},
		{"report section still subject to host", EligibilityResearchReport, func(i *EligibilityInput) { i.SourceLinkedSection = true; i.Host = &PipelinePolicy{} }, EligibilitySemanticVectors, "disabled_by_host"},
		{"report section runtime unknown", EligibilityResearchReport, func(i *EligibilityInput) { i.SourceLinkedSection = true; i.Available = nil }, EligibilitySemanticVectors, "runtime_availability_unknown"},
		{"report section runtime unavailable", EligibilityResearchReport, func(i *EligibilityInput) { i.SourceLinkedSection = true; i.Available = &EnrichmentStages{} }, EligibilitySemanticVectors, "runtime_unavailable"},
		{"report section host unknown", EligibilityResearchReport, func(i *EligibilityInput) { i.SourceLinkedSection = true; i.Host = nil }, EligibilitySemanticVectors, "host_policy_unknown"},
		{"PDF page native text", EligibilityDocument, func(i *EligibilityInput) { i.PDFPage = EligibilityPDFPageNativeText }, EligibilityPageOCR, "native_page_text_available"},
		{"PDF image-only page", EligibilityDocument, func(i *EligibilityInput) { i.PDFPage = EligibilityPDFPageImageOnly }, EligibilityPageOCR, "eligible"},
		{"PDF unreadable page", EligibilityDocument, func(i *EligibilityInput) { i.PDFPage = EligibilityPDFPageUnreadable }, EligibilityPageOCR, "page_unreadable"},
		{"metadata independent of unreadable page", EligibilityDocument, func(i *EligibilityInput) { i.PDFPage = EligibilityPDFPageUnreadable }, EligibilityMetadata, "eligible"},
		{"PDF unknown page", EligibilityDocument, func(i *EligibilityInput) {}, EligibilityPageOCR, "page_evidence_unknown"},
		{"PDF image-only page has no native text", EligibilityDocument, func(i *EligibilityInput) { i.PDFPage = EligibilityPDFPageImageOnly }, EligibilityLexicalNative, "page_has_no_native_text"},
		{"PDF vectors need eligible OCR if no native text", EligibilityDocument, func(i *EligibilityInput) {
			i.Selected = true
			i.PDFPage = EligibilityPDFPageImageOnly
			i.Available = &EnrichmentStages{Embeddings: true}
		}, EligibilitySemanticVectors, "no_eligible_text_stage"},
		{"PDF vectors may use eligible OCR", EligibilityDocument, func(i *EligibilityInput) { i.Selected = true; i.PDFPage = EligibilityPDFPageImageOnly }, EligibilitySemanticVectors, "eligible"},
		{"DOCX OCR unsupported", EligibilityDocument, func(i *EligibilityInput) { i.FileFamily = "docx" }, EligibilityPageOCR, "unsupported_stage"},
		{"selected image OCR", EligibilityImageScan, func(i *EligibilityInput) { i.Selected = true }, EligibilityPageOCR, "eligible"},
		{"selected image descriptions", EligibilityImageScan, func(i *EligibilityInput) { i.Selected = true }, EligibilityImageDescription, "eligible"},
		{"image policy does not bypass host", EligibilityImageScan, func(i *EligibilityInput) { i.Selected = true; i.Host = &PipelinePolicy{PDFOCREnabled: true} }, EligibilityPageOCR, "disabled_by_host"},
		{"PDF vision unavailable", EligibilityImageScan, func(i *EligibilityInput) { i.Selected = true; i.FileFamily = "pdf" }, EligibilityImageDescription, "unsupported_stage"},
		{"unknown scope cannot allow content", EligibilityNotes, func(i *EligibilityInput) { i.Scope = "" }, EligibilityLexicalNative, "scope_authorization_unknown"},
		{"denied scope cannot allow content", EligibilityNotes, func(i *EligibilityInput) { i.Scope = EligibilityScopeDenied }, EligibilityLexicalNative, "scope_denied"},
		{"permitted metadata is independent of scope", EligibilityNotes, func(i *EligibilityInput) { i.Scope = EligibilityScopeDenied }, EligibilityMetadata, "eligible"},
		{"visibility unknown", EligibilityNotes, func(i *EligibilityInput) { i.Visibility = "" }, EligibilityMetadata, "visibility_unknown"},
		{"visibility denied even if approved", EligibilityNotes, func(i *EligibilityInput) { i.Visibility = EligibilityVisibilityDenied }, EligibilityMetadata, "visibility_denied"},
		{"private overrides approvals and selection", EligibilityNotes, func(i *EligibilityInput) { i.Visibility = EligibilityVisibilityPrivate; i.Selected = true }, EligibilitySemanticVectors, "private_source"},
		{"no links from unaccepted edits", EligibilityNotes, func(i *EligibilityInput) { i.Visibility = EligibilityVisibilityUnaccepted }, EligibilityLinksAliases, "unaccepted_source"},
		{"recovery catalogue only", EligibilityRecovery, func(i *EligibilityInput) { i.FileFamily = "markdown"; i.Selected = true }, EligibilityMetadata, "recovery_catalogue_only"},
		{"scratch metadata only", EligibilityScratch, func(i *EligibilityInput) { i.FileFamily = "markdown"; i.Selected = true }, EligibilityLexicalNative, "excluded_by_class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := approvedEligibilityInput(tc.class)
			tc.change(&input)
			assertEligibilityReason(t, previewEligibilityTest(t, input), tc.stage, tc.want)
		})
	}
}

func TestEligibilitySourceAndFilesRules(t *testing.T) {
	input := approvedEligibilityInput(EligibilityDocument)
	input.Selected = true
	input.PDFPage = EligibilityPDFPageImageOnly
	input.SourcePolicy = json.RawMessage(`{
		"processing":{"paths":["off/**"],"ocr":"off","embeddings":true,"embedding_file_types":["markdown"]},
		"files":{"rules":[{"path":"metadata/**","search":"metadata"},{"path":"excluded/**","search":"none"},
			{"path":"inherit/**","enrichment":["ocr"]}]}
	}`)
	for _, tc := range []struct {
		dir, metadata, ocr, vectors string
	}{
		{"metadata", "eligible", "files_policy_metadata_only", "files_policy_metadata_only"},
		{"excluded", "excluded_by_files_policy", "excluded_by_files_policy", "excluded_by_files_policy"},
		{"off", "eligible", "disabled_by_source", "disabled_by_source"},
		{"inherit", "eligible", "eligible", "disabled_by_source"},
		{"default", "eligible", "eligible", "eligible"},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			input.FixtureDirectory = tc.dir
			preview := previewEligibilityTest(t, input)
			assertEligibilityReason(t, preview, EligibilityMetadata, tc.metadata)
			assertEligibilityReason(t, preview, EligibilityPageOCR, tc.ocr)
			assertEligibilityReason(t, preview, EligibilitySemanticVectors, tc.vectors)
		})
	}
	input.FixtureDirectory = "other"
	input.Host = &PipelinePolicy{}
	input.SourcePolicy = json.RawMessage(`{"processing":{"ocr":"auto","embeddings":true}}`)
	assertEligibilityReason(t, previewEligibilityTest(t, input), EligibilityPageOCR, "disabled_by_host")
	assertEligibilityReason(t, previewEligibilityTest(t, input), EligibilitySemanticVectors, "disabled_by_host")
}

func TestEligibilityFingerprintAndPause(t *testing.T) {
	input := approvedEligibilityInput(EligibilityDocument)
	input.PDFPage = EligibilityPDFPageNativeText
	input.Pause = EligibilityPaused
	input.FixtureDirectory = "fictional-directory"
	input.SourcePolicy = json.RawMessage(`{"files":{"rules":[{"path":"**","search":"text"}]}}`)
	paused := previewEligibilityTest(t, input)
	if paused.PolicyFingerprint == "" || paused.Pause != EligibilityPaused || paused.PipelineVersion != PipelineDefinitionVersionV2 {
		t.Fatalf("bad preview: %+v", paused)
	}
	input.Pause = EligibilityUnpaused
	input.FixtureDirectory = "other-fictional-directory"
	unpaused := previewEligibilityTest(t, input)
	if unpaused.Pause != EligibilityUnpaused || !slices.Equal(paused.Stages, unpaused.Stages) || paused.PolicyFingerprint != unpaused.PolicyFingerprint {
		t.Fatalf("pause or fixture placement changed eligibility or revision: %+v %+v", paused, unpaused)
	}
	input.Pause = ""
	input.PDFPage = EligibilityPDFPageImageOnly
	input.Available = &EnrichmentStages{}
	unknown := previewEligibilityTest(t, input)
	if unknown.Pause != EligibilityPauseUnknown || unknown.PolicyFingerprint != paused.PolicyFingerprint {
		t.Fatalf("operational evidence revised the policy: %+v", unknown)
	}
	assertEligibilityReason(t, unknown, EligibilityPageOCR, "runtime_unavailable")
	input.SourcePolicy = json.RawMessage(`{"files":{"rules":[{"path":"**","search":"metadata"}]}}`)
	changed := previewEligibilityTest(t, input)
	if changed.PolicyFingerprint == paused.PolicyFingerprint {
		t.Fatal("changed effective source policy did not change revision")
	}
	raw, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"other-fictional-directory", "sample.pdf", "source_policy", "relative_path"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("preview disclosed %q: %s", forbidden, raw)
		}
	}
	input.Scope = EligibilityScopeDenied
	input.SourcePolicy = nil
	if denied := previewEligibilityTest(t, input); denied.PolicyFingerprint == paused.PolicyFingerprint {
		t.Fatal("denied scope did not change revision")
	}
}

func TestEligibilityInvalidInputDoesNotEchoRawPolicyOrPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*EligibilityInput)
	}{
		{"class", func(i *EligibilityInput) { i.Class = "sensitive-fixture" }},
		{"visibility", func(i *EligibilityInput) { i.Visibility = "sensitive-fixture" }},
		{"scope", func(i *EligibilityInput) { i.Scope = "sensitive-fixture" }},
		{"pause", func(i *EligibilityInput) { i.Pause = "sensitive-fixture" }},
		{"family", func(i *EligibilityInput) { i.FileFamily = "sensitive-fixture" }},
		{"incompatible family", func(i *EligibilityInput) { i.FileFamily = "image" }},
		{"page on a non-PDF", func(i *EligibilityInput) { i.PDFPage = EligibilityPDFPageNativeText }},
		{"source-linked section on a note", func(i *EligibilityInput) { i.SourceLinkedSection = true }},
		{"absolute fixture path", func(i *EligibilityInput) { i.FixtureDirectory = "/sensitive-fixture" }},
		{"unknown policy field", func(i *EligibilityInput) { i.SourcePolicy = json.RawMessage(`{"sensitive-fixture":true}`) }},
		{"ambiguous files rules", func(i *EligibilityInput) {
			i.FixtureDirectory = "sensitive-fixture"
			// Use two equally specific patterns that both match the same path.
			i.SourcePolicy = json.RawMessage(`{"files":{"rules":[{"path":"?ensitive-fixture/sample.md","search":"text"},{"path":"sensitive-fixtur?/sample.md","search":"metadata"}]}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := approvedEligibilityInput(EligibilityNotes)
			tc.edit(&input)
			if _, err := PreviewIndexingEligibility(input); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "sensitive-fixture") {
				t.Fatalf("expected sanitized ErrInvalid, got %v", err)
			}
		})
	}
}

func approvedEligibilityInput(class EligibilityClass) EligibilityInput {
	return EligibilityInput{
		Class: class, Scope: EligibilityScopeApproved, Visibility: EligibilityVisibilityPermitted,
		Host: &allEligibilityHostStages, Available: &allEligibilityRuntimeStages,
	}
}

func previewEligibilityTest(t *testing.T, input EligibilityInput) EligibilityPreview {
	t.Helper()
	preview, err := PreviewIndexingEligibility(input)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

func assertEligibilityReason(t *testing.T, preview EligibilityPreview, stage EligibilityStage, want string) {
	t.Helper()
	for _, decision := range preview.Stages {
		if decision.Stage == stage {
			if decision.ReasonCode != want || decision.Eligible != (want == "eligible") {
				t.Fatalf("%s = %+v, want %s", stage, decision, want)
			}
			return
		}
	}
	t.Fatalf("missing decision for %s", stage)
}
