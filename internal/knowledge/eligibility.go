package knowledge

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode"

	"loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/storagecatalog"
)

const EligibilitySchemaVersion = "knowledge.eligibility.v1"

type EligibilityClass string
type EligibilityScope string
type EligibilityVisibility string
type EligibilityPause string
type EligibilityPDFPage string

const (
	EligibilityNotes          EligibilityClass = "notes"
	EligibilityResearchReport EligibilityClass = "research_report"
	EligibilityEntity         EligibilityClass = "entity"
	EligibilityDocument       EligibilityClass = "document"
	EligibilityCode           EligibilityClass = "code"
	EligibilityDataset        EligibilityClass = "dataset"
	EligibilityArchive        EligibilityClass = "archive"
	EligibilityImageScan      EligibilityClass = "image_scan"
	EligibilityScratch        EligibilityClass = "scratch"
	EligibilityRecovery       EligibilityClass = "recovery"
	EligibilityPrivate        EligibilityClass = "private"
	EligibilityUnaccepted     EligibilityClass = "unaccepted"

	EligibilityScopeUnknown  EligibilityScope = "unknown"
	EligibilityScopeApproved EligibilityScope = "approved"
	EligibilityScopeDenied   EligibilityScope = "denied"

	EligibilityVisibilityUnknown    EligibilityVisibility = "unknown"
	EligibilityVisibilityPermitted  EligibilityVisibility = "permitted"
	EligibilityVisibilityDenied     EligibilityVisibility = "denied"
	EligibilityVisibilityPrivate    EligibilityVisibility = "private"
	EligibilityVisibilityUnaccepted EligibilityVisibility = "unaccepted"

	EligibilityPauseUnknown EligibilityPause = "unknown"
	EligibilityPaused       EligibilityPause = "paused"
	EligibilityUnpaused     EligibilityPause = "unpaused"

	EligibilityPDFPageUnknown    EligibilityPDFPage = "unknown"
	EligibilityPDFPageNativeText EligibilityPDFPage = "native_text"
	EligibilityPDFPageImageOnly  EligibilityPDFPage = "image_only"
	EligibilityPDFPageUnreadable EligibilityPDFPage = "unreadable"
)

// EligibilityInput describes a hypothetical source. FixtureDirectory is only a
// relative string for applying supplied source rules to a generated filename.
// Host and Available describe separate policy and runtime evidence.
type EligibilityInput struct {
	Class               EligibilityClass
	FileFamily          string
	Scope               EligibilityScope
	Visibility          EligibilityVisibility
	Pause               EligibilityPause
	PDFPage             EligibilityPDFPage
	Selected            bool
	SourceLinkedSection bool
	Host                *PipelinePolicy
	Available           *EnrichmentStages
	SourcePolicy        json.RawMessage
	FixtureDirectory    string
}

type EligibilityStage string

const (
	EligibilityMetadata         EligibilityStage = "metadata"
	EligibilityLexicalNative    EligibilityStage = "lexical_native_text"
	EligibilityPageOCR          EligibilityStage = "page_ocr"
	EligibilityLinksAliases     EligibilityStage = "links_aliases"
	EligibilitySemanticVectors  EligibilityStage = "semantic_vectors"
	EligibilityImageDescription EligibilityStage = "image_description"
)

type EligibilityDecision struct {
	Stage      EligibilityStage `json:"stage"`
	Eligible   bool             `json:"eligible"`
	ReasonCode string           `json:"reason_code"`
}

type EligibilityPreview struct {
	SchemaVersion     string                `json:"schema_version"`
	Mode              string                `json:"mode"`
	Class             EligibilityClass      `json:"class"`
	FileFamily        string                `json:"file_family"`
	PipelineVersion   string                `json:"pipeline_version"`
	Scope             EligibilityScope      `json:"scope_authorization"`
	Visibility        EligibilityVisibility `json:"visibility"`
	Pause             EligibilityPause      `json:"processing_pause"`
	PolicyFingerprint string                `json:"policy_fingerprint"`
	Stages            []EligibilityDecision `json:"stages"`
}

type eligibilityClassPolicy struct {
	families        []string // First entry is the family used when one is omitted.
	defaultContent  []EligibilityStage
	selectedContent []EligibilityStage
}

