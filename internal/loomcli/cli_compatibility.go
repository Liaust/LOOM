package loomcli

import (
	"strings"

	"github.com/spf13/cobra"
)

func addRetainedCLI(root *cobra.Command, opts *options) {
	// Exact readers in the installed launchers and staged releases. Retain the
	// previous enrollment steps for mixed-version clients that send these words.
	addCLICompatibility(root,
		newStatusCommand(opts),
		retainCLIPaths(newMaintenanceCommand(opts), "status", "object-store status", "object-store scan",
			"retention dry-run", "retention apply"),
		retainCLIPaths(newWorkerCommand(opts), "inspect"),
		retainCLIPaths(newJobsCommand(opts), "list"),
		retainCLIPaths(newSetupCommand(opts), "doctor", "plan", "apply", "status", "repair", "manifest record-enrollment"),
		retainCLIPaths(newNodeCommand(opts), "inspect", "health", "enrollment-token create", "enrollment-request approve"),
		retainCLIPaths(newAgentCommand(opts), "pack validate", "pack skills", "access-sessions", "access-session inspect",
			"tool-call inspect", "work-contexts", "work-context inspect", "worklog list"),
		retainCLIPaths(newBoxCommand(opts), "context", "status"),
	)

	// These paths are used to find or recover retained receipts, or close
	// outstanding access. None admits a new schedule, job or direct-event
	// workflow. Leave source formats and owner-side controls in place.
	addCLICompatibility(root,
		retainCLIPaths(newJobCommand(opts), "inspect", "logs", "events", "outputs", "acknowledge", "archive"),
		retainCLIPaths(newArtifactCommand(opts), "inspect", "read"),
		retainCLIPaths(newDirectEventCommand(opts), "endpoints list", "endpoint inspect", "endpoint pause", "endpoint disable"),
		retainCLIPaths(newIntegrationCommand(opts), "inspect", "auth list", "auth revoke", "disable", "revoke"),
		retainCLIPaths(newGrantCommand(opts), "inspect", "revoke"),
		retainCLIPaths(newApprovalsCommand(opts), "list"),
		retainCLIPaths(newApprovalCommand(opts), "inspect"),
		retainCLIPaths(newLaneCommand(opts), "status", "repair", "acknowledge-pending", "acknowledge-transfer", "archive-transfer"),
		retainCLIPaths(newSyncCommand(opts), "batches", "conflicts", "replicas", "private-backups", "deletion-requests",
			"deletion-request inspect", "deletion-request review", "deletion-request approve", "deletion-request deny", "deletion-request complete"),
		retainCLIPaths(newModuleCommand(opts), "backup inspect", "backup-export", "backups"),
		retainCLIPaths(newObjectCommand(opts), "list", "inspect", "versions"),
		retainCLIPaths(newSecretsCommand(opts), "status", "list", "read"),
		retainCLIPaths(newCloudCommand(opts), "doctor", "snapshot backend doctor", "snapshot restore-drill",
			"snapshot restore-cleanup plan", "snapshot restore-cleanup apply", "snapshot retention status",
			"snapshot retention plan", "snapshot retention apply"),
		retainCLIPaths(newStorageCommand(opts), "inventory", "list", "tree", "inspect", "inspect-path", "status", "doctor",
			"failures", "transfers", "verify", "verify-path", "safe-delete check", "retention status",
			"workspace inspect", "workspace recover", "restore plan", "restore apply", "fetch",
			"cloud-fetch", "cloud-status", "filesystem status", "filesystem verify", "filesystem migrate",
			"fidelity report", "fidelity backfill", "cleanup plan", "cleanup apply",
			"repair catalog", "repair retention", "main-documents status", "main-documents reconcile",
			"main-documents protection", "main-documents retention backfill", "main-documents safe-delete"),
		retainCLIPaths(newWatchedRootsCommand(opts), "status", "findings", "failures", "backups status",
			"backups batches", "backups items"),
		retainCLIPaths(newSupportCommand(opts), "bundle create"),
	)
}

// Trim existing Cobra declarations before registering their parents. A
// prefix selected only for deeper paths becomes a group, even if the old
// command could run or be reached through aliases.
func retainCLIPaths(parent *cobra.Command, paths ...string) *cobra.Command {
	keep := make(map[string][]string)
	runnable := false
	for _, path := range paths {
		name, rest, nested := strings.Cut(path, " ")
		keep[name] = append(keep[name], rest)
		if !nested && name == "" {
			runnable = true
		}
	}
	parent.Aliases = nil
	if !runnable {
		parent.Run, parent.RunE = nil, nil
	}
	for _, child := range parent.Commands() {
		sub, ok := keep[child.Name()]
		if !ok {
			parent.RemoveCommand(child)
			continue
		}
		delete(keep, child.Name())
		retainCLIPaths(child, sub...)
	}
	delete(keep, "")
	if len(keep) != 0 {
		panic("unknown retained command under " + parent.CommandPath())
	}
	return parent
}
