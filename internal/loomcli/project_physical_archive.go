package loomcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/storagearchive"
)

func addProjectPhysicalArchiveCommands(parent *cobra.Command, opts *options, restore bool) {
	if !restore {
		var operation string
		var yes bool
		command := &cobra.Command{Use: "reactivate <project-ref>", Short: "Release a completed restore for editing; do not start runtime resources", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			corr := correlation.Normalize(opts.correlationID)
			if !yes || operation == "" {
				return renderError(cmd, opts, corr, loomerrors.Wrap("project_archive.review_confirmation_required", "project_archive", "reactivate", "The exact --restore-operation and --yes are required.", nil))
			}
			cc, err := resolveCommandContext(opts)
			if err != nil {
				return renderError(cmd, opts, corr, err)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 4*time.Minute)
			defer cancel()
			stopWait := startProjectRequestWait(cmd, opts, operation, "restore-fence release", 2*time.Second, 15*time.Second)
			out, err := cc.Client.ReactivateProject(ctx, cc.CorrelationID, args[0], storagearchive.ProjectReactivationRequest{RestoreOperationID: operation, Confirm: true})
			stopWait()
			if err != nil {
				return renderError(cmd, opts, cc.CorrelationID, err)
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Project reactivated. Runtime resources remain stopped; use project plan/apply for selected resources.")
			return nil
		}}
		command.Flags().StringVar(&operation, "restore-operation", "", "exact completed restore operation")
		command.Flags().BoolVar(&yes, "yes", false, "confirm release of this restore's project fences")
		parent.AddCommand(command)
	}
	var digest string
	var yes bool
	command := &cobra.Command{Use: "recover <project-ref> <operation-id>", Short: "Recover the exact saved filesystem operation", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		corr := correlation.Normalize(opts.correlationID)
		if !yes || digest == "" {
			return renderError(cmd, opts, corr, loomerrors.Wrap("project_archive.review_confirmation_required", "project_archive", "recover", "The exact saved plan digest and --yes are required.", nil))
		}
		cc, err := resolveCommandContext(opts)
		if err != nil {
			return renderError(cmd, opts, corr, err)
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 4*time.Minute)
		defer cancel()
		stopWait := startProjectRequestWait(cmd, opts, args[1], "recovery", 2*time.Second, 15*time.Second)
		defer stopWait()
		in := storagearchive.ProjectPhysicalRecoverRequest{OperationID: args[1], PlanDigest: digest, Confirm: true}
		var out response.Envelope[storagearchive.ProjectPhysicalMutationSummary]
		if restore {
			out, err = cc.Client.RecoverProjectPhysicalRestore(ctx, cc.CorrelationID, args[0], in)
		} else {
			out, err = cc.Client.RecoverProjectPhysicalArchive(ctx, cc.CorrelationID, args[0], in)
		}
		if err != nil {
			return renderProjectPhysicalFailure(cmd, opts, cc.CorrelationID, out.Data, err)
		}
		if opts.jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
		}
		renderProjectPhysicalSummary(cmd.OutOrStdout(), out.Data)
		return nil
	}}
	command.Flags().StringVar(&digest, "plan-digest", "", "digest of the saved review")
	command.Flags().BoolVar(&yes, "yes", false, "confirm recovery of this exact operation")
	parent.AddCommand(command)
}

func renderProjectPhysicalSummary(w io.Writer, result storagearchive.ProjectPhysicalMutationSummary) {
	fmt.Fprintf(w, "Operation: %s\nPhase: %s\nRuntime: %s\nMutation blocked: %t; recoverable: %t; replay: %t\n", result.OperationID, result.Phase, result.ActivationState, result.MutationBlocked, result.Recoverable, result.Replay)
}

func renderProjectPhysicalFailure(cmd *cobra.Command, opts *options, corr string, result storagearchive.ProjectPhysicalMutationSummary, err error) error {
	if result.OperationID != "" {
		if opts.jsonOutput {
			failure := response.Failure(corr, loomerrors.Wrap("project_archive.outcome_unavailable", "project_archive", "operation", "Inspect the operation before retrying.", nil))
			var requestErr *localclient.RequestError
			if errors.As(err, &requestErr) {
				failure = requestErr.Envelope
			}
			_ = json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				response.ErrorEnvelope
				Data storagearchive.ProjectPhysicalMutationSummary `json:"data"`
			}{failure, result})
			return &renderedCLIError{err: err}
		}
		renderProjectPhysicalSummary(cmd.ErrOrStderr(), result)
	}
	return renderError(cmd, opts, corr, loomerrors.Wrap("project_archive.outcome_unavailable", "project_archive", "operation", "Request did not complete; inspect before retrying.", err))
}
