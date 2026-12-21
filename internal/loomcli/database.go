package loomcli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/correlation"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/response"
)

func newDatabaseCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "database",
		Short: "Inspect LOOM database usage and retention",
	}

	var comparisonPath string
	statusCommand := &cobra.Command{
		Use:   "status",
		Short: "Show estimated database allocation and write counters",
		RunE: func(cmd *cobra.Command, args []string) error {
			status, meta, err := loadDatabaseStatusForCLI(cmd, opts)
			if err != nil {
				return err
			}
			if comparisonPath != "" {
				return renderDatabaseComparison(cmd, opts, comparisonPath, status.Overview, meta)
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					OK   bool                 `json:"ok"`
					Data maintenance.DBStatus `json:"data"`
					Meta any                  `json:"meta"`
				}{OK: true, Data: status, Meta: meta})
			}
			if opts.plainOutput {
				fmt.Fprintln(cmd.OutOrStdout(), status.Status)
				return nil
			}
			renderDatabaseStatus(cmd, status)
			renderResponseMeta(cmd, opts, meta)
			return nil
		},
	}
	statusCommand.Flags().StringVar(&comparisonPath, "compare", "", "compare with a prior database status JSON snapshot")
	cmd.AddCommand(statusCommand)

	cmd.AddCommand(&cobra.Command{
		Use:   "doctor",
		Short: "Show database warnings and retention diagnostics",
		RunE: func(cmd *cobra.Command, args []string) error {
			status, meta, err := loadDatabaseStatusForCLI(cmd, opts)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					OK   bool                 `json:"ok"`
					Data maintenance.DBStatus `json:"data"`
					Meta any                  `json:"meta"`
				}{OK: true, Data: status, Meta: meta})
			}
			if opts.plainOutput {
				if len(status.Warnings) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "ok")
				} else {
					for _, warning := range status.Warnings {
						fmt.Fprintln(cmd.OutOrStdout(), warning)
					}
				}
				return nil
			}
			renderDatabaseDoctor(cmd, status)
			renderResponseMeta(cmd, opts, meta)
			return nil
		},
	})

	var compactInput maintenance.DatabaseCompactInput
	var compactOutPath string
	var compactPlanPath string
	compactInput.DryRun = true
	compactCmd := &cobra.Command{
		Use:   "compact",
		Short: "Review the database retention report",
		RunE: func(cmd *cobra.Command, args []string) error {
			if compactPlanPath != "" {
				raw, err := readDatabaseCompactPlanFile(compactPlanPath)
				if err != nil {
					return renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
				}
				compactInput.Plan = raw
				if !cmd.Flags().Changed("recent-success-days") {
					compactInput.RecentSuccessDays = 0
				}
				if compactInput.Confirm && !cmd.Flags().Changed("dry-run") {
					compactInput.DryRun = false
				}
			}
			commandCtx, err := resolveCommandContext(opts)
			if err != nil {
				return renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			envelope, err := commandCtx.Client.CompactMaintenanceDatabase(ctx, commandCtx.CorrelationID, compactInput)
			if err != nil {
				return renderError(cmd, opts, commandCtx.CorrelationID, loomerrors.Wrap("transport.unavailable", "runtime", commandCtx.Config.SocketPath, "Could not check the database retention report.", err))
			}
			if compactOutPath != "" {
				if err := writeDatabaseCompactPlanFile(compactOutPath, envelope.Data); err != nil {
					return renderError(cmd, opts, commandCtx.CorrelationID, err)
				}
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
			}
			if opts.plainOutput {
				fmt.Fprintln(cmd.OutOrStdout(), envelope.Data.Status)
				return nil
			}
			renderDatabaseCompact(cmd, envelope.Data)
			renderResponseMeta(cmd, opts, envelope.Meta)
			return nil
		},
	}
	compactCmd.Flags().BoolVar(&compactInput.DryRun, "dry-run", true, "plan compaction without writing rollups or deleting rows")
	compactCmd.Flags().BoolVar(&compactInput.Confirm, "confirm", false, "verify the saved retention plan without modifying history")
	compactCmd.Flags().IntVar(&compactInput.RecentSuccessDays, "recent-success-days", 14, "preserve detailed routine successes for this many recent days")
	compactCmd.Flags().StringVar(&compactOutPath, "out", "", "write the reviewed compaction plan JSON to this path")
	compactCmd.Flags().StringVar(&compactPlanPath, "plan", "", "read a saved retention plan JSON to verify with --confirm")
	compactCmd.Flags().StringVar(&compactInput.PlanHash, "plan-hash", "", "expected reviewed plan hash")
	compactCmd.Flags().Int64Var(&compactInput.MaxRowsPerBatch, "max-rows-per-batch", 0, "per-table batch limit bound to this read-only plan")
	compactCmd.Flags().Int64Var(&compactInput.MaxTotalRows, "max-total-rows", 0, "total row limit bound to this read-only plan")
	compactCmd.Flags().StringVar(&compactInput.Reason, "reason", "", "optional reason for this read-only verification")
	cmd.AddCommand(compactCmd)

	return cmd
}

