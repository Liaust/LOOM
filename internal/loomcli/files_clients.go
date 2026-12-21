package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/response"
)

func newWorkspaceClientsCommand(opts *options) *cobra.Command {
	command := &cobra.Command{Use: "clients", Short: "Manage mobile device invitations and exact root grants"}
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		cc, err := resolveCommandContext(opts)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		result, err := cc.Client.WorkspaceClients(ctx, cc.CorrelationID)
		if err != nil {
			return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
		}
		if opts.jsonOutput {
			return writeDeviceJSON(cmd, result)
		}
		for _, client := range result.Data {
			fmt.Fprintf(cmd.OutOrStdout(), "%s  %s  %s\n", client.ID, client.Status, client.Name)
		}
		return nil
	}}
	var name string
	var tasks bool
	var reads, writes []string
	invite := &cobra.Command{Use: "invite", Short: "Create a ten-minute single-use invitation with explicit device grants", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		grants := []nodes.WorkspaceGrant{}
		seen := map[string]bool{}
		for _, root := range writes {
			grants = append(grants, nodes.WorkspaceGrant{Root: root, Writable: true})
			seen[root] = true
		}
		for _, root := range reads {
			if !seen[root] {
				grants = append(grants, nodes.WorkspaceGrant{Root: root})
				seen[root] = true
			}
		}
		if err := nodes.ValidateWorkspaceAccess(grants, tasks); err != nil {
			return &cliUsageError{err}
		}
		cc, err := resolveCommandContext(opts)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		result, err := cc.Client.WorkspaceClientInvite(ctx, cc.CorrelationID, nodes.WorkspaceInvitationInput{Name: name, Grants: grants, Tasks: tasks})
		if err != nil {
			return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
		}
		if opts.jsonOutput {
			return writeDeviceJSON(cmd, result)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Pairing code (single use; keep private): %s\nExpires: %s\n", result.Data.Code, result.Data.ExpiresAt.Format(time.RFC3339))
		return nil
	}}
	invite.Flags().BoolVar(&tasks, "tasks", false, "grant tasks access")
	invite.Flags().StringVar(&name, "name", "", "device display name")
	invite.Flags().StringArrayVar(&reads, "read-root", nil, "exact read-only root (repeatable)")
	invite.Flags().StringArrayVar(&writes, "write-root", nil, "exact writable Box or Storage root (repeatable)")
	_ = invite.MarkFlagRequired("name")
	var yes bool
	revoke := &cobra.Command{Use: "revoke <client-id>", Short: "Revoke only this device; preserve its notes and history", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if !yes {
			return &cliUsageError{fmt.Errorf("confirm this device revocation with --yes")}
		}
		cc, err := resolveCommandContext(opts)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		result, err := cc.Client.WorkspaceClientRevoke(ctx, cc.CorrelationID, args[0])
		if err != nil {
			return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
		}
		if opts.jsonOutput || cmd.Parent().Name() == "clients" {
			return writeDeviceJSON(cmd, result)
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "Revoked device:", args[0])
		return err
	}}
	revoke.Flags().BoolVar(&yes, "yes", false, "confirm revocation of this exact device")
	describeCLIOperation[[]nodes.WorkspaceClient](list, false, "safe", "transport.unavailable")
	describeCLIOperation[nodes.WorkspaceInvitation](invite, true, "check before issuing another invitation", "transport.unavailable")
	describeCLIOperation[map[string]string](revoke, true, "check the exact device before retrying", "transport.unavailable")
	command.AddCommand(list, invite, revoke)
	return command
}

func newWorkspaceDeviceTasksCommand(opts *options) *cobra.Command {
	var enableTasks, disableTasks bool
	tasksGrant := &cobra.Command{Use: "tasks <client-id>", Short: "Change tasks access for one active pairing", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if enableTasks == disableTasks {
				return &cliUsageError{fmt.Errorf("choose --enable or --disable")}
			}
			cc, err := resolveCommandContext(opts)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()
			out, err := cc.Client.SetWorkspaceClientTasks(ctx, cc.CorrelationID, args[0], enableTasks)
			if err != nil {
				return renderFileCommandError(cmd, opts, cc.CorrelationID, err)
			}
			if opts.jsonOutput {
				return writeDeviceJSON(cmd, out)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Tasks for %s: %t\n", args[0], enableTasks)
			return err
		}}
	tasksGrant.Flags().BoolVar(&enableTasks, "enable", false, "grant tasks access")
	tasksGrant.Flags().BoolVar(&disableTasks, "disable", false, "remove tasks access")
	describeCLIOperation[map[string]any](tasksGrant, true, "safe with the same client and grant", "transport.unavailable")
	return tasksGrant
}

func writeDeviceJSON[T any](cmd *cobra.Command, result response.Envelope[T]) error {
	encoder := json.NewEncoder(cmd.OutOrStdout())
	if cmd.Parent().Name() == "clients" {
		return encoder.Encode(result.Data)
	}
	return encoder.Encode(result)
}
