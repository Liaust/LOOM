package projects

import "encoding/json"

// ProjectWorkState reads only the registered project classification. Empty
// means unspecified, not an inferred lifecycle or a persisted working default.
func ProjectWorkState(metadata json.RawMessage) string {
	var fields struct {
		WorkState string `json:"work_state"`
	}
	if json.Unmarshal(metadata, &fields) == nil && (fields.WorkState == "working" || fields.WorkState == "passive") {
		return fields.WorkState
	}
	return ""
}
