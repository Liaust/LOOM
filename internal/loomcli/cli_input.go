package loomcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/spf13/cobra"
)

func readCLIObject(cmd *cobra.Command, input string, target any) error {
	if input != "-" {
		return &cliUsageError{errors.New("use --input - to read JSON from stdin")}
	}
	const limit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), limit+1))
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return &cliUsageError{errors.New("expected a single JSON object of at most 64 KiB")}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return &cliUsageError{errors.New("expected a single JSON object of at most 64 KiB")}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return &cliUsageError{errors.New("invalid JSON object or unknown fields")}
	}
	var extra json.RawMessage
	if d.Decode(&extra) != io.EOF {
		return &cliUsageError{errors.New("expected a single JSON object")}
	}
	return nil
}
