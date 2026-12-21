package loomcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/localclient"
)

func runRankedNotesSearch(cmd *cobra.Command, opts *options, query string, input knowledge.NotesSearchInput) error {
	fail := func(code, summary string) error {
		return renderError(cmd, opts, correlation.Normalize(opts.correlationID), loomerrors.New(code, "knowledge", "notes_search", summary))
	}
	if opts.allBoxes || !boxregistry.IsBoxRef("box:"+opts.boxRef) ||
		ids.Validate(ids.ProjectPrefix, input.ProjectRef) != nil ||
		ids.Validate(ids.NotesSourceRootPrefix, input.RootRef) != nil {
		return fail("notes.ranked_scope_required", "Use --box with one canonical Box ID, --project with an exact project ID, and --root with an exact Notes root ID.")
	}
	// Quoted phrases and filter syntax are passed as literal ranked text.
	input.Query = strings.TrimSpace(query)
	input.ProjectID, input.ProjectRef = input.ProjectRef, ""
	input.NotesSourceRootID, input.RootRef = input.RootRef, ""
	cc, err := resolveCommandContext(opts)
	if err != nil {
		return fail("notes.ranked_unavailable", "Could not connect to the local LOOM socket.")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	envelope, err := cc.Client.SearchRankedKnowledgeNotes(ctx, cc.CorrelationID, input)
	if err != nil {
		var remote *localclient.RequestError
		var local *loomerrors.Error
		switch {
		case errors.As(err, &local):
			return fail(local.Code, local.Summary)
		case errors.As(err, &remote) && remote.StatusCode == http.StatusBadRequest:
			return fail("notes.ranked_input", "Use a bounded literal query, one active project root, and relevance order.")
		case errors.As(err, &remote) && remote.StatusCode == http.StatusForbidden:
			return fail("notes.ranked_denied", "Verified Knowledge profile access is required.")
		default:
			return fail("notes.ranked_unavailable", "Ranked search could not verify a result. Filename search remains available through loom files find.")
		}
	}
	if envelope.Data.State != knowledge.NotesSearchAdmissionChecked {
		return fail("notes.ranked_unavailable", "Ranked search could not verify a result.")
	}
	if opts.jsonOutput {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope.Data)
	}
	return renderRankedNotesSearch(cmd.OutOrStdout(), envelope.Data)
}

func renderRankedNotesSearch(w io.Writer, page knowledge.NotesSearchAdmissionPage) error {
	var out strings.Builder
	if len(page.Hits) == 0 {
		fmt.Fprintln(&out, "No verified passages in this search.")
	}
	fmt.Fprintln(&out, "Index coverage is unknown.")
	for _, hit := range page.Hits {
		if hit.Citation != nil {
			fmt.Fprintf(&out, "%s  %s\n  Citation %s · revision %s\n",
				hit.Title, hit.Citation.Label, hit.Citation.SourceRef, hit.Reference.KnowledgeObjectVersionID)
		}
	}
	_, err := io.WriteString(w, out.String())
	return err
}
