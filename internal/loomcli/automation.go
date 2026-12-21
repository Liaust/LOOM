package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
)

func newSchedulesCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schedules",
		Short: "Inspect Hermes schedules or read LOOM schedule history",
	}

	listFilter := automation.ScheduleFilter{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List historical LOOM schedules",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListSchedules(ctx, correlationID, listFilter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list schedules.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderScheduleList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	listCmd.Flags().IntVar(&listFilter.Limit, "limit", 50, "maximum schedules to return")
	listCmd.Flags().StringVar(&listFilter.Status, "status", "", "filter by status")
	listCmd.Flags().StringVar(&listFilter.AutomationRef, "automation", "", "filter by automation")
	listCmd.Flags().StringVar(&listFilter.ProjectRef, "project", "", "filter by project")
	cmd.AddCommand(listCmd)

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Summarize retained LOOM schedule history",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ScheduleStatus(ctx, correlationID)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not summarize schedules.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderScheduleStatus(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	cmd.AddCommand(statusCmd)
	cmd.AddCommand(newHermesSchedulesCommand(opts))

	return cmd
}

func newScheduleCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schedule",
		Short: "Inspect one historical LOOM schedule",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "inspect <schedule-ref>",
		Short: "Inspect a schedule",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetSchedule(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect schedule.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderScheduleDetail(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	fireFilter := automation.ScheduleFireFilter{}
	firesCmd := &cobra.Command{
		Use:   "fires <schedule-ref>",
		Short: "List fires for one schedule",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			filter := fireFilter
			filter.ScheduleRef = args[0]
			envelope, err := client.ListScheduleFires(ctx, correlationID, filter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list schedule fires.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderScheduleFireList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	firesCmd.Flags().IntVar(&fireFilter.Limit, "limit", 50, "maximum fires to return")
	firesCmd.Flags().StringVar(&fireFilter.Status, "status", "", "filter by fire status")
	cmd.AddCommand(firesCmd)
	return cmd
}

func newAutomationsCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "automations", Short: "List LOOM automations"}
	filter := automation.AutomationFilter{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List automations",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListAutomations(ctx, correlationID, filter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list automations.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderAutomationList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	listCmd.Flags().IntVar(&filter.Limit, "limit", 50, "maximum automations to return")
	listCmd.Flags().StringVar(&filter.Status, "status", "", "filter by status")
	listCmd.Flags().StringVar(&filter.SourceKind, "source-kind", "", "filter by source kind")
	cmd.AddCommand(listCmd)
	return cmd
}

func newAutomationCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "automation", Short: "Inspect one LOOM automation"}
	cmd.AddCommand(&cobra.Command{
		Use:   "inspect <automation-ref>",
		Short: "Inspect an automation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetAutomation(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect automation.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderAutomationDetail(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	return cmd
}

func newIntegrationsCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "integrations", Short: "List direct-event integrations"}

	listFilter := automation.IntegrationFilter{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List integrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListIntegrations(ctx, correlationID, listFilter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list integrations.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderIntegrationList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	listCmd.Flags().IntVar(&listFilter.Limit, "limit", 50, "maximum integrations to return")
	listCmd.Flags().StringVar(&listFilter.Status, "status", "", "filter by status")
	cmd.AddCommand(listCmd)
	return cmd
}

func newIntegrationCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "integration", Short: "Inspect or disable an old integration, or revoke its access"}
	cmd.AddCommand(&cobra.Command{
		Use:   "inspect <integration-ref>",
		Short: "Inspect an integration",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetIntegration(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect integration.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderIntegrationDetail(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	addIntegrationStatusCommand(cmd, opts, "disable")
	addIntegrationStatusCommand(cmd, opts, "revoke")
	cmd.AddCommand(newIntegrationAuthCommand(opts))
	return cmd
}

func addIntegrationStatusCommand(parent *cobra.Command, opts *options, action string) {
	var reason string
	cmd := &cobra.Command{
		Use:   action + " <integration-ref>",
		Short: action + " an integration",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			input := automation.UpdateIntegrationStatusInput{Reason: reason}
			var envelope any
			if action == "revoke" {
				result, err := client.RevokeIntegration(ctx, correlationID, args[0], input)
				if err != nil {
					return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not update integration.", err))
				}
				if opts.jsonOutput {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
				}
				renderIntegrationDetail(cmd, result.Data)
				renderResponseMeta(cmd, opts, result.Meta)
				envelope = result
			} else {
				result, err := client.DisableIntegration(ctx, correlationID, args[0], input)
				if err != nil {
					return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not update integration.", err))
				}
				if opts.jsonOutput {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
				}
				renderIntegrationDetail(cmd, result.Data)
				renderResponseMeta(cmd, opts, result.Meta)
				envelope = result
			}
			_ = envelope
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "reason for the status change")
	parent.AddCommand(cmd)
}

func newIntegrationAuthCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "Manage integration auth profiles"}
	listFilter := automation.IntegrationAuthProfileFilter{}
	listCmd := &cobra.Command{
		Use:   "list <integration-ref>",
		Short: "List integration auth profiles",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			filter := listFilter
			filter.IntegrationRef = args[0]
			envelope, err := client.ListIntegrationAuthProfiles(ctx, correlationID, filter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list integration auth profiles.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderIntegrationAuthProfileList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	listCmd.Flags().IntVar(&listFilter.Limit, "limit", 50, "maximum auth profiles to return")
	listCmd.Flags().StringVar(&listFilter.Status, "status", "", "filter by status")
	cmd.AddCommand(listCmd)

	var revokeReason string
	revokeCmd := &cobra.Command{
		Use:   "revoke <auth-profile-ref>",
		Short: "Revoke an integration auth profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.RevokeIntegrationAuthProfile(ctx, correlationID, args[0], automation.UpdateIntegrationAuthProfileStatusInput{Reason: revokeReason})
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not revoke integration auth profile.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderIntegrationAuthProfile(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	revokeCmd.Flags().StringVar(&revokeReason, "reason", "", "reason for revocation")
	cmd.AddCommand(revokeCmd)
	return cmd
}

func newDirectEventCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "direct-event", Short: "Inspect direct-event history and endpoints"}
	cmd.AddCommand(&cobra.Command{
		Use:   "inspect <direct-event-ref>",
		Short: "Inspect a direct event",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetDirectEvent(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect direct event.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventDetail(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "raw <direct-event-ref>",
		Short: "Show stored direct-event raw payload",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetDirectEventRawPayload(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect direct event raw payload.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventRawPayload(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	cmd.AddCommand(newDirectEventEndpointsCommand(opts))
	cmd.AddCommand(newDirectEventEndpointCommand(opts))
	return cmd
}

func newDirectEventsCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "direct-events", Short: "List direct-event occurrences"}
	filter := automation.DirectEventFilter{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List direct events",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListDirectEvents(ctx, correlationID, filter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list direct events.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	addDirectEventFilterFlags(listCmd, &filter)
	cmd.AddCommand(listCmd)

	failuresFilter := automation.DirectEventFilter{}
	failuresCmd := &cobra.Command{
		Use:   "failures",
		Short: "List failed direct events",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListDirectEventFailures(ctx, correlationID, failuresFilter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list failed direct events.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	addDirectEventFilterFlags(failuresCmd, &failuresFilter)
	cmd.AddCommand(failuresCmd)

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Summarize direct-event automation state",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.DirectEventStatus(ctx, correlationID)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not summarize direct events.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventStatus(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	cmd.AddCommand(statusCmd)
	return cmd
}

func addDirectEventFilterFlags(cmd *cobra.Command, filter *automation.DirectEventFilter) {
	cmd.Flags().IntVar(&filter.Limit, "limit", 50, "maximum direct events to return")
	cmd.Flags().StringVar(&filter.Status, "status", "", "filter by status")
	cmd.Flags().StringVar(&filter.EndpointRef, "endpoint", "", "filter by endpoint")
	cmd.Flags().StringVar(&filter.IntegrationRef, "integration", "", "filter by integration")
	cmd.Flags().StringVar(&filter.AutomationRef, "automation", "", "filter by automation")
	cmd.Flags().StringVar(&filter.ProjectRef, "project", "", "filter by project")
}

func newDirectEventEndpointsCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "endpoints", Short: "List direct-event endpoints"}
	listFilter := automation.DirectEventEndpointFilter{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List direct-event endpoints",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListDirectEventEndpoints(ctx, correlationID, listFilter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list direct event endpoints.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventEndpointList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	listCmd.Flags().IntVar(&listFilter.Limit, "limit", 50, "maximum endpoints to return")
	listCmd.Flags().StringVar(&listFilter.Status, "status", "", "filter by status")
	listCmd.Flags().StringVar(&listFilter.IntegrationRef, "integration", "", "filter by integration")
	listCmd.Flags().StringVar(&listFilter.AutomationRef, "automation", "", "filter by automation")
	listCmd.Flags().StringVar(&listFilter.ProjectRef, "project", "", "filter by project")
	cmd.AddCommand(listCmd)
	return cmd
}

func newDirectEventEndpointCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "endpoint", Short: "Inspect or update one direct-event endpoint"}
	cmd.AddCommand(&cobra.Command{
		Use:   "inspect <endpoint-ref>",
		Short: "Inspect a direct-event endpoint",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetDirectEventEndpoint(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect direct event endpoint.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderDirectEventEndpointDetail(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	addDirectEventEndpointStatusCommand(cmd, opts, "pause")
	addDirectEventEndpointStatusCommand(cmd, opts, "disable")

	previewOpts := struct {
		bodyJSON    string
		headersJSON string
		queryJSON   string
	}{}
	previewCmd := &cobra.Command{
		Use:   "preview <endpoint-ref>",
		Short: "Preview endpoint mapping against sample event data",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			body, err := jsonObjectText(previewOpts.bodyJSON, "body-json")
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("direct_event.preview_invalid", "automation", "body-json", "Preview body JSON is invalid.", err))
			}
			headers, err := jsonObjectText(previewOpts.headersJSON, "headers-json")
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("direct_event.preview_invalid", "automation", "headers-json", "Preview headers JSON is invalid.", err))
			}
			query, err := jsonObjectText(previewOpts.queryJSON, "query-json")
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("direct_event.preview_invalid", "automation", "query-json", "Preview query JSON is invalid.", err))
			}
			envelope, err := client.PreviewDirectEventEndpointMapping(ctx, correlationID, args[0], automation.MappingPreviewInput{
				BodyJSON:    body,
				HeadersJSON: headers,
				QueryJSON:   query,
			})
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not preview direct event endpoint.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderMappingPreview(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	previewCmd.Flags().StringVar(&previewOpts.bodyJSON, "body-json", "{}", "sample body JSON object")
	previewCmd.Flags().StringVar(&previewOpts.headersJSON, "headers-json", "{}", "sample headers JSON object")
	previewCmd.Flags().StringVar(&previewOpts.queryJSON, "query-json", "{}", "sample query JSON object")
	cmd.AddCommand(previewCmd)
	return cmd
}

func addDirectEventEndpointStatusCommand(parent *cobra.Command, opts *options, action string) {
	var reason string
	cmd := &cobra.Command{
		Use:   action + " <endpoint-ref>",
		Short: action + " a direct-event endpoint",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			input := automation.UpdateDirectEventEndpointStatusInput{Reason: reason}
			switch action {
			case "pause":
				envelope, err := client.PauseDirectEventEndpoint(ctx, correlationID, args[0], input)
				if err != nil {
					return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not update direct event endpoint.", err))
				}
				if opts.jsonOutput {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
				}
				renderDirectEventEndpointDetail(cmd, envelope.Data)
				renderResponseMeta(cmd, opts, envelope.Meta)
			default:
				envelope, err := client.DisableDirectEventEndpoint(ctx, correlationID, args[0], input)
				if err != nil {
					return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not update direct event endpoint.", err))
				}
				if opts.jsonOutput {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
				}
				renderDirectEventEndpointDetail(cmd, envelope.Data)
				renderResponseMeta(cmd, opts, envelope.Meta)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "reason for the status change")
	parent.AddCommand(cmd)
}

func newInvocationsCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "invocations", Short: "List automation invocations"}
	filter := automation.InvocationFilter{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List automation invocations",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListInvocations(ctx, correlationID, filter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list invocations.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderInvocationList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	listCmd.Flags().IntVar(&filter.Limit, "limit", 50, "maximum invocations to return")
	listCmd.Flags().StringVar(&filter.Status, "status", "", "filter by status")
	listCmd.Flags().StringVar(&filter.AutomationRef, "automation", "", "filter by automation")
	listCmd.Flags().StringVar(&filter.ProjectRef, "project", "", "filter by project")
	listCmd.Flags().StringVar(&filter.SourceKind, "source-kind", "", "filter by source kind")
	cmd.AddCommand(listCmd)

	failuresFilter := automation.InvocationFilter{}
	failuresCmd := &cobra.Command{
		Use:   "failures",
		Short: "List failed or attention-required automation invocations",
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.ListInvocationFailures(ctx, correlationID, failuresFilter)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list invocation failures.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderInvocationList(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	failuresCmd.Flags().IntVar(&failuresFilter.Limit, "limit", 50, "maximum invocations to return")
	failuresCmd.Flags().StringVar(&failuresFilter.AutomationRef, "automation", "", "filter by automation")
	failuresCmd.Flags().StringVar(&failuresFilter.ProjectRef, "project", "", "filter by project")
	failuresCmd.Flags().StringVar(&failuresFilter.SourceKind, "source-kind", "", "filter by source kind")
	cmd.AddCommand(failuresCmd)
	return cmd
}

func newInvocationCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "invocation", Short: "Inspect one automation invocation"}
	cmd.AddCommand(&cobra.Command{
		Use:   "inspect <invocation-ref>",
		Short: "Inspect an invocation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			correlationID := correlation.Normalize(opts.correlationID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, client, err := commandClient(opts)
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
			}
			envelope, err := client.GetInvocation(ctx, correlationID, args[0])
			if err != nil {
				return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect invocation.", err))
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			renderInvocation(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	})
	return cmd
}

func jsonObjectText(value, name string) (json.RawMessage, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return json.RawMessage(`{}`), nil
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(value), &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("%s must be a JSON object", name)
	}
	raw, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func renderScheduleDetail(cmd *cobra.Command, detail automation.ScheduleDetail) {
	schedule := detail.Schedule
	if detail.DryRun {
		fmt.Fprintln(cmd.OutOrStdout(), "Preview only: no schedule created or activated.")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Schedule: %s (%s)\n", automationDiagnosticText(schedule.ScheduleKey), automationDiagnosticText(schedule.ScheduleID))
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", automationDiagnosticText(schedule.Status))
	fmt.Fprintf(cmd.OutOrStdout(), "Kind: %s %s\nTimezone: %s\n", automationDiagnosticText(schedule.ScheduleKind), automationDiagnosticText(schedule.ScheduleExpr), automationDiagnosticText(schedule.Timezone))
	fmt.Fprintf(cmd.OutOrStdout(), "Automation: %s\n", automationDiagnosticText(detail.Automation.AutomationID))
	var target automation.TargetProfile
	if json.Unmarshal(schedule.TargetProfileJSON, &target) == nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Target: %s\n", automationDiagnosticText(target.CapabilityRef))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Run-as authorization actor: %s\n", automationDiagnosticText(schedule.RunAsActorID))
	fmt.Fprintf(cmd.OutOrStdout(), "Project: %s\nScope: %s\n", automationDiagnosticText(ptrOrDash(schedule.ProjectID)), automationDiagnosticText(ptrOrDash(schedule.ScopeID)))
	if script := scheduleScriptRef(schedule.InputJSON); script != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Script: %s\n", script)
		renderAutomationReadRoute(cmd, "Script detail", "script inspect", script)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Recorded next fire: %s\n", timePtrText(schedule.NextFireAt))
	fmt.Fprintf(cmd.OutOrStdout(), "Last fire: %s (%s)\n", timePtrText(schedule.LastFireAt), automationDiagnosticText(ptrOrDash(schedule.LastScheduleFireID)))
	if !detail.DryRun {
		renderAutomationReadRoute(cmd, "Fires", "schedule fires", schedule.ScheduleID)
		renderAutomationReadRoute(cmd, "Automation detail", "automation inspect", detail.Automation.AutomationID)
	}
}

func automationDiagnosticText(value string) string {
	if !cliEntrySafeText(value, 240) {
		return "[unavailable in human output]"
	}
	if value == "" {
		return "-"
	}
	return value
}

func scheduleScriptRef(input json.RawMessage) string {
	var fields struct {
		ScriptRef string `json:"script_ref"`
	}
	if json.Unmarshal(input, &fields) != nil || strings.TrimSpace(fields.ScriptRef) == "" || !cliEntrySafeText(fields.ScriptRef, 240) {
		return ""
	}
	return fields.ScriptRef
}

func renderAutomationReadRoute(cmd *cobra.Command, label, command, ref string) {
	if ref == "" || ref == "-" || !cliEntrySafeText(ref, 240) {
		return
	}
	// Always quote the exact reference; '--' keeps it a positional argument.
	quoted := "'" + strings.ReplaceAll(ref, "'", "'\\''") + "'"
	if len(quoted) > 400 {
		return
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s: loom %s -- %s\n", label, command, quoted)
}

func renderScheduleList(cmd *cobra.Command, schedules []automation.Schedule) {
	if len(schedules) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No recorded LOOM schedules.")
		return
	}
	for _, schedule := range schedules {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\n", schedule.ScheduleKey, schedule.Status, schedule.ScheduleKind, schedule.ScheduleExpr, timePtrText(schedule.NextFireAt))
	}
}

func renderScheduleStatus(cmd *cobra.Command, status automation.ScheduleStatus) {
	fmt.Fprintln(cmd.OutOrStdout(), "The LOOM scheduler is retired. For current Hermes schedules, use loom schedules hermes.")
	fmt.Fprintf(cmd.OutOrStdout(), "Recorded schedules: active=%d paused=%d disabled=%d completed=%d due=%d\n",
		status.ActiveScheduleCount,
		status.PausedScheduleCount,
		status.DisabledScheduleCount,
		status.CompletedScheduleCount,
		status.DueScheduleCount,
	)
	fmt.Fprintln(cmd.OutOrStdout(), "History scope: retained history excluding archived-project automations; not a recent window.")
	fmt.Fprintf(cmd.OutOrStdout(), "Fires: missed=%d\n", status.MissedFireCount)
	fmt.Fprintf(cmd.OutOrStdout(), "Invocations: pending=%d failed_or_attention=%d\n", status.PendingInvocationCount, status.FailedInvocationCount)
	fmt.Fprintln(cmd.OutOrStdout(), "Attention includes waiting_approval and requires_manual_action, not hard failures.")
	fmt.Fprintf(cmd.OutOrStdout(), "Recorded next fire: %s\n", timePtrText(status.NextFireAt))
	fmt.Fprintf(cmd.OutOrStdout(), "Oldest pending invocation: %s\n", timePtrText(status.OldestPendingInvocationAt))
	fmt.Fprintf(cmd.OutOrStdout(), "Recorded dispatcher: %s\n", status.DispatcherWorkerKey)
}

func renderScheduleFireList(cmd *cobra.Command, fires []automation.ScheduleFire) {
	if len(fires) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No schedule fires.")
		return
	}
	for _, fire := range fires {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", automationDiagnosticText(fire.ScheduleFireID), automationDiagnosticText(fire.Status), fire.ScheduledFor.Format(time.RFC3339), automationDiagnosticText(ptrOrDash(fire.InvocationID)))
		if note := fire.LatenessDescription(); note != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "  Timing: %s\n", note)
		}
		renderAutomationReadRoute(cmd, "  Invocation detail", "invocation inspect", ptrOrDash(fire.InvocationID))
		renderAutomationReadRoute(cmd, "  Job/result detail", "job inspect --summary", ptrOrDash(fire.JobID))
	}
}

func renderAutomationList(cmd *cobra.Command, automations []automation.Automation) {
	if len(automations) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No automations.")
		return
	}
	for _, item := range automations {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", item.AutomationKey, item.Status, item.SourceKind, item.AutomationID)
	}
}

func renderAutomationDetail(cmd *cobra.Command, detail automation.AutomationDetail) {
	item := detail.Automation
	fmt.Fprintf(cmd.OutOrStdout(), "Automation: %s (%s)\n", item.AutomationKey, item.AutomationID)
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", item.Status)
	fmt.Fprintf(cmd.OutOrStdout(), "Source: %s\n", item.SourceKind)
	fmt.Fprintf(cmd.OutOrStdout(), "Schedules: %d\n", len(detail.Schedules))
	fmt.Fprintf(cmd.OutOrStdout(), "Direct event endpoints: %d\n", len(detail.DirectEventEndpoints))
}

func renderIntegrationList(cmd *cobra.Command, integrations []automation.Integration) {
	if len(integrations) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No integrations.")
		return
	}
	for _, integration := range integrations {
		level := "-"
		if integration.MainAuthLevel != nil {
			level = fmt.Sprintf("%d", *integration.MainAuthLevel)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\tlevel=%s\t%s\n", integration.IntegrationKey, integration.Status, level, integration.IntegrationID)
	}
}

func renderIntegrationDetail(cmd *cobra.Command, detail automation.IntegrationDetail) {
	integration := detail.Integration
	fmt.Fprintf(cmd.OutOrStdout(), "Integration: %s (%s)\n", integration.IntegrationKey, integration.IntegrationID)
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", integration.Status)
	fmt.Fprintf(cmd.OutOrStdout(), "Actor: %s\n", integration.ActorID)
	if integration.MainAuthLevel != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Main auth level: %d\n", *integration.MainAuthLevel)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Auth profiles: %d\n", len(detail.AuthProfiles))
	fmt.Fprintf(cmd.OutOrStdout(), "Direct event endpoints: %d\n", len(detail.Endpoints))
}

func renderIntegrationAuthProfileList(cmd *cobra.Command, profiles []automation.IntegrationAuthProfile) {
	if len(profiles) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No integration auth profiles.")
		return
	}
	for _, profile := range profiles {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", profile.AuthProfileID, profile.Status, profile.AuthKind, dashIfEmpty(profile.TokenLastFour))
	}
}

func renderIntegrationAuthProfile(cmd *cobra.Command, profile automation.IntegrationAuthProfile) {
	fmt.Fprintf(cmd.OutOrStdout(), "Auth profile: %s\n", profile.AuthProfileID)
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", profile.Status)
	fmt.Fprintf(cmd.OutOrStdout(), "Kind: %s\n", profile.AuthKind)
	fmt.Fprintf(cmd.OutOrStdout(), "Token ending: %s\n", dashIfEmpty(profile.TokenLastFour))
}

func renderDirectEventEndpointList(cmd *cobra.Command, endpoints []automation.DirectEventEndpoint) {
	if len(endpoints) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No direct event endpoints.")
		return
	}
	for _, endpoint := range endpoints {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", endpoint.EndpointSlug, endpoint.Status, endpoint.EventType, endpoint.EndpointID)
	}
}

func renderDirectEventEndpointDetail(cmd *cobra.Command, detail automation.DirectEventEndpointDetail) {
	endpoint := detail.Endpoint
	fmt.Fprintf(cmd.OutOrStdout(), "Direct event endpoint: %s (%s)\n", endpoint.EndpointSlug, endpoint.EndpointID)
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", endpoint.Status)
	fmt.Fprintf(cmd.OutOrStdout(), "Event type: %s\n", endpoint.EventType)
	fmt.Fprintf(cmd.OutOrStdout(), "Path: %s\n", endpoint.EndpointPath)
	fmt.Fprintf(cmd.OutOrStdout(), "Response: %s\n", endpoint.ResponseMode)
	fmt.Fprintf(cmd.OutOrStdout(), "Integration: %s (%s)\n", detail.Integration.IntegrationKey, endpoint.IntegrationID)
	fmt.Fprintf(cmd.OutOrStdout(), "Automation: %s\n", endpoint.AutomationID)
}

func renderDirectEventList(cmd *cobra.Command, events []automation.DirectEvent) {
	if len(events) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No direct events.")
		return
	}
	for _, event := range events {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", event.DirectEventID, event.Status, event.PayloadHash, ptrOrDash(event.InvocationID))
	}
}

func renderDirectEventDetail(cmd *cobra.Command, detail automation.DirectEventDetail) {
	event := detail.DirectEvent
	fmt.Fprintf(cmd.OutOrStdout(), "Direct event: %s\n", event.DirectEventID)
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", event.Status)
	fmt.Fprintf(cmd.OutOrStdout(), "Endpoint: %s (%s)\n", detail.Endpoint.EndpointSlug, event.EndpointID)
	fmt.Fprintf(cmd.OutOrStdout(), "Integration: %s (%s)\n", detail.Integration.IntegrationKey, event.IntegrationID)
	fmt.Fprintf(cmd.OutOrStdout(), "Automation: %s\n", event.AutomationID)
	fmt.Fprintf(cmd.OutOrStdout(), "Invocation: %s\n", ptrOrDash(event.InvocationID))
	fmt.Fprintf(cmd.OutOrStdout(), "Route: %s\n", ptrOrDash(event.RouteID))
	fmt.Fprintf(cmd.OutOrStdout(), "Capability call: %s\n", ptrOrDash(event.CapabilityCallID))
	fmt.Fprintf(cmd.OutOrStdout(), "Job: %s\n", ptrOrDash(event.JobID))
	fmt.Fprintf(cmd.OutOrStdout(), "Payload hash: %s\n", event.PayloadHash)
	if event.FailureCode != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Failure: %s %s\n", ptrOrDash(event.FailureCode), ptrOrDash(event.FailureMessage))
	}
}