func loadDatabaseStatusForCLI(cmd *cobra.Command, opts *options) (maintenance.DBStatus, response.Meta, error) {
	commandCtx, err := resolveCommandContext(opts)
	if err != nil {
		return maintenance.DBStatus{}, response.Meta{}, renderError(cmd, opts, correlation.Normalize(opts.correlationID), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	envelope, err := commandCtx.Client.MaintenanceDBStatus(ctx, commandCtx.CorrelationID)
	if err != nil {
		return maintenance.DBStatus{}, response.Meta{}, renderError(cmd, opts, commandCtx.CorrelationID, loomerrors.Wrap("transport.unavailable", "runtime", commandCtx.Config.SocketPath, "Could not read database status.", err))
	}
	return envelope.Data, envelope.Meta, nil
}

func renderDatabaseStatus(cmd *cobra.Command, status maintenance.DBStatus) {
	renderMaintenanceDBStatus(cmd, status)
	if status.Overview != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "\nPostgreSQL allocation and cumulative row counters at %s\n", status.Overview.ObservedAt.Format(time.RFC3339))
		if reset := status.Overview.StatsResetAt; reset != nil {
			fmt.Fprintf(cmd.OutOrStdout(), "Database statistics reset at %s\n", reset.UTC().Format(time.RFC3339))
		}
		writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(writer, "TABLE\tHEAP\tINDEXES\tTOAST\tTOTAL\tEST. ROWS\tI/U/D\tLAST ANALYZE\tROLE")
		for _, table := range status.Overview.Tables {
			rows, churn, analyzed := "unknown", "unknown", "unknown"
			if table.EstimatedRows != nil {
				rows = fmt.Sprint(*table.EstimatedRows)
			}
			if table.Churn != nil {
				churn = fmt.Sprintf("%d/%d/%d", table.Churn.Inserted, table.Churn.Updated, table.Churn.Deleted)
			}
			if table.LastAnalyzedAt != nil {
				analyzed = table.LastAnalyzedAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", table.QualifiedName,
				formatOptionalDatabaseBytes(table.HeapBytes), formatOptionalDatabaseBytes(table.IndexBytes),
				formatOptionalDatabaseBytes(table.ToastBytes), formatOptionalDatabaseBytes(table.TotalBytes),
				rows, churn, analyzed, table.RetentionRole)
		}
		writer.Flush()
	} else if len(status.Tables) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "\nTables:")
		writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(writer, "TABLE\tROWS\tSIZE\tPRESSURE\tRETENTION")
		for _, table := range status.Tables {
			fmt.Fprintf(writer, "%s\t%d\t%s\t%s\t%s\n", table.QualifiedName, table.Rows, databaseHumanBytes(table.TotalBytes), table.Pressure, table.RetentionRole)
		}
		writer.Flush()
	}
	if len(status.Retention.Candidates) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "\nRetention candidates:")
		writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(writer, "TABLE\tCANDIDATES")
		for table, count := range status.Retention.Candidates {
			fmt.Fprintf(writer, "%s\t%d\n", table, count)
		}
		writer.Flush()
	}
	if len(status.Rollups) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "\nRecent rollups:")
		renderDatabaseRollups(cmd, status.Rollups, 8)
	}
}

type databaseSnapshotComparison struct {
	From    time.Time             `json:"from"`
	Until   time.Time             `json:"until"`
	Seconds float64               `json:"seconds"`
	Tables  []databaseTableChange `json:"tables"`
}

type databaseTableChange struct {
	Name                  string                          `json:"table"`
	AllocationBytes       *int64                          `json:"allocation_bytes_change"`
	AllocationBytesPerDay *float64                        `json:"allocation_bytes_per_day"`
	Churn                 *maintenance.DatabaseTableChurn `json:"row_counter_change"`
}

