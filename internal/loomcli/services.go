package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/serviceregistry"
)

func newServicesCommand(opts *options) *cobra.Command {
	filter := serviceregistry.ServiceFilter{Limit: 50}
	cmd := &cobra.Command{Use: "services", Short: "List retained service observations"}
	list := &cobra.Command{Use: "list", Short: "List service providers with separate registry and process states", RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cfg, client, err := commandClient(opts)
		correlationID := correlation.Normalize(opts.correlationID)
		if err != nil {
			return renderError(cmd, opts, correlationID, loomerrors.Wrap("config.invalid", "runtime", "config", "Configuration is invalid.", err))
		}
		envelope, err := client.ListServices(ctx, correlationID, filter)
		if err != nil {
			return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not list services.", err))
		}
		if opts.jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
		}
		renderServiceList(cmd, envelope.Data, time.Now())
		renderResponseMeta(cmd, opts, envelope.Meta)
		return nil
	}}
	list.Flags().IntVar(&filter.Limit, "limit", 50, "maximum services to return")
	list.Flags().StringVar(&filter.NodeRef, "node", "", "filter by node")
	list.Flags().StringVar(&filter.ProjectRef, "project", "", "filter by project")
	list.Flags().StringVar(&filter.ScopeRef, "scope", "", "filter by scope")
	list.Flags().StringVar((*string)(&filter.RegistryState), "status", "", "filter by registry state")
	list.Flags().StringVar(&filter.Health, "health", "", "filter by health")
	cmd.AddCommand(list)
	return cmd
}

func newServiceCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "service", Short: "Read retained service observations"}
	cmd.AddCommand(&cobra.Command{
		Use: "inspect <ref>", Aliases: []string{"status"}, Short: "Read the last recorded service observation and native owner",
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error { return runServiceInspect(cmd, opts, args[0]) },
	})
	return cmd
}

func runServiceInspect(cmd *cobra.Command, opts *options, ref string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cfg, client, err := commandClient(opts)
	correlationID := correlation.Normalize(opts.correlationID)
	if err != nil {
		return renderError(cmd, opts, correlationID, err)
	}
	envelope, err := client.GetService(ctx, correlationID, ref)
	if err != nil {
		return renderError(cmd, opts, correlationID, loomerrors.Wrap("transport.unavailable", "runtime", cfg.SocketPath, "Could not inspect service.", err))
	}
	if opts.jsonOutput {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
	}
	renderServiceInspection(cmd, envelope.Data, time.Now())
	renderResponseMeta(cmd, opts, envelope.Meta)
	return nil
}

func renderServiceList(cmd *cobra.Command, items []serviceregistry.ServiceListItem, now time.Time) {
	writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "ADDRESS\tREGISTRY\tLAST PROCESS\tLAST PROCESS HEALTH\tPROVISIONING\tNODE\tPROCESS OBSERVED AT\tFRESHNESS")
	for _, item := range items {
		observedAt, freshness := serviceObservationDisplay(item.LastObservedAt, now)
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", item.ProviderAddress, item.RegistryState, item.ProcessState, item.HealthStatus, item.Provisioning, item.NodeID, observedAt, freshness)
	}
	_ = writer.Flush()
}

func renderServiceInspection(cmd *cobra.Command, item serviceregistry.ServiceInspection, now time.Time) {
	out := cmd.OutOrStdout()
	observedAt, freshness := serviceObservationDisplay(item.LastObservedAt, now)
	fmt.Fprintf(out, "Service: %s\nProvider: %s\nRegistry state: %s\n", item.DisplayName, item.ProviderAddress, item.RegistryState)
	fmt.Fprintf(out, "Observed process state: %s\nLast observed process health: %s\nLast observed process availability: %s\n", item.ProcessState, item.HealthStatus, item.AvailabilityStatus)
	fmt.Fprintf(out, "Provisioning authority: %s\nManager: %s\nUnit: %s\n", item.Provisioning, item.RuntimeProfile.Manager, item.RuntimeProfile.Unit)
	fmt.Fprintf(out, "Last observation: %s\nObservation freshness: %s\n", observedAt, freshness)
	fmt.Fprintf(out, "Historical operations: %s\n", joinServiceOperations(item.RuntimeProfile.Operations))
}

func serviceObservationDisplay(observedAt *time.Time, now time.Time) (string, serviceregistry.ObservationFreshness) {
	freshness := serviceregistry.AssessObservationFreshness(observedAt, now)
	if freshness == serviceregistry.ObservationMissing {
		return "-", freshness
	}
	return timePtrOrDash(observedAt), freshness
}

func joinServiceOperations(values []serviceregistry.Operation) string {
	parts := make([]string, len(values))
	for index, value := range values {
		parts[index] = string(value)
	}
	return strings.Join(parts, ",")
}
