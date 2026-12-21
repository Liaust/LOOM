package loomcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"loom.local/loom/internal/migrations"
)

func TestUpdateWriterAuthorityJSONRedactsInvalidConnection(t *testing.T) {
	t.Setenv("LOOM_CONFIG_FILE", "")
	t.Setenv("LOOM_DB_URL", "postgresql://fixture-login@fixture-host/%zz")
	var stdout, stderr bytes.Buffer
	err := Execute([]string{"update", "writer-authority", "--json", "--verbose"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected a nonzero command outcome")
	}
	for _, private := range []string{"fixture-login", "fixture-host", "postgresql://", "%zz"} {
		if strings.Contains(stdout.String(), private) || strings.Contains(stderr.String(), private) || strings.Contains(err.Error(), private) {
			t.Fatal("connection detail escaped the writer-authority outcome")
		}
	}
	d := json.NewDecoder(&stdout)
	d.DisallowUnknownFields()
	var result migrations.WriterAuthority
	if err := d.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "blocked" || result.ReasonCode != "core_database_config_unverified" || stderr.Len() != 0 {
		t.Fatalf("unexpected CLI result: %+v", result)
	}
	if err := d.Decode(&result); !errors.Is(err, io.EOF) {
		t.Fatal("expected exactly one JSON document")
	}
}
