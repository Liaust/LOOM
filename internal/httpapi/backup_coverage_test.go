package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/response"
)

func TestBackupCoverageEndpointUsesDaemonRuntimeConfig(t *testing.T) {
	dataDir := t.TempDir()
	for _, dir := range []string{
		"object-store",
		"private-backups",
		"main-documents",
		"storage-retention",
		filepath.Join("storage-archive", "objects"),
		filepath.Join("storage-archive", "manifests"),
		"loom-notes",
	} {
		if err := os.MkdirAll(filepath.Join(dataDir, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	server := NewServer(Services{
		RuntimeConfig: config.Config{
			DataDir:       dataDir,
			ObjectStore:   filepath.Join(dataDir, "object-store"),
			MainDocuments: filepath.Join(dataDir, "main-documents"),
			StorageExport: filepath.Join(dataDir, "storage-views", "main-export"),
			BoxPath:       filepath.Join(dataDir, "box"),
		},
	}, nil).Handler()

	req := httptest.NewRequest(http.MethodGet, "/v1/backup/coverage", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var envelope response.Envelope[backupcoverage.Report]
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	if envelope.Data.Mode != backupcoverage.ModeMainBacked {
		t.Fatalf("mode = %q, want %q", envelope.Data.Mode, backupcoverage.ModeMainBacked)
	}
	if envelope.Data.BackupRoot != filepath.Join(dataDir, "backups", "main") {
		t.Fatalf("backup root = %q", envelope.Data.BackupRoot)
	}
}

func TestBackupProtectionRespectsTheRequestedBox(t *testing.T) {
	s, personal, company := scaffoldBoxHTTPFixture(t)
	base := filepath.Dir(personal)
	storage := filepath.Join(base, "storage")
	if err := os.MkdirAll(filepath.Join(storage, "Boxes", "company"), 0700); err != nil {
		t.Fatal(err)
	}
	catalogPath := filepath.Join(base, "boxes.json")
	raw, err := json.Marshal(boxregistry.Document{SchemaVersion: boxregistry.SchemaVersion, DefaultBox: "personal", Boxes: []boxregistry.Entry{
		{Key: "personal", Label: "Personal", Node: "main", RootPath: personal},
		{Key: "company", Label: "Company", Node: "main", RootPath: company},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	s.services.RuntimeConfig = config.Config{BoxPath: personal, BoxesFile: catalogPath, NodeID: "main", DataDir: filepath.Join(base, "data"), BoxStateRoot: filepath.Join(base, "state"), StorageRoot: storage}
	for _, view := range []string{"preflight", "whole_root_preview"} {
		t.Run(view, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/v1/backup/coverage?view="+view, nil)
			request.Header.Set("X-Loom-Box", "company")
			w := httptest.NewRecorder()
			s.handleBackupCoverage(w, request)
			var responseBody response.Envelope[backupcoverage.ProtectionReport]
			if err := json.Unmarshal(w.Body.Bytes(), &responseBody); err != nil || w.Code != http.StatusOK {
				t.Fatalf("read-only preflight response %d: %s (%v)", w.Code, w.Body, err)
			}
			if report := responseBody.Data; report.Preview != (view == "whole_root_preview") || report.Selection != "blocked" || len(report.Roots) != 2 || report.Roots[0].BoxKey != "company" || report.Roots[1].Filing != "whole_root_receipt_required" || strings.Contains(w.Body.String(), personal) {
				t.Fatalf("owner or preflight evidence was broadened: %+v", report)
			}
		})
	}
}
