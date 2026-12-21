package loomcli

import (
	"encoding/json"
	"fmt"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/filepolicy"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/projectcontracts"
)

func newNotesEligibilityCommand(opts *options) *cobra.Command {
	var family, scope, visibility, pause, page, fileRules string
	var host, available []string
	var selected, sourceLinked bool
	cmd := &cobra.Command{
		Use:   "eligibility <class>",
		Short: "Explain offline indexing eligibility for a hypothetical source",
		Long: `Preview searchable metadata and content stages for a hypothetical source.
Classes are notes, research_report, entity, document, code, dataset, archive,
image_scan, scratch, recovery, private, and unaccepted. Authorization, visibility,
pause, and capabilities are supplied as hypothetical evidence.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("box") || cmd.Flags().Changed("all-boxes") {
				return fmt.Errorf("eligibility accepts a hypothetical scope, without a Box selector")
			}
			input := knowledge.EligibilityInput{
				Class: knowledge.EligibilityClass(args[0]), FileFamily: family,
				Scope: knowledge.EligibilityScope(scope), Visibility: knowledge.EligibilityVisibility(visibility),
				Pause: knowledge.EligibilityPause(pause), PDFPage: knowledge.EligibilityPDFPage(page),
				Selected: selected, SourceLinkedSection: sourceLinked,
			}
			if cmd.Flags().Changed("host") {
				if !validEligibilityStages(host, "pdf-ocr", "image-ocr", "vectors", "image-description") {
					return fmt.Errorf("host stages must be distinct choices from pdf-ocr, image-ocr, vectors, and image-description")
				}
				input.Host = &knowledge.PipelinePolicy{
					PDFOCREnabled: slices.Contains(host, "pdf-ocr"), ImageOCREnabled: slices.Contains(host, "image-ocr"),
					EmbeddingsEnabled: slices.Contains(host, "vectors"), ImageDescriptionsEnabled: slices.Contains(host, "image-description"),
				}
			}
			if cmd.Flags().Changed("available") {
				if !validEligibilityStages(available, "ocr", "vectors", "image-description") {
					return fmt.Errorf("available stages must be distinct choices from ocr, vectors, and image-description")
				}
				input.Available = &knowledge.EnrichmentStages{
					OCR: slices.Contains(available, "ocr"), Embeddings: slices.Contains(available, "vectors"),
					Vision: slices.Contains(available, "image-description"),
				}
			}
			switch fileRules {
			case "unspecified":
			case "workspace", "protected":
				rules, err := filepolicy.WorkspaceFolderDefaults(nil)
				if err != nil {
					return err
				}
				input.SourcePolicy, err = json.Marshal(projectcontracts.KnowledgeSourcePolicy{Files: &rules})
				if err != nil {
					return err
				}
				if fileRules == "protected" {
					input.FixtureDirectory = "private_no_index"
				}
			default:
				return fmt.Errorf("file rules must be unspecified, workspace, or protected")
			}
			preview, err := knowledge.PreviewIndexingEligibility(input)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(preview)
			}
			return renderNotesEligibility(cmd, preview)
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return fmt.Errorf("invalid eligibility flag or value; see loom notes pipelines eligibility --help")
	})
	cmd.Flags().StringVar(&family, "family", "", "hypothetical file family (markdown, text, structured, code, docx, pdf, image, metadata_only)")
	cmd.Flags().StringVar(&scope, "scope", "unknown", "content authorization (unknown, approved, denied)")
	cmd.Flags().StringVar(&visibility, "visibility", "unknown", "metadata visibility (unknown, permitted, denied, private, unaccepted)")
	cmd.Flags().StringVar(&pause, "pause", "unknown", "processing pause evidence (unknown, paused, unpaused)")
	cmd.Flags().StringVar(&page, "pdf-page", "unknown", "PDF page evidence (unknown, native_text, image_only, unreadable)")
	cmd.Flags().StringVar(&fileRules, "file-rules", "unspecified", "synthetic file rules case (unspecified, workspace, protected)")
	cmd.Flags().BoolVar(&selected, "selected", false, "assume a class-specific selection for optional content or enrichment")
	cmd.Flags().BoolVar(&sourceLinked, "source-linked-section", false, "assume a research report section linked to its sources")
	cmd.Flags().StringSliceVar(&host, "host", nil, "host-enabled stages (pdf-ocr,image-ocr,vectors,image-description); omitted means unknown, empty means all disabled")
	cmd.Flags().StringSliceVar(&available, "available", nil, "runtime-available stages (ocr,vectors,image-description); omitted means unknown, empty means none available")
	return cmd
}

func validEligibilityStages(stages []string, allowed ...string) bool {
	for i, stage := range stages {
		if !slices.Contains(allowed, stage) || slices.Contains(stages[:i], stage) {
			return false
		}
	}
	return true
}

var notesEligibilityLabels = map[knowledge.EligibilityStage]string{
	knowledge.EligibilityMetadata:         "Searchable metadata",
	knowledge.EligibilityLexicalNative:    "Native text / lexical search",
	knowledge.EligibilityPageOCR:          "Page OCR",
	knowledge.EligibilityLinksAliases:     "Links and aliases",
	knowledge.EligibilitySemanticVectors:  "Semantic vectors",
	knowledge.EligibilityImageDescription: "Image description",
}

var notesEligibilityReasons = map[string]string{
	"eligible":                       "Eligible",
	"private_source":                 "Private source",
	"unaccepted_source":              "Unaccepted source",
	"recovery_catalogue_only":        "Available through the recovery catalogue only",
	"visibility_denied":              "Visibility denied",
	"visibility_unknown":             "Visibility unknown",
	"excluded_by_files_policy":       "Excluded by file rules",
	"files_policy_metadata_only":     "File rules allow metadata only",
	"excluded_by_class":              "Excluded for this class",
	"unsupported_stage":              "Unsupported for this file family",
	"scope_denied":                   "Scope authorization denied",
	"scope_authorization_unknown":    "Scope authorization unknown",
	"selection_required":             "Requires an explicit selection",
	"source_linked_section_required": "Requires a source-linked report section",
	"entity_description_required":    "Requires a selected text description of the entity",
	"disabled_by_source":             "Disabled by source policy",
	"host_policy_unknown":            "Host policy unknown",
	"disabled_by_host":               "Disabled by host policy",
	"native_page_text_available":     "Native page text is available. OCR is unnecessary.",
	"page_evidence_unknown":          "Page text evidence unknown",
	"page_has_no_native_text":        "Page has no native text",
	"no_eligible_text_stage":         "No eligible stage supplies text",
	"page_unreadable":                "Page is unreadable",
	"runtime_availability_unknown":   "Runtime availability unknown",
	"runtime_unavailable":            "Runtime unavailable",
}

func renderNotesEligibility(cmd *cobra.Command, preview knowledge.EligibilityPreview) error {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Hypothetical eligibility for %s (%s)\n", preview.Class, preview.FileFamily)
	fmt.Fprintf(out, "Scope authorization %s · visibility %s · processing pause %s\n\n", preview.Scope, preview.Visibility, preview.Pause)
	writer := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, stage := range preview.Stages {
		fmt.Fprintf(writer, "%s\t%s\n", notesEligibilityLabels[stage.Stage], notesEligibilityReasons[stage.ReasonCode])
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "\nPolicy fingerprint %s\n", preview.PolicyFingerprint)
	return err
}
