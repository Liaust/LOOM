package automation

import (
	"encoding/json"
	"testing"
)

func TestDirectEventJSONOmitsRawBody(t *testing.T) {
	event := DirectEvent{
		DirectEventID: "direct_event_test",
		Status:        DirectEventStatusAccepted,
		RawBodyJSON:   json.RawMessage(`{"secret":"stored separately"}`),
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("Marshal returned error: %v", err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("Unmarshal returned error: %v", err)
	}
	if _, ok := object["raw_body_json"]; ok {
		t.Fatalf("raw_body_json should be omitted from normal direct event JSON: %s", string(raw))
	}
}
