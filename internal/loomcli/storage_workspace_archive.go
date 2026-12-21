package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/storagearchive"
)

func newStorageWorkspaceArchiveCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "workspace",
		Short: "Inspect and recover saved workspace archive operations",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newStorageWorkspaceArchiveInspectCommand(opts), newStorageWorkspaceArchiveRecoverCommand(opts))
	return cmd
}

func newStorageWorkspaceArchiveInspectCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <operation-id>",
		Short: "Inspect one authorized workspace archive lifecycle operation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			commandCtx, err := resolveCommandContext(opts)
			if err != nil {
				return renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			envelope, err := commandCtx.Client.InspectWorkspaceArchive(ctx, commandCtx.CorrelationID, args[0])
			if err != nil {
				return renderWorkspaceArchiveTransportError(cmd, opts, commandCtx.CorrelationID, "inspect", err)
			}
			return renderWorkspaceMoveInspection(cmd, opts, envelope.Data)
		},
	}
}

func newStorageWorkspaceArchiveRecoverCommand(opts *options) *cobra.Command {
	var digest string
	var confirm bool
	cmd := &cobra.Command{
		Use:   "recover <operation-id>",
		Short: "Resume one durable workspace archive lifecycle operation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm || strings.TrimSpace(digest) == "" {
				return fmt.Errorf("--yes and --plan-digest are required for workspace recovery")
			}
			commandCtx, err := resolveCommandContext(opts)
			if err != nil {
				return renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			envelope, err := commandCtx.Client.RecoverWorkspaceArchive(ctx, commandCtx.CorrelationID, storagearchive.WorkspaceMoveRecoverRequest{
				OperationID: args[0], PlanDigest: digest, Confirm: true,
			})
			if err != nil {
				return renderWorkspaceArchiveTransportError(cmd, opts, commandCtx.CorrelationID, "recover", err)
			}
			return renderWorkspaceMoveInspection(cmd, opts, envelope.Data)
		},
	}
	cmd.Flags().StringVar(&digest, "plan-digest", "", "exact digest of the saved operation")
	cmd.Flags().BoolVar(&confirm, "yes", false, "confirm recovery of the reviewed operation")
	return cmd
}

func renderWorkspaceMoveInspection(cmd *cobra.Command, opts *options, inspection storagearchive.WorkspaceMoveInspectionSummary) error {
	if opts.jsonOutput {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(inspection)
	}
	if opts.plainOutput {
		fmt.Fprintln(cmd.OutOrStdout(), inspection.OperationID)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s %s: %s (%s)\n", strings.ToUpper(string(inspection.OperationKind)), inspection.OperationID, inspection.Phase, inspection.Status)
	fmt.Fprintf(cmd.OutOrStdout(), "Custody: %s; lifecycle: %s; activation: %s\n", inspection.Custody, inspection.LifecycleState, inspection.ActivationState)
	fmt.Fprintf(cmd.OutOrStdout(), "Move: %s:%s -> %s:%s\n", inspection.Source.Root, inspection.Source.RelativePath, inspection.Destination.Root, inspection.Destination.RelativePath)
	fmt.Fprintf(cmd.OutOrStdout(), "Plan digest: %s\n", inspection.PlanDigest)
	for _, finding := range inspection.Findings {
		fmt.Fprintf(cmd.OutOrStdout(), "Finding %s (%s): %s\n", finding.Code, finding.Severity, finding.Summary)
	}
	return nil
}

func renderWorkspaceArchiveTransportError(cmd *cobra.Command, opts *options, correlationID, operation string, err error) error {
	return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "workspace_archive", operation, "Workspace archive request failed.", err))
}