func compareDatabaseSnapshots(prior, current *maintenance.DatabaseOverview) (databaseSnapshotComparison, error) {
	if prior == nil || current == nil || prior.DatabaseKey == "" || prior.DatabaseKey != current.DatabaseKey {
		return databaseSnapshotComparison{}, fmt.Errorf("comparison requires two catalog snapshots from the same database and PostgreSQL uptime")
	}
	if prior.ObservedAt.IsZero() || !current.ObservedAt.After(prior.ObservedAt) {
		return databaseSnapshotComparison{}, fmt.Errorf("comparison snapshot must predate the current snapshot")
	}
	comparison := databaseSnapshotComparison{From: prior.ObservedAt, Until: current.ObservedAt,
		Seconds: current.ObservedAt.Sub(prior.ObservedAt).Seconds()}
	before := make(map[string]maintenance.DatabaseOverviewTable, len(prior.Tables))
	for _, table := range prior.Tables {
		before[table.QualifiedName] = table
	}
	sameReset := prior.StatsResetAt == nil && current.StatsResetAt == nil ||
		prior.StatsResetAt != nil && current.StatsResetAt != nil && prior.StatsResetAt.Equal(*current.StatsResetAt)
	for _, table := range current.Tables {
		older := before[table.QualifiedName]
		change := databaseTableChange{Name: table.QualifiedName}
		if table.RelationOID != nil && older.RelationOID != nil && *table.RelationOID == *older.RelationOID {
			if table.TotalBytes != nil && older.TotalBytes != nil {
				delta := *table.TotalBytes - *older.TotalBytes
				perDay := float64(delta) * 86400 / comparison.Seconds
				change.AllocationBytes, change.AllocationBytesPerDay = &delta, &perDay
			}
			a, b := older.Churn, table.Churn
			if sameReset && a != nil && b != nil && b.Inserted >= a.Inserted && b.Updated >= a.Updated && b.Deleted >= a.Deleted {
				change.Churn = &maintenance.DatabaseTableChurn{Inserted: b.Inserted - a.Inserted, Updated: b.Updated - a.Updated, Deleted: b.Deleted - a.Deleted}
			}
		}
		comparison.Tables = append(comparison.Tables, change)
	}
	return comparison, nil
}

func renderDatabaseComparison(cmd *cobra.Command, opts *options, path string, current *maintenance.DatabaseOverview, meta response.Meta) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var prior response.Envelope[maintenance.DBStatus]
	if err := json.NewDecoder(file).Decode(&prior); err != nil {
		return fmt.Errorf("read database status snapshot: %w", err)
	}
	comparison, err := compareDatabaseSnapshots(prior.Data.Overview, current)
	if err != nil {
		return err
	}
	if opts.jsonOutput {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(response.Envelope[databaseSnapshotComparison]{OK: true, Data: comparison, Meta: meta})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "PostgreSQL change over %.0f seconds\n", comparison.Seconds)
	writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "TABLE\tALLOCATION CHANGE (B)\tRATE (B/DAY)\tROW CHANGE (I/U/D)")
	for _, table := range comparison.Tables {
		allocation, rate, churn := "unknown", "unknown", "unknown"
		if table.AllocationBytes != nil {
			allocation, rate = fmt.Sprint(*table.AllocationBytes), fmt.Sprintf("%.0f", *table.AllocationBytesPerDay)
		}
		if table.Churn != nil {
			churn = fmt.Sprintf("%d/%d/%d", table.Churn.Inserted, table.Churn.Updated, table.Churn.Deleted)
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n", table.Name, allocation, rate, churn)
	}
	writer.Flush()
	fmt.Fprintln(cmd.OutOrStdout(), "Row counters are asynchronous. A per-table reset may go undetected if the new counters exceed the previous values.")
	return nil
}

func formatOptionalDatabaseBytes(size *int64) string {
	if size == nil {
		return "unknown"
	}
	return databaseHumanBytes(*size)
}

func renderDatabaseDoctor(cmd *cobra.Command, status maintenance.DBStatus) {
	fmt.Fprintf(cmd.OutOrStdout(), "Database: %s migration=%s pending=%d\n", status.Status, status.MigrationStatus, status.Pending)
	if len(status.Warnings) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "Warnings: none")
	} else {
		fmt.Fprintln(cmd.OutOrStdout(), "Warnings:")
		for _, warning := range status.Warnings {
			fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", warning)
		}
	}
	fmt.Fprintln(cmd.OutOrStdout(), "\nCompaction:")
	fmt.Fprintf(cmd.OutOrStdout(), "  cutoff: %s\n", status.Retention.CutoffAt.UTC().Format(time.RFC3339))
	fmt.Fprintln(cmd.OutOrStdout(), "  diagnostic: loom maintenance retention dry-run --json")
}

