package workers

import "errors"

type CodexUsageHeadroomPreview struct {
	Evidence CodexUsageEvidence       `json:"evidence"`
	Headroom *InferenceHeadroomReport `json:"headroom,omitempty"`
}

// PreviewCodexUsageHeadroom applies independent forecasts keyed by the bound
// window aliases. Every window uses the same account-wide allowance across
// clients. The forecast has no authority over native sessions.
func PreviewCodexUsageHeadroom(payload []byte, binding CodexUsageBinding, phase InferenceWorkPhase, forecasts map[string]InferenceForecast) (CodexUsageHeadroomPreview, error) {
	preview := CodexUsageHeadroomPreview{Evidence: NormalizeCodexUsageEvidence(payload, binding)}
	if preview.Evidence.Status != CodexUsageObserved {
		return preview, nil
	}

	windows := preview.Evidence.Windows
	missingForecast := errors.New("supply one independent forecast for each bound usage window")
	if len(forecasts) != len(windows) {
		return preview, missingForecast
	}
	req := InferenceHeadroomRequest{
		Version:          InferenceHeadroomVersion,
		Unit:             InferenceHeadroomUnit,
		Now:              binding.Now,
		FreshnessSeconds: binding.FreshnessSeconds,
		Phase:            phase,
		AccountRef:       binding.AccountRef,
		Windows:          make([]InferenceWindowPlan, 0, len(windows)),
		Observations:     make([]InferenceObservation, 0, len(windows)),
	}
	for _, evidence := range windows {
		forecast, ok := forecasts[evidence.Window.WindowRef]
		if !ok {
			return preview, missingForecast
		}
		req.Windows = append(req.Windows, InferenceWindowPlan{Window: evidence.Window, Forecast: forecast})
		req.Observations = append(req.Observations, InferenceObservation{
			Window: evidence.Window, InferenceReading: evidence.InferenceReading,
		})
	}

	report, err := AssessInferenceHeadroom(req)
	if err != nil {
		return preview, err
	}
	preview.Headroom = &report
	return preview, nil
}