var eligibilityClasses = map[EligibilityClass]eligibilityClassPolicy{
	EligibilityNotes: {
		families:        []string{"markdown", "text"},
		defaultContent:  []EligibilityStage{EligibilityLexicalNative, EligibilityLinksAliases},
		selectedContent: []EligibilityStage{EligibilitySemanticVectors},
	},
	EligibilityResearchReport: {
		families:       []string{"markdown", "text", "pdf", "docx"},
		defaultContent: []EligibilityStage{EligibilityLexicalNative, EligibilityLinksAliases, EligibilityPageOCR, EligibilitySemanticVectors},
	},
	EligibilityEntity: {
		families:        []string{"structured", "text", "markdown"},
		defaultContent:  []EligibilityStage{EligibilityLexicalNative, EligibilityLinksAliases},
		selectedContent: []EligibilityStage{EligibilitySemanticVectors},
	},
	EligibilityDocument: {
		families:        []string{"pdf", "docx", "text"},
		defaultContent:  []EligibilityStage{EligibilityLexicalNative, EligibilityLinksAliases, EligibilityPageOCR},
		selectedContent: []EligibilityStage{EligibilitySemanticVectors},
	},
	EligibilityCode: {
		families:       []string{"code", "structured", "text"},
		defaultContent: []EligibilityStage{EligibilityLexicalNative},
	},
	EligibilityDataset: {families: []string{"metadata_only", "structured"}},
	EligibilityArchive: {
		families:        []string{"metadata_only", "text", "markdown", "pdf", "docx"},
		selectedContent: []EligibilityStage{EligibilityLexicalNative},
	},
	EligibilityImageScan: {
		families:        []string{"image", "pdf"},
		selectedContent: []EligibilityStage{EligibilityPageOCR, EligibilityImageDescription},
	},
	EligibilityScratch:    {},
	EligibilityRecovery:   {},
	EligibilityPrivate:    {},
	EligibilityUnaccepted: {},
}

// PreviewIndexingEligibility evaluates policy only. It never loads a source,
// verifies supplied authorization, probes a runtime, or submits work.
func PreviewIndexingEligibility(input EligibilityInput) (EligibilityPreview, error) {
	class, ok := eligibilityClasses[input.Class]
	if !ok {
		return EligibilityPreview{}, fmt.Errorf("%w: select a supported eligibility class", ErrInvalid)
	}
	if err := input.normalize(class); err != nil {
		return EligibilityPreview{}, err
	}
	object := eligibilityFixture(input.FileFamily, input.FixtureDirectory)
	definition := PipelineDefinitionForObject(object)
	var source *projectcontracts.KnowledgeSourcePolicy
	var search string
	if len(input.SourcePolicy) > 0 {
		policy, err := projectcontracts.DecodeKnowledgeSourcePolicy(input.SourcePolicy)
		if err == nil {
			source, search, err = resolveKnowledgeSourcePolicy(object, ".", policy)
		}
		if err != nil {
			return EligibilityPreview{}, fmt.Errorf("%w: eligibility source policy is malformed or ambiguous", ErrInvalid)
		}
	}

	preview := EligibilityPreview{
		SchemaVersion: EligibilitySchemaVersion, Mode: "hypothetical", Class: input.Class, FileFamily: definition.FileFamily,
		PipelineVersion: definition.Version, Scope: input.Scope, Visibility: input.Visibility,
	}
	// Show OCR before vectors, whose eligibility can depend on OCR for a scan.
	stages := []EligibilityStage{EligibilityMetadata, EligibilityLexicalNative, EligibilityPageOCR, EligibilityLinksAliases, EligibilitySemanticVectors, EligibilityImageDescription}
	for _, stage := range stages {
		key, supported := eligibilityPipelineStage(definition, stage)
		reason := eligibilityPolicyReason(input, class, stage, key, supported, source, search)
		preview.Stages = append(preview.Stages, EligibilityDecision{Stage: stage, Eligible: reason == "eligible", ReasonCode: reason})
	}
	// The revision includes effective policy and stage contracts. Pause, page
	// evidence and runtime availability can change without revising policy.
	revision, err := json.Marshal([]any{preview, definition})
	if err != nil {
		return EligibilityPreview{}, err
	}
	preview.PolicyFingerprint = hashArtifactValue(string(revision))
	preview.Pause = input.Pause
	applyEligibilityEvidence(input, preview.Stages)
	return preview, nil
}