func renderDatabaseCompact(cmd *cobra.Command, result maintenance.DatabaseCompactResult) {
	fmt.Fprintf(cmd.OutOrStdout(), "Database compaction: %s dry_run=%t cutoff=%s\n", result.Status, result.DryRun, result.CutoffAt.UTC().Format(time.RFC3339))
	if result.PlanHash != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Plan: %s %s\n", result.PlanID, result.PlanHash)
	}
	if result.PlanVersion != "" {
		renderDatabaseRetentionReport(cmd, result)
		return
	}
	if result.MaxRowsPerBatch > 0 || result.MaxTotalRows > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "Limits: batch=%d total=%d\n", result.MaxRowsPerBatch, result.MaxTotalRows)
	}
	if len(result.Candidates) > 0 {
		writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(writer, "TABLE\tCANDIDATES\tDELETED")
		for table, count := range result.Candidates {
			fmt.Fprintf(writer, "%s\t%d\t%d\n", table, count, result.Deleted[table])
		}
		writer.Flush()
	}
	if len(result.Rollups) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "\nRollups:")
		renderDatabaseRollups(cmd, result.Rollups, 12)
	}
	if len(result.Plans) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "\nRetention plan:")
		writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(writer, "TABLE\tCLASS\tCANDIDATES\tEST_BYTES\tKEEP_RULE")
		for _, plan := range result.Plans {
			fmt.Fprintf(writer, "%s\t%s\t%d\t%s\t%s\n",
				plan.Table,
				plan.CandidateClass,
				plan.CandidateRows,
				databaseHumanBytes(plan.EstimatedBytes),
				plan.KeepRule,
			)
		}
		writer.Flush()
	}
	if result.EvidenceOperationID != "" || result.EvidenceStatus != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Evidence: %s %s\n", result.EvidenceStatus, result.EvidenceOperationID)
	}
	if result.PhysicalStorageNote != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Note: %s\n", result.PhysicalStorageNote)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(cmd.OutOrStdout(), "Warning: %s\n", warning)
	}
}

func renderDatabaseRetentionReport(cmd *cobra.Command, result maintenance.DatabaseCompactResult) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Mutates database: %t\n", result.MutatesDatabase)
	writer := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "TABLE\tEXAMINED\tMATCHES\tCOVERAGE\tEST. ALLOCATED SHARE\tSIGNAL")
	for _, probe := range result.Probes {
		fmt.Fprintf(writer, "%s\t%d\t%d\t%s\t%s\t%s\n", probe.Table, probe.ExaminedRows, probe.MatchingRows,
			probe.Coverage, formatOptionalDatabaseBytes(probe.AllocatedShareBytes), probe.Signal)
	}
	writer.Flush()
	fmt.Fprintln(out, "Truncated match counts are lower bounds. Allocated share is a proportional estimate for matches in the examined window.")
	fmt.Fprintf(out, "Estimated reusable allocation from this plan: %s\n", databaseHumanBytes(result.EstimatedReusableBytes))
	fmt.Fprintf(out, "Catalog references and triggers recorded in JSON: %d\n", len(result.References))
	for _, entry := range result.AuditCriticalExclusions {
		fmt.Fprintf(out, "Protected %s (%s)\n", entry.Table, entry.Reason)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(out, warning)
	}
	fmt.Fprintln(out, result.Recommendation)
	fmt.Fprintln(out, result.PhysicalStorageNote)
}

func renderDatabaseRollups(cmd *cobra.Command, rollups []maintenance.DatabaseRollup, limit int) {
	if limit <= 0 || limit > len(rollups) {
		limit = len(rollups)
	}
	writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "DAY\tKIND\tKEY\tTOTAL\tSUCCESS\tFAILURE\tDURATION")
	for _, rollup := range rollups[:limit] {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%d\t%d\t%dms\n",
			rollup.RollupDay.UTC().Format("2006-01-02"),
			rollup.RollupKind,
			rollup.RollupKey,
			rollup.TotalCount,
			rollup.SuccessCount,
			rollup.FailureCount,
			rollup.TotalDurationMS,
		)
	}
	writer.Flush()
	if len(rollups) > limit {
		fmt.Fprintf(cmd.OutOrStdout(), "%d more rollup(s) hidden.\n", len(rollups)-limit)
	}
}

func databaseHumanBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func readDatabaseCompactPlanFile(path string) (json.RawMessage, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read database compaction plan %s: %w", path, err)
	}
	return json.RawMessage(raw), nil
}

func writeDatabaseCompactPlanFile(path string, result maintenance.DatabaseCompactResult) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create database compaction plan directory %s: %w", dir, err)
		}
	}
	raw, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode database compaction plan: %w", err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("write database compaction plan %s: %w", path, err)
	}
	return nil
}
