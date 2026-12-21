package loomcli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/response"
)

func renderCloudRestoreDrillResponse(cmd *cobra.Command, opts *options, envelope response.Envelope[cloudstorage.CloudRestoreDrillResult], selector string, requestedDryRun, showMeta bool) error {
	out := cmd.OutOrStdout()
	result := envelope.Data
	if opts.plainOutput && !opts.jsonOutput {
		fmt.Fprintln(out, result.Status)
		return nil
	}
	proof := cloudstorage.SummarizeRestoreProof(result, selector)
	if !envelope.OK || (requestedDryRun && !result.DryRun) {
		proof = cloudstorage.RestoreProof{Status: cloudstorage.RestoreProofUnknown}
	}
	if opts.jsonOutput {
		envelope.Data.RestoreProof = nil
		if proof.Status == cloudstorage.RestoreProofRestored {
			envelope.Data.RestoreProof = &proof
		}
		return json.NewEncoder(out).Encode(envelope)
	}
	status := result.Status
	switch status {
	case cloudstorage.SnapshotStatusPlanned, cloudstorage.SnapshotStatusSucceeded, cloudstorage.SnapshotStatusFailed, "partial":
	default:
		status = "unknown"
	}
	fmt.Fprintf(out, "Cloud restore drill: %s\n", status)
	switch proof.Status {
	case cloudstorage.RestoreProofRestored:
		fmt.Fprintln(out, "Restored both the archived operational and Provenance database packages.")
		fmt.Fprintf(out, "Direct archive manifest SHA-256: %s\n", proof.DirectManifestSHA256)
	case cloudstorage.RestoreProofDryRun:
		fmt.Fprintln(out, "Historical database restore: dry run.")
		if result.Plan != nil && result.Plan.TargetDatabase != "" {
			fmt.Fprintf(out, "Target database: %q\n", result.Plan.TargetDatabase)
		}
	case cloudstorage.RestoreProofFailed:
		fmt.Fprintln(out, "Historical database restore: failed.")
		if result.StagingDir != "" {
			fmt.Fprintf(out, "Staging: %q\n", result.StagingDir)
		}
	default:
		fmt.Fprintln(out, "Historical database restore: unverified.")
	}
	if showMeta {
		renderResponseMeta(cmd, opts, envelope.Meta)
	}
	return nil
}
