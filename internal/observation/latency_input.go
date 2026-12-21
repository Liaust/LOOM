package observation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
)

const (
	LatencyMaxInputBytes   = 1 << 20
	LatencyMaxObservations = 4096
	LatencyMaxDurationMS   = 600_000
)

func readLatencyTrials(input io.Reader) (latencyTrials, error) {
	data, err := io.ReadAll(io.LimitReader(input, LatencyMaxInputBytes+1))
	if err != nil {
		return nil, errors.New("could not read timing report from stdin")
	}
	if len(data) > LatencyMaxInputBytes {
		return nil, errors.New("timing report exceeds 1 MiB")
	}
	fields, ok := latencyObject(data, "version", "unit", "observations")
	if !ok {
		return nil, errors.New("expected one timing report with only version, unit and observations")
	}
	version, ok := latencyField[int](fields, "version")
	if !ok || version != LatencyVersion {
		return nil, errors.New("timing report requires version 1")
	}
	unit, ok := latencyField[string](fields, "unit")
	if !ok || unit != LatencyUnit {
		return nil, errors.New("timing report requires unit ms")
	}
	rows, ok := latencyField[[]json.RawMessage](fields, "observations")
	if !ok || len(rows) == 0 || len(rows) > LatencyMaxObservations {
		return nil, errors.New("timing report requires 1 to 4096 observations")
	}

	trials := make(latencyTrials)
	for _, row := range rows {
		fields, ok := latencyObject(row, "trial", "path", "condition", "outcome", "timings")
		if !ok {
			return nil, errors.New("observation fields must be trial, path, condition, outcome and optional timings")
		}
		trial, ok := latencyField[uint32](fields, "trial")
		if !ok || trial == 0 {
			return nil, errors.New("trial must be a positive 32-bit unsigned integer")
		}
		path, ok := latencyField[string](fields, "path")
		if !ok || !slices.Contains(latencyPaths, path) {
			return nil, errors.New("observation requires a known path")
		}
		condition, ok := latencyField[string](fields, "condition")
		if !ok || !slices.Contains(latencyConditions, condition) {
			return nil, errors.New("observation requires a known interaction condition")
		}
		outcome, ok := latencyField[string](fields, "outcome")
		if !ok || (outcome != "success" && outcome != "failure") {
			return nil, errors.New("outcome must be success or failure")
		}
		observation := latencyObservation{succeeded: outcome == "success"}
		if raw := fields["timings"]; raw != nil {
			timings, ok := latencyObject(raw, latencyPhases[:]...)
			if !ok {
				return nil, errors.New("timings must be an object with known phase fields")
			}
			for i, phase := range latencyPhases {
				if timings[phase] == nil {
					continue
				}
				value, ok := latencyField[float64](timings, phase)
				if !ok || value < 0 || value > LatencyMaxDurationMS {
					return nil, errors.New("phase timing must be a number from 0 to 600000 milliseconds")
				}
				value = math.Max(0, value) // Normalize the sign of zero before aggregation.
				observation.timings[i] = &value
			}
		}
		if trials[condition] == nil {
			trials[condition] = make(map[uint32]map[string]latencyObservation)
		}
		if trials[condition][trial] == nil {
			trials[condition][trial] = make(map[string]latencyObservation)
		}
		if _, exists := trials[condition][trial][path]; exists {
			return nil, errors.New("duplicate observation for the same condition, trial and path")
		}
		trials[condition][trial][path] = observation
	}
	return trials, nil
}

// Check field names exactly and reject duplicates before interpreting values.
// Decoder errors may contain input, so only return whether decoding succeeded.
func latencyObject(data []byte, keys ...string) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, keyOK := token.(string)
		if err != nil || !keyOK || !slices.Contains(keys, key) || fields[key] != nil {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		fields[key] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err := decoder.Token()
	return fields, err == io.EOF
}

func latencyField[T any](fields map[string]json.RawMessage, key string) (T, bool) {
	var value T
	raw := fields[key]
	if raw == nil || bytes.Equal(raw, []byte("null")) {
		return value, false
	}
	err := json.Unmarshal(raw, &value)
	return value, err == nil
}
