package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/boxregistry"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/workspaceactions"
)

func addFileMutations(files *cobra.Command, opts *options) {
	var editRoot, base string
	var stdin bool
	edit := &cobra.Command{Use: "edit <path>", Short: "Read a text edit base or submit replacement text against it", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if stdin != (base != "") {
				return fmt.Errorf("pass --stdin and --base together to submit an edit")
			}
			var replacement string
			var err error
			if stdin {
				replacement, err = readFileMutationText(cmd.InOrStdin(), 4<<20)
				if err != nil {
					return err
				}
			}
			cc, err := resolveCommandContext(opts)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			snapshot, err := cc.Client.FileMutationBase(ctx, cc.CorrelationID, editRoot, args[0], true)
			if err != nil {
				return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
			}
			b := snapshot.Data
			if b.Root != editRoot || b.Path != args[0] || b.BaseID == "" || b.File.ID == "" || b.Generation == "" {
				return fmt.Errorf("the file owner returned a different edit base")
			}
			if !b.Exists {
				return fmt.Errorf("file is absent; create it in Files or at the writable original path")
			}
			if !stdin {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(b)
			}
			if b.BaseID != base {
				return renderFileCommandError(cmd, opts, cc.CorrelationID, loomerrors.New("files.note_conflict", "files", "edit",
					"The file changed. Keep the draft and read the current file before editing again."))
			}
			input := map[string]string{"root": b.Root, "path": b.Path, "operation_id": "desktop_cli_" + ids.NewIdempotencyID(),
				"base_id": b.BaseID, "file_id": b.File.ID, "generation": b.Generation, "kind": "edit", "text": replacement}
			result, err := cc.Client.SubmitFileMutation(ctx, cc.CorrelationID, "note", input)
			if err != nil {
				return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
			}
			return writeFileMutation(cmd, result.Data, "accepted")
		}}
	edit.Flags().StringVar(&editRoot, "root", "box", "configured writable file root")
	edit.Flags().StringVar(&base, "base", "", "base_id returned by files edit before editing")
	edit.Flags().BoolVar(&stdin, "stdin", false, "read replacement UTF-8 text from standard input")
	files.AddCommand(edit)

	var moveRoot string
	move := &cobra.Command{Use: "move <source> <destination>", Aliases: []string{"rename"}, Short: "Move an entry within one writable root", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cc, err := resolveCommandContext(opts)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 4*time.Minute)
			defer cancel()
			input := workspaceactions.Input{Action: "move", Root: moveRoot, Path: args[0], ToRoot: moveRoot, ToPath: args[1]}
			read, err := cc.Client.FileOperationReview(ctx, cc.CorrelationID, input)
			if err != nil {
				return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
			}
			review := read.Data
			if review.Input != input {
				return fmt.Errorf("the file review did not match the selected paths")
			}

			switch {
			case review.Decision == "relocate_project" && review.Project != nil && boxregistry.IsBoxRef(moveRoot):
				endpoint := "workspace-path?" + url.Values{"box": {moveRoot}}.Encode()
				plan := map[string]any{"action": "plan", "kind": "relocate_project",
					"from_root": moveRoot, "to_root": moveRoot, "from": input.Path, "to": input.ToPath}
				result, err := cc.Client.SubmitFileMutation(ctx, cc.CorrelationID, endpoint, plan)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				p := result.Data
				if p.State != "planned" || p.ID == "" || p.PlanHash == "" || p.Project != review.Project.ID ||
					p.Source != input.Path || p.Destination != input.ToPath || p.FromRoot != moveRoot || p.ToRoot != moveRoot {
					return fmt.Errorf("the legacy location review did not match the selected paths")
				}
				plan["action"], plan["id"], plan["plan_hash"], plan["confirm"] = "apply", p.ID, p.PlanHash, true
				result, err = cc.Client.SubmitFileMutation(ctx, cc.CorrelationID, endpoint, plan)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				return writeFileMutation(cmd, result.Data, "complete")

			case review.Ordinary && review.SourceKind == "directory":
				id := "desktop_tree_cli_" + ids.NewIdempotencyID()
				plan := map[string]any{"root": moveRoot, "from": input.Path, "to": input.ToPath, "operation_id": id}
				result, err := cc.Client.SubmitFileMutation(ctx, cc.CorrelationID, "tree-move", plan)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				p := result.Data
				if p.State != "preview" || p.OperationID != id || p.PlanHash == "" || p.Root != moveRoot || p.From != input.Path || p.To != input.ToPath {
					return fmt.Errorf("the folder plan did not match the selected paths")
				}
				plan["plan_hash"], plan["confirm"] = p.PlanHash, true
				result, err = cc.Client.SubmitFileMutation(ctx, cc.CorrelationID, "tree-move", plan)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				return writeFileMutation(cmd, result.Data, "accepted")

			case review.Ordinary && review.SourceKind == "file":
				current, err := cc.Client.FileMutationBase(ctx, cc.CorrelationID, moveRoot, input.Path, false)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				b := current.Data
				if b.Root != moveRoot || b.Path != input.Path || b.File.ID == "" || b.BaseID == "" || b.Generation == "" {
					return fmt.Errorf("the source changed during review; review its current path again")
				}
				action := map[string]string{"root": moveRoot, "path": input.Path, "target": input.ToPath, "kind": "rename",
					"operation_id": "desktop_action_cli_" + ids.NewIdempotencyID(), "base_id": b.BaseID, "file_id": b.File.ID, "generation": b.Generation}
				result, err := cc.Client.SubmitFileMutation(ctx, cc.CorrelationID, "actions", action)
				if err != nil {
					return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
				}
				return writeFileMutation(cmd, result.Data, "accepted")
			}
			return fmt.Errorf("move unavailable: %s", review.Message)
		}}
	move.Flags().StringVar(&moveRoot, "root", "box", "configured writable file root for both paths")
	files.AddCommand(move)
}

func writeFileMutation(cmd *cobra.Command, receipt localclient.FileMutationReceipt, accepted string) error {
	if err := json.NewEncoder(cmd.OutOrStdout()).Encode(receipt); err != nil {
		return err
	}
	if receipt.State != accepted {
		// The receipt is already the complete response, including the reason.
		return &renderedCLIError{err: fmt.Errorf("file operation is %s: %s", receipt.State, receipt.Reason)}
	}
	return nil
}

func readFileMutationText(in io.Reader, limit int64) (string, error) {
	content, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return "", err
	}
	text := string(content)
	if int64(len(content)) > limit || !utf8.Valid(content) || strings.ContainsRune(text, 0) {
		return "", fmt.Errorf("supply UTF-8 text up to %d bytes", limit)
	}
	return text, nil
}
