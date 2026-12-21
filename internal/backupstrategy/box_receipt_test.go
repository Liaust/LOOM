package backupstrategy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestBoxReceiptReadsOnlyAuthenticatedCatalogFiles(t *testing.T) {
	receipt, at := newOperationalBoxReceiptFixture(t, true)
	for _, spec := range operationalArtifactSpecs {
		if spec.Kind != OperationalArtifactUpdate {
			if err := os.Remove(filepath.Join(receipt.PackageDir, spec.Path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Remove(filepath.Join(receipt.PackageDir, OperationalManifestHashFile)); err != nil {
		t.Fatal(err)
	}
	got, captured, err := ReadOperationalBoxReceipt(t.Context(), receipt)
	want := recoveryCatalogFixture()
	if err != nil || !reflect.DeepEqual(got, &want) || !captured.Equal(at) {
		t.Fatalf("two authenticated files did not yield the dated catalog: %v", err)
	}
}

func TestBoxReceiptRejectsUnboundPackageFiles(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*testing.T, *OperationalBoxReceipt)
	}{
		{"wrong package identity", func(_ *testing.T, r *OperationalBoxReceipt) { r.PackageID += "-other" }},
		{"wrong schema head", func(_ *testing.T, r *OperationalBoxReceipt) { r.SchemaHead++ }},
		{"wrong recorded size", func(_ *testing.T, r *OperationalBoxReceipt) { r.ManifestSizeBytes++ }},
		{"oversized recorded manifest", func(_ *testing.T, r *OperationalBoxReceipt) { r.ManifestSizeBytes = operationalManifestMaxBytes + 1 }},
		{"absent independent digest", func(_ *testing.T, r *OperationalBoxReceipt) { r.ManifestSHA256 = "" }},
		{"capture newer than artifact", func(_ *testing.T, r *OperationalBoxReceipt) {
			r.ManifestRecordedAt = r.ManifestRecordedAt.Add(-time.Hour)
		}},
		{"forged manifest and sidecar", func(t *testing.T, r *OperationalBoxReceipt) {
			name := filepath.Join(r.PackageDir, OperationalManifestFile)
			raw, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			// A semantically identical manifest with a rewritten sidecar still
			// lacks the independent digest for the new bytes.
			raw = bytes.Replace(raw, []byte("\n"), []byte(" "), 1)
			sum := sha256.Sum256(raw)
			mustWriteOperational(t, name, raw)
			mustWriteOperational(t, filepath.Join(r.PackageDir, OperationalManifestHashFile),
				[]byte(hex.EncodeToString(sum[:])+"  "+OperationalManifestFile+"\n"))
		}},
		{"changed update digest at same length", func(t *testing.T, r *OperationalBoxReceipt) {
			path := filepath.Join(r.PackageDir, "update-state.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			mustWriteOperational(t, path, bytes.ReplaceAll(raw, []byte(`"idle"`), []byte(`"busy"`)))
		}},
		{"changed update size", func(t *testing.T, r *OperationalBoxReceipt) {
			path := filepath.Join(r.PackageDir, "update-state.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			mustWriteOperational(t, path, append(raw, ' '))
		}},
		{"manifest file link", func(t *testing.T, r *OperationalBoxReceipt) {
			replaceBoxReceiptPathWithLink(t, filepath.Join(r.PackageDir, OperationalManifestFile))
		}},
		{"update file link", func(t *testing.T, r *OperationalBoxReceipt) {
			replaceBoxReceiptPathWithLink(t, filepath.Join(r.PackageDir, "update-state.json"))
		}},
		{"package ancestor link", func(t *testing.T, r *OperationalBoxReceipt) {
			replaceBoxReceiptPathWithLink(t, filepath.Dir(r.PackageDir))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			receipt, _ := newOperationalBoxReceiptFixture(t, true)
			test.change(t, &receipt)
			if got, at, err := ReadOperationalBoxReceipt(t.Context(), receipt); err == nil || got != nil || !at.IsZero() {
				t.Fatal("unbound files provided authenticated catalog evidence")
			}
		})
	}
}

func TestBoxReceiptLegacyPayloadHasNoCatalog(t *testing.T) {
	receipt, _ := newOperationalBoxReceiptFixture(t, false)
	if got, _, err := ReadOperationalBoxReceipt(t.Context(), receipt); err != nil || got != nil {
		t.Fatalf("historical update state was treated as invalid or catalog evidence: %v", err)
	}
}

func newOperationalBoxReceiptFixture(t *testing.T, withBoxContext bool) (OperationalBoxReceipt, time.Time) {
	t.Helper()
	fixture := newOperationalFixture(t)
	if withBoxContext {
		raw, err := WithBoxRecoveryContext([]byte(`{"status":"idle"}`), recoveryCatalogFixture())
		if err != nil {
			t.Fatal(err)
		}
		mustWriteOperational(t, fixture.updateState, raw)
	}
	at := time.Now().UTC()
	result := createOperationalFixture(t, fixture, "operational-receipt", at, nil)
	dir, err := filepath.EvalSymlinks(result.PackageDir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, OperationalManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	return OperationalBoxReceipt{
		PackageDir: dir, PackageID: result.Verification.PackageID, SchemaHead: result.Verification.SchemaHead,
		ManifestSHA256: result.ManifestSHA256, ManifestSizeBytes: info.Size(), ManifestRecordedAt: at.Add(time.Minute),
	}, at
}

func replaceBoxReceiptPathWithLink(t *testing.T, path string) {
	t.Helper()
	target := path + "-target"
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}
