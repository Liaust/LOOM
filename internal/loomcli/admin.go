package loomcli

import (
	"errors"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"loom.local/loom/internal/search"
)

func newAdminCommand(opts *options) *cobra.Command {
	admin := &cobra.Command{
		Use: "admin", Short: "Pair devices and maintain a LOOM installation",
		Example: "  loom admin node list\n  loom admin db status --json\n  loom admin device list",
	}
	device := newWorkspaceClientsCommand(opts)
	device.Use = "device"
	device.AddCommand(newWorkspaceDeviceTasksCommand(opts))
	node := newNodeCommand(opts)
	node.Short = "Inspect installed nodes"
	takeCLIChild(node, "inspect", "show <node-ref>", node)
	for _, name := range []string{"credential", "enrollment-token", "enrollment-request"} {
		node.RemoveCommand(cliChild(node, name))
	}

	setup := newSetupCommand(opts)
	for _, name := range []string{"cleanup", "repair", "manifest", "uninstall", "workspace"} {
		setup.RemoveCommand(cliChild(setup, name))
	}
	enroll := newBootstrapSSHCommand(opts)
	enroll.Use = "enroll <target>"
	enrollment := newNodeCommand(opts)
	takeCLIChild(enrollment, "credential", "credential", enroll)
	takeCLIChild(enrollment, "enrollment-token", "token", enroll)
	takeCLIChild(enrollment, "enrollment-request", "request", enroll)
	setup.AddCommand(enroll)

	database := newDatabaseCommand(opts)
	database.Use = "db"
	database.RemoveCommand(cliChild(database, "compact"))

	index := &cobra.Command{Use: "index", Short: "Read index state or address a specific failed item"}
	indexes := newIndexesCommand(opts)
	for _, name := range []string{"status", "failures", "retry"} {
		takeCLIChild(indexes, name, "", index)
	}
	takeCLIChild(cliChild(indexes, "explain"), "object", "explain <object-ref>", index)
	takeCLIChild(cliChild(indexes, "rebuild"), "object", "rebuild <object-ref>", index)

	addAdminIndexSources(index, opts)
	admin.AddCommand(device, node, setup, database, index)
	takeCLIChild(newSecurityCommand(opts), "audit", "", admin)
	return admin
}

func cliChild(parent *cobra.Command, name string) *cobra.Command {
	for _, cmd := range parent.Commands() {
		if cmd.Name() == name {
			return cmd
		}
	}
	panic("missing Loom command: " + parent.CommandPath() + " " + name)
}

// Move a fresh command declaration before flags have been parsed. All argument
// checks, result rendering and calls to the existing owner stay with it.
func takeCLIChild(from *cobra.Command, name, use string, to *cobra.Command) {
	command := cliChild(from, name)
	from.RemoveCommand(command)
	if use != "" {
		command.Use = use
		command.Aliases = nil
	}
	to.AddCommand(command)
}

// The file metadata owner is separate from the legacy text index. Expose read
// status here without importing its scheduling, cancellation or retry controls.
func addAdminIndexSources(index *cobra.Command, opts *options) {
	for _, cmd := range index.Commands() {
		var source string
		cmd.Flags().StringVar(&source, "source", "text", "index source (text)")
		if cmd.Name() != "status" {
			cmd.PreRunE = func(_ *cobra.Command, _ []string) error {
				if source != "text" {
					return &cliUsageError{errors.New("only --source text is supported for this operation")}
				}
				return nil
			}
			continue
		}
		var root, id string
		cmd.Flags().Lookup("source").Usage = "index source: text or files"
		cmd.Flags().StringVar(&root, "root", "box", "files only: select one root")
		cmd.Flags().StringVar(&id, "refresh-id", "", "files only: show one exact refresh")
		cmd.Args = cobra.NoArgs
		textStatus := cmd.RunE
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			switch source {
			case "text":
				if cmd.Flags().Changed("root") || cmd.Flags().Changed("refresh-id") {
					return &cliUsageError{errors.New("--root and --refresh-id require --source files")}
				}
				return textStatus(cmd, args)
			case "files":
				var invalid bool
				cmd.LocalNonPersistentFlags().Visit(func(flag *pflag.Flag) {
					switch flag.Name {
					case "source", "root", "refresh-id":
					default:
						invalid = true
					}
				})
				if invalid {
					return &cliUsageError{errors.New("text index filters require --source text")}
				}
				action := "latest"
				if id != "" {
					action = "status"
				}
				return runFileMetadataCommand(cmd, opts, action, root, "", id, false)
			default:
				return &cliUsageError{errors.New("--source accepts text or files")}
			}
		}
		describeCLIOperation[[]search.IndexStatus](cmd, false, "safe", "transport.unavailable")
	}
	describeCLIOperation[[]search.IndexStatus](cliChild(index, "failures"), false, "safe", "transport.unavailable")
	describeCLIOperation[search.IndexExplainResult](cliChild(index, "explain"), false, "safe", "transport.unavailable")
	describeCLIOperation[search.IndexStatus](cliChild(index, "retry"), true, "check index status before retrying", "transport.unavailable")
	describeCLIOperation[search.IndexResult](cliChild(index, "rebuild"), true, "reuse the idempotency key", "transport.unavailable")
}
