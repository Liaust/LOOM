package knowledge

import (
	"context"
	"fmt"
	"html"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type FileSearchResult struct {
	sourceRoot      string
	FileID          string             `json:"file_id"`
	Title           string             `json:"title"`
	Path            string             `json:"path"`
	Node            string             `json:"node"`
	Project         string             `json:"project,omitempty"`
	Category        string             `json:"category"`
	Lifecycle       string             `json:"lifecycle"`
	Excerpt         string             `json:"excerpt,omitempty"`
	Content         string             `json:"content"`
	Location        string             `json:"location,omitempty"`
	PDFPage         int                `json:"pdf_page,omitempty"`
	PDFSourceMtime  *time.Time         `json:"pdf_source_mtime,omitempty"`
	PassageFollowup *NotesPassageInput `json:"passage_followup,omitempty"`
}

type FileSearchResultSet struct {
	Query   string             `json:"query"`
	Mode    string             `json:"mode"`
	Limit   int                `json:"limit"`
	Results []FileSearchResult `json:"results"`
	Notice  string             `json:"notice,omitempty"`
}

func (s *Service) SearchFiles(ctx context.Context, input NotesSearchInput) (FileSearchResultSet, error) {
	limit := input.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	input.RequireCurrent = true
	input.fileView = true
	input.discoveryLimit = limit
	// The indexed reader groups candidates by file and keeps four finalists
	// beyond the display limit. Keep the existing wider pool for other modes.
	input.Limit = min(50, limit*4)
	if normalizeNotesSearchMode(input.Mode) == NotesSearchModeLexical {
		input.Limit = min(50, limit+4)
	}
	detailed, err := s.SearchNotes(ctx, input)
	if err != nil {
		return FileSearchResultSet{}, err
	}
	out := FileSearchResultSet{Query: detailed.Query, Mode: detailed.Mode, Limit: limit, Results: []FileSearchResult{}, Notice: fileSearchNotice(detailed)}
	seen := map[string]bool{}
	for _, hit := range detailed.Results {
		fileID := hit.FileID
		if fileID == "" || seen[fileID] {
			continue
		}
		seen[fileID] = true
		path := hit.CanonicalPath
		if path == "" {
			path = hit.SourcePath
		}
		if hit.filePath != "" {
			path = hit.filePath
		}
		if notesPhysicalSearchPath(input) && !strings.HasPrefix(path+"/", strings.TrimRight(filepath.Clean(input.Path), "/")+"/") {
			continue
		}
		file := FileSearchResult{FileID: fileID, Title: firstNonEmpty(hit.Title, filepath.Base(path)),
			Path: path, Node: hit.SourceNodeKey, Project: hit.ProjectName, Category: hit.SourceCategory,
			Lifecycle: string(hit.SourceLifecycle), Content: "metadata_only"}
		if !hit.MetadataOnly && hit.SourceKind != KnowledgeMetadataSearchSourceKind && hit.TextSource != TextSourceMetadataText &&
			(hit.SemanticRank > 0 || slices.Contains(hit.MatchReasons, "body")) {
			file.Content, file.Excerpt = "indexed_text", compactFileExcerpt(hit.Snippet, 700)
			if hit.ValidPassageFollowup() {
				file.PassageFollowup = hit.PassageFollowup
				if hit.Freshness.Current {
					file.PDFPage = hit.pdfPage
					// A document's embedded modification date is not its filesystem mtime.
					if file.PDFPage > 0 && hit.RecencyBasis == AbsoluteTimeBasisSourceFilesystemMtime {
						file.PDFSourceMtime = hit.SourceModifiedAt
					}
				}
				if notesCustodyText(hit.StructuralPath, 4096) {
					file.Location = hit.StructuralPath
				}
			}
		}
		out.Results = append(out.Results, file)
		if len(out.Results) == limit {
			break
		}
	}
	if len(out.Results) < limit {
		metadata, err := s.metadataFileResults(ctx, input, "", limit*2)
		if err != nil {
			return out, err
		}
		for _, hit := range metadata {
			if seen[hit.FileID] {
				continue
			}
			out.Results = append(out.Results, hit)
			seen[hit.FileID] = true
			if len(out.Results) == limit {
				break
			}
		}
	}
	return out, nil
}

func fileSearchNotice(detailed NotesSearchResultSet) string {
	parts := nonEmptyStrings("Published index coverage is unknown. Unpublished text is outside its coverage.", detailed.FallbackReason)
	if detailed.CandidateRetrievalTruncated {
		parts = append(parts, "Results are bounded; narrow the query for more matches.")
	}
	return strings.Join(parts, " ")
}

func notesPhysicalSearchPath(input NotesSearchInput) bool {
	return input.fileView && filepath.IsAbs(input.Path)
}

// Folder search follows the file owner's current location. A physical folder
// can be searched without a registered project or an alias.
func notesPhysicalSearchPathSQL(input NotesSearchInput, args *[]any) string {
	return notesSearchPathPrefixSQL(input.Path, notesFilePhysicalLocationSQL("root"), args)
}

// Archived custody carries the physical location after a move. Active files
// use the current managed path when present, with the enrolled path as fallback.
func notesFilePhysicalLocationSQL(root string) string {
	return `(SELECT CASE WHEN c.source_lifecycle='archived' THEN c.canonical_path
 ELSE COALESCE(NULLIF(f.managed_source_path,''),CASE WHEN starts_with(c.canonical_path,'/')
 THEN c.canonical_path WHEN starts_with(` + root + `.source_path,'/')
 THEN rtrim(` + root + `.source_path,'/')||'/'||ko.relative_path ELSE ko.source_path END) END
 FROM knowledge.notes_object_custody c LEFT JOIN files.file_metadata f ON f.object_id=ko.canonical_file_id
 WHERE c.knowledge_object_id=ko.knowledge_object_id)`
}

func notesSearchPathPrefixSQL(path, location string, args *[]any) string {
	*args = append(*args, filepath.Clean(path))
	return fmt.Sprintf("starts_with(%s||'/',rtrim($%d,'/')||'/')", location, len(*args))
}

func notesFileSearchLocationSQL(input NotesSearchInput, fallback string) string {
	if input.fileView {
		return notesCitationLocationSQL(fallback)
	}
	return fallback
}

// Prefer a single extractor page even when the chunk also has a heading.
// A multi-page historical chunk does not prove which page matched.
// The chunk alias is kc on the admitted search and citation queries.
func notesCitationLocationSQL(fallback string) string {
	return `COALESCE(` + notesSinglePageLocatorSQL("kc") + `,` + fallback + `)`
}

func notesSinglePageLocatorSQL(chunk string) string {
	locators := `(` + chunk + `.metadata->'source_locators')`
	first := `(` + chunk + `.metadata#>>'{source_locators,0}')`
	return `CASE WHEN ` + locators + `=jsonb_build_array(` + first + `)
		AND ` + first + ` ~ '^page[:/][1-9][0-9]{0,5}$' THEN ` + first + ` END`
}

func notesPDFPageSQL(object, chunk string) string {
	return `CASE WHEN ` + object + `.file_class='pdf' THEN COALESCE(substring(` + notesSinglePageLocatorSQL(chunk) + ` FROM 6)::int,0) ELSE 0 END`
}

func compactFileExcerpt(value string, limit int) string {
	value = strings.NewReplacer("<b>", "", "</b>", "", "<mark>", "", "</mark>", "", "<loom-hit>", "", "</loom-hit>", "").Replace(value)
	value = html.UnescapeString(value)
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit]) + "..."
}
