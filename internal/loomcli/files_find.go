package loomcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/workspacefiles"
)

func newFilesFindCommand(opts *options) *cobra.Command {
	var input workspacefiles.SearchInput
	var archive bool
	var fieldList string
	cmd := &cobra.Command{
		Use: "find <filename-or-archive>", Short: "Find originals by name or list members of an approved application ZIP", Args: cobra.ExactArgs(1),
		Example: "  loom files find report.md --limit 25 --json\n  loom files find export.zip --archive --root <application-root> --json",
		RunE: func(cmd *cobra.Command, args []string) error {
			query := input
			query.Query = args[0]
			if strings.TrimSpace(query.Query) == "" || query.Limit < 1 || query.Limit > 100 {
				return &cliUsageError{errors.New("use a non-empty filename and a limit from 1 to 100")}
			}
			if archive && !workspacefiles.IsApplicationRoot(query.Root) {
				return &cliUsageError{errors.New("--archive requires an exact application root from files application-data")}
			}
			fields, err := parseCLIFields(fieldList,
				[]string{"name", "relative_path", "kind", "size", "modified_at", "revision", "read_only"},
				"relative_path", "revision")
			if err != nil {
				return err
			}
			if fieldList != "" && !opts.jsonOutput {
				return &cliUsageError{errors.New("--fields requires --json")}
			}
			cc, err := resolveCommandContext(opts)
			if err != nil {
				return renderFileCommandError(cmd, opts, opts.correlationID, err)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			if archive {
				result, err := cc.Client.FileArchiveMembers(ctx, cc.CorrelationID, query.Root, query.Query)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				if opts.jsonOutput {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
				}
				for _, member := range result.Data.Members {
					fmt.Fprintf(cmd.OutOrStdout(), "%s  %s\n", member.ID, member.Name)
				}
				if len(result.Data.Members) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No regular files in this archive.")
				}
				return nil
			}
			result, err := cc.Client.FindFiles(ctx, cc.CorrelationID, query)
			if err != nil {
				return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
			}
			w := cmd.OutOrStdout()
			if opts.jsonOutput {
				rows, err := projectCLIRows(result.Data.Entries, fields)
				if err != nil {
					return err
				}
				type page struct {
					workspacefiles.SearchPage
					Entries json.RawMessage `json:"entries"`
				}
				data := page{result.Data, rows}
				return json.NewEncoder(w).Encode(struct {
					OK   bool        `json:"ok"`
					Data page        `json:"data"`
					Meta cliPageMeta `json:"meta"`
					page
				}{result.OK, data, cliPageMeta{result.Meta, cliCursor(result.Data.NextCursor)}, data})
			}
			for _, entry := range result.Data.Entries {
				fmt.Fprintln(w, entry.RelativePath)
			}
			if len(result.Data.Entries) == 0 && result.Data.Coverage == "complete" && !result.Data.HasMore {
				fmt.Fprintln(w, "No matching filenames in this folder.")
			}
			if result.Data.Coverage != "complete" {
				fmt.Fprintf(w, "Filesystem coverage %s\n", result.Data.Coverage)
			}
			if result.Data.NextCursor != "" {
				fmt.Fprintf(w, "More folders remain. Continue with --cursor %s\n", result.Data.NextCursor)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&input.Root, "root", "box", "configured source root")
	cmd.Flags().StringVar(&input.Path, "path", "", "search within this folder")
	cmd.Flags().StringVar(&input.Cursor, "cursor", "", "continue an incomplete search with the same query, root and folder")
	cmd.Flags().IntVar(&input.Limit, "limit", 25, "maximum matching filenames per page (1-100)")
	cmd.Flags().StringVar(&fieldList, "fields", "", "JSON fields: name, relative_path, kind, size, modified_at, revision, read_only")
	cmd.Flags().BoolVar(&archive, "archive", false, "list safe members of an approved application ZIP; requires --root")
	for _, flag := range []string{"path", "cursor", "limit", "fields"} {
		cmd.MarkFlagsMutuallyExclusive("archive", flag)
	}
	describeCLIOperation[workspacefiles.SearchPage](cmd, false, "safe with the same query and cursor", "transport.unavailable", "files.invalid_cursor")
	return cmd
}
