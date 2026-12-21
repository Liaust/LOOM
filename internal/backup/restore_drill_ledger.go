package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/migrations"
)

const restoredCoreEvidenceMaxBytes = 256 << 10

func readRestoreMigrationInventory(dir string, head int64) ([]migrations.SQLFileIdentity, error) {
	const invalidCode = "backup.restore_core_inventory_unverified"
	const target = "migration_inventory"
	if strings.TrimSpace(dir) == "" {
		return nil, loomerrors.New(invalidCode, "backup", target,
			"Configure the trusted active Core migration directory before running a strict restore.")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, loomerrors.New(invalidCode, "backup", target,
			"The configured active Core migration directory could not be opened.")
	}
	defer root.Close()
	files, err := migrations.ReadSQLInventory(root)
	if err != nil || len(files) == 0 {
		return nil, loomerrors.New(invalidCode, "backup", target,
			"The configured Core migration inventory is empty or invalid. Supply the trusted Core migration files for this recovery.")
	}
	if head != 0 && !slices.ContainsFunc(files, func(file migrations.SQLFileIdentity) bool { return file.Version == head }) {
		return nil, loomerrors.New(invalidCode, "backup", target,
			"The configured Core migration inventory lacks the package schema head. Supply the trusted Core migration files for this recovery.")
	}
	return files, nil
}

func readRestoredCore(ctx context.Context, database string, runner CommandRunner, files []migrations.SQLFileIdentity, head int64) (map[string]any, error) {
	if runner == nil {
		runner = runBoundedRestoreVerification
	}
	query := "BEGIN READ ONLY;\n" + restoredCoreEvidenceSQL() + "\nCOMMIT;\n"
	args := []string{"--no-psqlrc", "--dbname", database, "--set", "ON_ERROR_STOP=1", "--quiet", "--tuples-only", "--no-align"}
	output, err := runner(ctx, "psql", args, strings.NewReader(query))
	if err != nil {
		// Command failures may contain connection details or restored data.
		return nil, loomerrors.Wrap("backup.restore_core_ledger_unreadable", "backup", "migration_ledger",
			"Could not read the restored Core ledger and required table counts.", ctx.Err())
	}
	summary, err := verifyRestoredCore(output, files, head)
	if err != nil {
		// The verifier reports only fixed diagnostics and validated schema heads.
		return nil, loomerrors.New("backup.restore_core_ledger_unverified", "backup", "migration_ledger",
			fmt.Sprintf("Could not verify the restored Core ledger (%s).", err))
	}
	return summary, nil
}

func runBoundedRestoreVerification(ctx context.Context, name string, args []string, stdin io.Reader) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	output, err := io.ReadAll(io.LimitReader(stdout, restoredCoreEvidenceMaxBytes+1))
	if err != nil || len(output) > restoredCoreEvidenceMaxBytes {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("could not read bounded restored Core evidence")
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return output, nil
}

func restoredCoreEvidenceSQL() string {
	return `SELECT json_build_array(
  ARRAY(SELECT json_build_array(id, version_id, is_applied) FROM (` + migrations.RecordedLedgerSQL() + `) AS ledger ORDER BY id DESC),
  (SELECT count(*) FROM nodes.nodes),
  (SELECT count(*) FROM workers.worker_instances),
  (SELECT count(*) FROM workers.worker_runs),
  (SELECT count(*) FROM maintenance.operations)
)::text;`
}

func verifyRestoredCore(output []byte, files []migrations.SQLFileIdentity, expectedHead int64) (map[string]any, error) {
	if len(output) > restoredCoreEvidenceMaxBytes {
		return nil, errors.New("restored Core evidence exceeds the byte limit")
	}
	countFields := [...]string{"nodes", "worker_instances", "worker_runs", "maintenance_operations"}
	var fields []json.RawMessage
	if err := json.Unmarshal(output, &fields); err != nil || len(fields) != 1+len(countFields) {
		return nil, errors.New("restored Core evidence is missing or malformed")
	}
	var ledger [][]json.RawMessage
	if err := json.Unmarshal(fields[0], &ledger); err != nil {
		return nil, errors.New("restored Core migration history is malformed")
	}
	rows := make([]migrations.RecordedLedgerRow, len(ledger))
	for i, values := range ledger {
		var id, version *int64
		var applied *bool
		if len(values) != 3 || json.Unmarshal(values[0], &id) != nil || id == nil ||
			json.Unmarshal(values[1], &version) != nil || version == nil ||
			json.Unmarshal(values[2], &applied) != nil || applied == nil {
			return nil, errors.New("restored Core migration history contains a malformed row")
		}
		rows[i] = migrations.RecordedLedgerRow{ID: *id, Version: *version, Applied: *applied}
	}
	head, err := migrations.VerifiedLedgerHead(files, rows)
	if err != nil {
		return nil, fmt.Errorf("restored Core migration history: %w", err)
	}
	if head != expectedHead {
		return nil, fmt.Errorf("restored Core schema head %d does not match package schema head %d", head, expectedHead)
	}
	// Retain the verified head and table counts only. Ledger rows and command
	// output are transient evidence and are never copied into the result.
	summary := map[string]any{"migration": head}
	for i, name := range countFields {
		var count *int64
		if json.Unmarshal(fields[i+1], &count) != nil || count == nil || *count < 0 {
			return nil, errors.New("restored Core table counts are malformed")
		}
		summary[name] = *count
	}
	if summary["nodes"] == int64(0) || summary["worker_instances"] == int64(0) {
		return nil, errors.New("restored Core is missing nodes or worker instances")
	}
	return summary, nil
}