func (input *EligibilityInput) normalize(class eligibilityClassPolicy) error {
	if input.Scope == "" {
		input.Scope = EligibilityScopeUnknown
	}
	if input.Visibility == "" {
		input.Visibility = EligibilityVisibilityUnknown
	}
	if input.Pause == "" {
		input.Pause = EligibilityPauseUnknown
	}
	if input.PDFPage == "" {
		input.PDFPage = EligibilityPDFPageUnknown
	}
	switch input.Scope {
	case EligibilityScopeUnknown, EligibilityScopeApproved, EligibilityScopeDenied:
	default:
		return fmt.Errorf("%w: scope must be unknown, approved, or denied", ErrInvalid)
	}
	switch input.Visibility {
	case EligibilityVisibilityUnknown, EligibilityVisibilityPermitted, EligibilityVisibilityDenied, EligibilityVisibilityPrivate, EligibilityVisibilityUnaccepted:
	default:
		return fmt.Errorf("%w: visibility must be unknown, permitted, denied, private, or unaccepted", ErrInvalid)
	}
	switch input.Pause {
	case EligibilityPauseUnknown, EligibilityPaused, EligibilityUnpaused:
	default:
		return fmt.Errorf("%w: pause must be unknown, paused, or unpaused", ErrInvalid)
	}
	if input.FileFamily == "" {
		input.FileFamily = "metadata_only"
		if len(class.families) > 0 {
			input.FileFamily = class.families[0]
		}
	}
	if _, ok := eligibilityFixtureFiles[input.FileFamily]; !ok ||
		input.FileFamily != "metadata_only" && len(class.families) > 0 && !slices.Contains(class.families, input.FileFamily) {
		return fmt.Errorf("%w: unsupported file family for this eligibility class", ErrInvalid)
	}
	switch input.PDFPage {
	case EligibilityPDFPageUnknown:
	case EligibilityPDFPageNativeText, EligibilityPDFPageImageOnly, EligibilityPDFPageUnreadable:
		if input.FileFamily != "pdf" {
			return fmt.Errorf("%w: page evidence applies to PDF only", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: page evidence must be unknown, native_text, image_only, or unreadable", ErrInvalid)
	}
	if input.SourceLinkedSection && input.Class != EligibilityResearchReport {
		return fmt.Errorf("%w: source-linked section applies to research reports only", ErrInvalid)
	}
	if input.FixtureDirectory == "" {
		input.FixtureDirectory = "."
	}
	if !fs.ValidPath(input.FixtureDirectory) || strings.Contains(input.FixtureDirectory, "\\") || strings.ContainsFunc(input.FixtureDirectory, unicode.IsControl) {
		return fmt.Errorf("%w: expected a canonical relative fixture directory", ErrInvalid)
	}
	return nil
}

var eligibilityFixtureFiles = map[string]struct{ class, name string }{
	"markdown":      {storagecatalog.FileClassMarkdown, "sample.md"},
	"text":          {storagecatalog.FileClassText, "sample.txt"},
	"structured":    {storagecatalog.FileClassCode, "sample.json"},
	"code":          {storagecatalog.FileClassCode, "sample.go"},
	"docx":          {storagecatalog.FileClassOfficeDocument, "sample.docx"},
	"pdf":           {storagecatalog.FileClassPDF, "sample.pdf"},
	"image":         {storagecatalog.FileClassImage, "sample.png"},
	"metadata_only": {storagecatalog.FileClassText, "sample.canvas"},
}

func eligibilityFixture(family, directory string) KnowledgeObject {
	file := eligibilityFixtureFiles[family]
	return KnowledgeObject{FileClass: file.class, RelativePath: path.Join(directory, file.name)}
}

func eligibilityPipelineStage(definition PipelineDefinition, stage EligibilityStage) (string, bool) {
	var key string
	switch stage {
	case EligibilityMetadata:
		key = FilePipelineStageMetadata
	case EligibilityLexicalNative:
		key = FilePipelineStageNativeText
		if !slices.ContainsFunc(definition.Stages, func(stage PipelineStageDefinition) bool { return stage.StageKey == FilePipelineStageLexicalIndex }) {
			return key, false
		}
	case EligibilityLinksAliases:
		key = FilePipelineStageNativeText
		// These extractors can produce links from the native document.
		if definition.FileFamily != "markdown" && definition.FileFamily != "docx" {
			return key, false
		}
	case EligibilityPageOCR:
		key = FilePipelineStagePDFOCR
		if definition.FileFamily == "image" {
			key = FilePipelineStageImageOCR
		}
	case EligibilitySemanticVectors:
		key = FilePipelineStageEmbedding
	case EligibilityImageDescription:
		key = FilePipelineStageImageDescription
	}
	return key, slices.ContainsFunc(definition.Stages, func(stage PipelineStageDefinition) bool { return stage.StageKey == key })
}

func eligibilityPolicyReason(input EligibilityInput, class eligibilityClassPolicy, stage EligibilityStage, key string, supported bool, source *projectcontracts.KnowledgeSourcePolicy, search string) string {
	switch {
	case input.Class == EligibilityPrivate || input.Visibility == EligibilityVisibilityPrivate:
		return "private_source"
	case input.Class == EligibilityUnaccepted || input.Visibility == EligibilityVisibilityUnaccepted:
		return "unaccepted_source"
	case input.Class == EligibilityRecovery:
		return "recovery_catalogue_only"
	case input.Visibility == EligibilityVisibilityDenied:
		return "visibility_denied"
	case input.Visibility == EligibilityVisibilityUnknown:
		return "visibility_unknown"
	case search == "none":
		return "excluded_by_files_policy"
	case stage == EligibilityMetadata:
		return "eligible"
	case search == "metadata":
		return "files_policy_metadata_only"
	}
	selected := slices.Contains(class.selectedContent, stage)
	if !selected && !slices.Contains(class.defaultContent, stage) {
		return "excluded_by_class"
	}
	if !supported {
		return "unsupported_stage"
	}
	switch input.Scope {
	case EligibilityScopeDenied:
		return "scope_denied"
	case EligibilityScopeUnknown:
		return "scope_authorization_unknown"
	}
	if selected && !input.Selected {
		return "selection_required"
	}
	if input.Class == EligibilityEntity && stage == EligibilitySemanticVectors && input.FileFamily == "structured" {
		return "entity_description_required"
	}
	if input.Class == EligibilityResearchReport && stage == EligibilitySemanticVectors && !input.SourceLinkedSection {
		return "source_linked_section_required"
	}
	if !eligibilityEnrichment(stage) {
		return "eligible"
	}
	if sourceStageDisabled(key, source) {
		return "disabled_by_source"
	}
	if input.Host == nil {
		return "host_policy_unknown"
	}
	if !eligibilityHostAllows(*input.Host, key) {
		return "disabled_by_host"
	}
	return "eligible"
}

func eligibilityHostAllows(host PipelinePolicy, key string) bool {
	switch key {
	case FilePipelineStagePDFOCR:
		return host.PDFOCREnabled
	case FilePipelineStageImageOCR:
		return host.ImageOCREnabled
	case FilePipelineStageEmbedding:
		return host.EmbeddingsEnabled
	case FilePipelineStageImageDescription:
		return host.ImageDescriptionsEnabled
	default:
		return false
	}
}

func eligibilityEnrichment(stage EligibilityStage) bool {
	return stage == EligibilityPageOCR || stage == EligibilitySemanticVectors || stage == EligibilityImageDescription
}

func applyEligibilityEvidence(input EligibilityInput, decisions []EligibilityDecision) {
	ocrEligible := false
	for i := range decisions {
		decision := &decisions[i]
		if !decision.Eligible {
			continue
		}
		reason := eligibilityEvidenceReason(input, decision.Stage, ocrEligible)
		decision.Eligible = reason == "eligible"
		decision.ReasonCode = reason
		if decision.Stage == EligibilityPageOCR {
			ocrEligible = decision.Eligible
		}
	}
}

func eligibilityEvidenceReason(input EligibilityInput, stage EligibilityStage, ocrEligible bool) string {
	if input.FileFamily == "pdf" {
		switch input.PDFPage {
		case EligibilityPDFPageNativeText:
			if stage == EligibilityPageOCR {
				return "native_page_text_available"
			}
		case EligibilityPDFPageUnknown:
			if stage == EligibilityPageOCR || stage == EligibilitySemanticVectors {
				return "page_evidence_unknown"
			}
		case EligibilityPDFPageImageOnly:
			if stage == EligibilityLexicalNative {
				return "page_has_no_native_text"
			}
			if stage == EligibilitySemanticVectors && !ocrEligible {
				return "no_eligible_text_stage"
			}
		case EligibilityPDFPageUnreadable:
			if stage != EligibilityMetadata {
				return "page_unreadable"
			}
		}
	}
	if eligibilityEnrichment(stage) {
		available := input.Available
		switch {
		case available == nil:
			return "runtime_availability_unknown"
		case stage == EligibilityPageOCR && !available.OCR,
			stage == EligibilitySemanticVectors && !available.Embeddings,
			stage == EligibilityImageDescription && !available.Vision:
			return "runtime_unavailable"
		}
	}
	return "eligible"
}