func renderDirectEventRawPayload(cmd *cobra.Command, payload automation.DirectEventRawPayload) {
	fmt.Fprintf(cmd.OutOrStdout(), "Direct event: %s\n", payload.DirectEventID)
	fmt.Fprintf(cmd.OutOrStdout(), "Payload hash: %s\n", payload.PayloadHash)
	fmt.Fprintf(cmd.OutOrStdout(), "Received: %s\n", payload.ReceivedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(cmd.OutOrStdout(), "Headers: %s\n", compactText(string(payload.HeadersJSON), 240))
	fmt.Fprintf(cmd.OutOrStdout(), "Query: %s\n", compactText(string(payload.QueryJSON), 240))
	fmt.Fprintf(cmd.OutOrStdout(), "Body: %s\n", compactText(string(payload.BodyJSON), 240))
}

func renderDirectEventStatus(cmd *cobra.Command, status automation.DirectEventStatus) {
	fmt.Fprintf(cmd.OutOrStdout(), "Endpoints: active=%d paused=%d disabled=%d\n",
		status.ActiveEndpointCount,
		status.PausedEndpointCount,
		status.DisabledEndpointCount,
	)
	fmt.Fprintf(cmd.OutOrStdout(), "Integrations: active=%d\n", status.ActiveIntegrationCount)
	fmt.Fprintln(cmd.OutOrStdout(), "Event history scope: retained history excluding archived-project automations; not a recent window.")
	fmt.Fprintf(cmd.OutOrStdout(), "Events: accepted=%d mapping_pending=%d invocation_created=%d failed=%d\n",
		status.AcceptedCount,
		status.MappingPendingCount,
		status.InvocationCreatedCount,
		status.FailedCount,
	)
	fmt.Fprintf(cmd.OutOrStdout(), "Oldest accepted: %s\n", timePtrText(status.OldestAcceptedAt))
	fmt.Fprintf(cmd.OutOrStdout(), "Oldest mapping pending: %s\n", timePtrText(status.OldestMappingPendingAt))
	fmt.Fprintf(cmd.OutOrStdout(), "Workers: %s %s\n", status.DirectEventIngestWorkerKey, status.DispatcherWorkerKey)
}

func renderMappingPreview(cmd *cobra.Command, result automation.MappingPreviewResult) {
	fmt.Fprintf(cmd.OutOrStdout(), "Endpoint: %s\n", result.Endpoint.EndpointSlug)
	fmt.Fprintf(cmd.OutOrStdout(), "Fields: %d\n", result.FieldCount)
	if len(result.MissingFields) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "Missing: %s\n", strings.Join(result.MissingFields, ", "))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Input: %s\n", compactText(string(result.InputJSON), 240))
}

