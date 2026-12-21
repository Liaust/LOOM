package update

import (
	"strings"
	"testing"
)

func TestRenderHistoryGroupsOnlyExactBackupPairs(t *testing.T) {
	var out strings.Builder
	RenderHistory(&out, []UpdateManifest{
		{UpdateID: "one", BackupRef: "private-a", BackupPath: "/private-a"},
		{UpdateID: "two", BackupRef: "private-b", BackupPath: "/private-a"},
		{UpdateID: "three", BackupRef: "private-a", BackupPath: "/private-a"},
		{UpdateID: "four", BackupRef: "private-b", BackupPath: "/private-b"},
		{UpdateID: "five", BackupRef: "private-a"},
		{UpdateID: "six", BackupPath: "/private-a"},
		{UpdateID: "seven", BackupRef: " ", BackupPath: "/private-a"},
	})
	rows := strings.Split(out.String(), "\n")
	if len(rows) < 9 || strings.Contains(out.String(), "private-") {
		t.Fatal("expected seven rows and no private reference or path")
	}
	for i, label := range []string{"B1", "B2", "B1", "B3", "-", "-", "-"} {
		if !strings.HasSuffix(strings.TrimSpace(rows[i+1]), " "+label) {
			t.Errorf("row %d: want %q; got %q", i+1, label, rows[i+1])
		}
	}
}

func TestRenderBackupVerificationDistinguishesCapture(t *testing.T) {
	var out strings.Builder
	renderChanges(&out, []UpdateChange{
		{Step: "backup", Status: "verified", Path: "/private"},
		{Step: "backup", Status: "skipped", Message: "drill"},
		{Step: "switch_release", Status: "changed", Path: "/release"},
	})
	if !strings.Contains(out.String(), "Existing package checked") ||
		strings.Contains(out.String(), "/private") ||
		!strings.Contains(out.String(), "drill") || !strings.Contains(out.String(), "/release") {
		t.Fatalf("unexpected verification summary: %s", out.String())
	}
}

func TestRenderHistorySeparatesVerificationFromSwitch(t *testing.T) {
	measured := UpdateManifest{UpdateID: "one", Metadata: map[string]any{
		"backup_verification_elapsed": "9.25231s",
		"nixos_rebuild_elapsed":       "129.72s",
	}}
	legacy := UpdateManifest{UpdateID: "older"}
	bad := UpdateManifest{UpdateID: "bad", Metadata: map[string]any{
		"backup_verification_elapsed": "/private-value",
		"nixos_rebuild_elapsed":       "-1s",
	}}
	var out strings.Builder
	RenderHistory(&out, []UpdateManifest{measured, legacy, bad})
	rows := strings.Split(out.String(), "\n")
	if len(rows) < 4 || !strings.Contains(rows[0], "VERIFY") || !strings.Contains(rows[0], "NIX SWITCH") ||
		!strings.Contains(rows[1], "9.252s") || !strings.Contains(rows[1], "2m9.72s") {
		t.Fatalf("missing or mislabelled timings: %s", out.String())
	}
	for _, row := range []UpdateManifest{legacy, bad} {
		if verify, rebuild := updateTimings(row); verify != "-" || rebuild != "-" {
			t.Fatal("inferred elapsed time without a measurement")
		}
	}
	out.Reset()
	renderUpdateTimings(&out, measured)
	if out.String() != "Backup verification: 9.252s | NixOS switch: 2m9.72s\n" {
		t.Fatal(out.String())
	}
}
