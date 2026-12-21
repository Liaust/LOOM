package loomcli

import (
	"bytes"
	"io"

	"github.com/spf13/cobra"
)

type cliOwner func(*options) *cobra.Command

func ownerTestRoot(owners ...cliOwner) *cobra.Command {
	opts := &options{}
	return attachOwnerCommands(opts, owners)
}

func attachOwnerCommands(opts *options, owners []cliOwner) *cobra.Command {
	root := newRootCommand(opts)
	for _, constructor := range owners {
		command := constructor(opts)
		for _, existing := range root.Commands() {
			if existing.Name() == command.Name() {
				root.RemoveCommand(existing)
			}
		}
		addCLICompatibility(root, command)
	}
	return root
}

func executeOwnerCommand(cmd *cobra.Command, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func executeOwnerProcess(owners []cliOwner, args []string, out, errOut io.Writer) error {
	opts := &options{}
	return executeCLIEntry(attachOwnerCommands(opts, owners), opts, args, out, errOut)
}
