package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	pc "loom.local/loom/internal/projectcontracts"
)

func addProjectCredentialImportCommand(parent *cobra.Command, opts *options) {
	var input pc.ProjectCredentialImportRequest
	var yes bool
	cmd := &cobra.Command{Use: "import-credential <project-ref> <application>", Short: "Bind an existing protected Google OAuth credential without repeating consent", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		if !yes {
			return fmt.Errorf("--yes confirms the already-authorized protected import; this does not perform OAuth consent")
		}
		input.ProjectRef, input.Resource = args[0], pc.ResourceKey(args[1])
		ctx, cancel := context.WithTimeout(cmd.Context(), 80*time.Second)
		defer cancel()
		cid, client, err := declarationClient(cmd, opts)
		if err != nil {
			return err
		}
		result, err := client.ImportProjectCredential(ctx, cid, input)
		if err != nil {
			return renderDeclarationFailure(cmd, opts, cid, err, nil, args[0])
		}
		if opts.jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(result.Data)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Runtime credential: "+result.Data.Reference)
		return nil
	}}
	cmd.Flags().StringVar(&input.NodeRef, "node", "", "owning node")
	cmd.Flags().StringVar(&input.SourcePath, "source-file", "", "existing private file on the owning node; no secret values enter the request")
	cmd.Flags().StringVar(&input.Account, "account", "", "expected provider account verified inside the protected import")
	cmd.Flags().StringSliceVar(&input.Scopes, "scope", nil, "exact expected OAuth scopes; repeatable")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm task-authorized protected credential import")
	for _, flag := range []string{"source-file", "account", "scope"} {
		_ = cmd.MarkFlagRequired(flag)
	}
	parent.AddCommand(cmd)
}
