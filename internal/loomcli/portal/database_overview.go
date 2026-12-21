package portal

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"loom.local/loom/internal/maintenance"
)

const (
	databaseOverviewUnavailable = "Core database overview unavailable."
	databaseDetailedReport      = "loom database status"
	databaseRetentionDryRun     = "loom maintenance retention dry-run --json"
)

func loadDatabaseOverview(ctx context.Context, client Client, correlationID string, builder *screenLoadBuilder, source string) *maintenance.DatabaseOverview {
	envelope, err := client.MaintenanceDatabaseOverview(ctx, correlationID)
	if err != nil || !envelope.OK || envelope.Data.Pressure == "" {
		builder.addPartial(source, errors.New(databaseOverviewUnavailable))
		return nil
	}
	return &envelope.Data
}

func renderDatabaseOverview(builder *strings.Builder, overview *maintenance.DatabaseOverview, marker string) {
	if overview == nil {
		renderEmpty(builder, databaseOverviewUnavailable)
		return
	}
	fmt.Fprintf(builder, "  %s selected table pressure=%s  warnings=%d\n", marker, renderStatus(overview.Pressure), len(overview.Warnings))
	renderEmpty(builder, "Partial Core table inventory. Retention details are deferred.")
	if overview.Migration == nil {
		renderEmpty(builder, "Migration check unavailable.")
	} else {
		migration := overview.Migration
		renderMetricLine(builder,
			"migration check "+renderStatus(migration.Status),
			timeOrDash(migration.CheckedAt),
		)
		if migration.CurrentVersion != nil && migration.LatestVersion != nil && migration.Pending != nil {
			renderMetricLine(builder, fmt.Sprintf("current=%d  latest=%d  pending=%d", *migration.CurrentVersion, *migration.LatestVersion, *migration.Pending))
		}
	}
}

func renderDatabaseOverviewTables(builder *strings.Builder, tables []maintenance.DatabaseOverviewTable) {
	if len(tables) == 0 {
		renderEmpty(builder, "Selected Core table sizes unavailable.")
	}
	for _, table := range tables {
		size, rows := "unavailable", "unavailable"
		if table.TotalBytes != nil {
			size = storageFormatBytes(*table.TotalBytes)
		}
		if table.EstimatedRows != nil {
			rows = strconv.FormatInt(*table.EstimatedRows, 10)
		}
		fmt.Fprintf(builder, "  %s  %s  allocated=%s  estimated rows=%s\n", renderStatus(table.Pressure), table.QualifiedName, size, rows)
	}
}
