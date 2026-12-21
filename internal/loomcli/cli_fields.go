package loomcli

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"loom.local/loom/internal/response"
)

type cliPageMeta struct {
	response.Meta
	NextCursor *string `json:"next_cursor"`
}

func cliCursor(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func parseCLIFields(value string, allowed []string, required ...string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	fields := append([]string(nil), required...)
	for _, field := range strings.Split(value, ",") {
		field = strings.TrimSpace(field)
		if !slices.Contains(allowed, field) {
			return nil, &cliUsageError{errors.New("unknown output field")}
		}
		if !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	return fields, nil
}

func projectCLIRows[T any](rows []T, fields []string) (json.RawMessage, error) {
	if rows == nil {
		rows = []T{}
	}
	if len(fields) == 0 {
		return json.Marshal(rows)
	}
	output := make([]map[string]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		var full map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &full); err != nil {
			return nil, err
		}
		selected := make(map[string]json.RawMessage, len(fields))
		for _, name := range fields {
			if value, ok := full[name]; ok {
				selected[name] = value
			}
		}
		output = append(output, selected)
	}
	return json.Marshal(output)
}