func renderInvocationList(cmd *cobra.Command, invocations []automation.Invocation) {
	if len(invocations) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No invocations.")
		return
	}
	for _, invocation := range invocations {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", invocation.InvocationID, invocation.Status, invocation.TargetCapability, ptrOrDash(invocation.CapabilityCallID))
	}
}

func renderInvocation(cmd *cobra.Command, invocation automation.Invocation) {
	fmt.Fprintf(cmd.OutOrStdout(), "Invocation: %s\n", automationDiagnosticText(invocation.InvocationID))
	fmt.Fprintf(cmd.OutOrStdout(), "Status: %s\n", automationDiagnosticText(invocation.Status))
	fmt.Fprintf(cmd.OutOrStdout(), "Source: %s %s\n", automationDiagnosticText(invocation.SourceKind), automationDiagnosticText(invocation.SourceOccurrenceRef))
	fmt.Fprintf(cmd.OutOrStdout(), "Target: %s\n", automationDiagnosticText(invocation.TargetCapability))
	fmt.Fprintf(cmd.OutOrStdout(), "Route: %s\n", automationDiagnosticText(ptrOrDash(invocation.RouteID)))
	fmt.Fprintf(cmd.OutOrStdout(), "Capability call: %s\n", automationDiagnosticText(ptrOrDash(invocation.CapabilityCallID)))
	fmt.Fprintf(cmd.OutOrStdout(), "Job: %s\n", automationDiagnosticText(ptrOrDash(invocation.JobID)))
	renderAutomationReadRoute(cmd, "Job/result detail", "job inspect --summary", ptrOrDash(invocation.JobID))
	if invocation.JobID == nil || *invocation.JobID == "" {
		if invocation.CapabilityCallID != nil && *invocation.CapabilityCallID != "" {
			fmt.Fprintln(cmd.OutOrStdout(), "Invocation status describes dispatch.")
		}
	}
}

func timePtrText(value *time.Time) string {
	if value == nil {
		return "-"
	}
	return value.UTC().Format(time.RFC3339)
}
