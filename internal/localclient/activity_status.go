package localclient

import (
	"context"
	"errors"
	"net/http"
	"time"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

// ActivityRecorderStatus reads recorder diagnostics through the existing local
// Unix client. The daemon independently enforces the root peer requirement.
func (c Client) ActivityRecorderStatus(ctx context.Context, correlationID string) (response.Envelope[observation.RecorderStatus], error) {
	const path = "/v1/activity/status"
	var empty response.Envelope[observation.RecorderStatus]
	localRequired := loomerrors.New("activity.recorder_local_required", "activity", "recorder_status", "Use the local root operator Unix socket.")
	if c.SocketPath == "" || c.client == nil || c.client == http.DefaultClient {
		return empty, localRequired
	}
	if c.boxContext != "" || c.allBoxes {
		return empty, loomerrors.New("request.invalid_query", "activity", "recorder_status", "Activity recorder status takes no Box selection.")
	}
	request, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result, err := doJSON[observation.RecorderStatus](c.WithIdempotencyKey(""), request, http.MethodGet, path, correlationID, nil)
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	var rejected *RequestError
	if errors.As(err, &rejected) && rejected.StatusCode == http.StatusForbidden {
		return empty, localRequired
	}
	// Do not surface raw socket errors, payloads from other listeners, or
	// an empty envelope from a daemon that does not provide status.
	if err == nil && result.OK {
		switch result.Data.State {
		case observation.RecorderDisabled, observation.RecorderUnavailable, observation.RecorderRunning,
			observation.RecorderFailed, observation.RecorderReplaced, observation.RecorderStopping, observation.RecorderStopped:
			return result, nil
		}
	}
	return empty, loomerrors.New("activity.recorder_unavailable", "activity", "recorder_status", "Activity recorder status is unavailable.")
}
