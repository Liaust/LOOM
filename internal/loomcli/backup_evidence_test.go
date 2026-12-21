package loomcli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/response"
)

func TestRecoveryEvidenceSummaryCoverageOutputModes(t *testing.T) {
	captured := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	observed := captured.AddDate(0, 0, 43)
	generated := observed.Add(time.Hour)
	const privatePath = "/synthetic/private-root"
	const privateLabel = "synthetic private label"
	const privateDetail = "synthetic entry detail"
	digest := strings.Repeat("a", 64)
	report := backupcoverage.Report{
		SchemaVersion: backupcoverage.SchemaVersion, Mode: backupcoverage.ModeMainBacked,
		Status: backupcoverage.OverallCritical, ObservedAt: observed, GeneratedAt: generated,
		Entries: []backupcoverage.Entry{
			{
				BoxID: "box_beta", BoxKey: "beta", Status: backupcoverage.StatusMissing, Critical: true,
				Key: "box-box_beta-source", Path: privatePath, Label: privateLabel, Message: privateDetail,
			},
			{
				BoxID: "box_alpha", BoxKey: "alpha", Status: backupcoverage.StatusCovered,
				Key: "box-box_alpha-source-cloud", Category: "recovery_package",
				Evidence: backupcoverage.Evidence{EvidenceBasis: "authenticated_package_validation", EvidenceRef: digest, EvidenceCapturedAt: &captured},
			},
			{
				Status:   backupcoverage.StatusCovered,
				Evidence: backupcoverage.Evidence{EvidenceBasis: "source_inventory"},
			},
			{
				BoxID: "box_beta", BoxKey: "beta", Status: backupcoverage.StatusRequiresDecision, Critical: true,
			},
		},
		CriticalMissing: []string{"box-box_beta-source"},
	}
	envelope := response.Success("corr_test", report)
	socket, stop := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/backup/coverage" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		response.WriteJSON(w, http.StatusOK, envelope)
	})
	defer stop()

	stdout, stderr, err := executeRootCommand("--socket", socket, "backup", "coverage")
	if err != nil {
		t.Fatalf("human coverage failed: %v, stderr = %q", err, stderr)
	}
	header, details, ok := strings.Cut(stdout, "STATUS")
	if !ok || !strings.Contains(details, privatePath) || !strings.Contains(details, privateLabel) ||
		!strings.Contains(details, privateDetail) || !strings.Contains(details, "Critical missing: box-box_beta-source") {
		t.Fatalf("coverage details missing from %s", stdout)
	}
	for _, value := range []string{privatePath, privateLabel, privateDetail, digest} {
		if strings.Contains(header, value) {
			t.Fatalf("coverage summary contains a per-entry detail %q", value)
		}
	}
	for _, want := range []string{
		"Report generated: " + generated.Format(time.RFC3339),
		"Observed: " + observed.Format(time.RFC3339),
		"Recovery evidence by Box (counts are coverage entries)",
		"Box alpha (box_alpha) — 1 dated inclusion (latest capture 2026-08-30T12:00:00Z), 0 critical missing",
		"Box beta (box_beta) — 0 dated inclusion, 1 critical missing, 0 source only, 0 unknown or contradictory, 1 critical requiring decision",
		"Unscoped entries — 0 dated inclusion, 0 critical missing, 1 source only",
		"Readback, client-consistent recovery and tested restore are unverified by this report.",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("coverage summary missing %q in %s", want, header)
		}
	}

	wire, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct{ flag, want string }{
		{"--json", string(wire) + "\n"},
		{"--plain", report.Status + "\n"},
	} {
		t.Run(mode.flag, func(t *testing.T) {
			stdout, stderr, err := executeRootCommand("--socket", socket, mode.flag, "backup", "coverage")
			if err != nil || stdout != mode.want {
				t.Fatalf("coverage output = %q, want %q (err %v, stderr %q)", stdout, mode.want, err, stderr)
			}
		})
	}
}
