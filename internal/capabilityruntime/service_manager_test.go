package capabilityruntime

import (
	"encoding/json"
	"testing"
)

func TestServiceManagerRuntimeRegistrationIsRetired(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"status", `{"allowlist_key":"example","operation":"status"}`},
		{"restart", `{"allowlist_key":"example","operation":"restart"}`},
		{"logs", `{"allowlist_key":"example","operation":"logs"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := ValidateRegistration(KindServiceManager, json.RawMessage(test.raw))
			if result.Valid || len(result.Errors) != 1 || result.Errors[0].Code != "generic_execution.retired" {
				t.Fatalf("valid=%v errors=%#v", result.Valid, result.Errors)
			}
		})
	}
}
