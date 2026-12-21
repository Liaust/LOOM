package main

import "testing"

func TestPrivateServiceSampling(t *testing.T) {
	for _, tc := range []struct {
		value   string
		enabled bool
		invalid bool
	}{
		{value: ""},
		{value: "1", enabled: true},
		{value: "0", invalid: true},
		{value: "true", invalid: true},
		{value: " 1", invalid: true},
		{value: "1\n", invalid: true},
		{value: "loom-openclaw-v2.service", invalid: true},
		{value: "system.slice/loom-buzz-v2.service", invalid: true},
	} {
		got, err := privateServiceSampling(tc.value)
		if got != tc.enabled || (err != nil) != tc.invalid {
			t.Errorf("privateServiceSampling(%q) = %t, %v", tc.value, got, err)
		}
	}

	t.Setenv(privateServicesEnv, "true")
	if err := run(t.Context()); err == nil || err.Error() != privateServicesEnv+" must be empty or 1" {
		t.Fatalf("startup did not reject invalid opt-in before opening history: %v", err)
	}
}
