package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/response"
)

func (s Server) handleAutomations(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListAutomations(ctx, automation.AutomationFilter{
		Limit:      limit,
		Status:     query.Get("status"),
		SourceKind: query.Get("source_kind"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "automations.list_failed", "automation", "automations", "Could not list automations.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleAutomation(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	ref := pathRef(r.URL.Path, "/v1/automations/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "automation.ref_required", "automation", "automation", "Automation reference is required.", nil)
		return
	}
	detail, err := s.services.Automation.GetAutomation(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Automation was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
}

func (s Server) handleIntegrations(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleIntegrationList(w, r)
	default:
		correlationID, _ := requestMeta(r)
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
	}
}

func (s Server) handleIntegrationList(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListIntegrations(ctx, automation.IntegrationFilter{
		Limit:  limit,
		Status: query.Get("status"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "integrations.list_failed", "automation", "integrations", "Could not list integrations.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleIntegration(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	ref := pathRef(r.URL.Path, "/v1/integrations/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "integration.ref_required", "automation", "integration", "Integration reference is required.", nil)
		return
	}
	if strings.HasSuffix(ref, "/auth-profiles") {
		integrationRef := strings.Trim(strings.TrimSuffix(ref, "/auth-profiles"), "/")
		switch r.Method {
		case http.MethodGet:
			s.handleIntegrationAuthProfileList(w, r, integrationRef)
		default:
			s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		}
		return
	}
	if strings.HasSuffix(ref, "/disable") || strings.HasSuffix(ref, "/revoke") {
		if r.Method != http.MethodPost {
			s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
			return
		}
		action := "disable"
		integrationRef := strings.Trim(strings.TrimSuffix(ref, "/disable"), "/")
		if strings.HasSuffix(ref, "/revoke") {
			action = "revoke"
			integrationRef = strings.Trim(strings.TrimSuffix(ref, "/revoke"), "/")
		}
		var input automation.UpdateIntegrationStatusInput
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil && err != io.EOF {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "automation", "body", "Request body is not valid integration status JSON.", err)
			return
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "automation", "bootstrap", "Could not resolve request context.", err)
			return
		}
		var detail automation.IntegrationDetail
		if action == "revoke" {
			detail, err = s.services.Automation.RevokeIntegration(ctx, req, integrationRef, input)
		} else {
			detail, err = s.services.Automation.DisableIntegration(ctx, req, integrationRef, input)
		}
		if err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "integration.status_update_failed", "automation", integrationRef, "Could not update integration status.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	detail, err := s.services.Automation.GetIntegration(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Integration was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
}

func (s Server) handleIntegrationAuthProfileList(w http.ResponseWriter, r *http.Request, integrationRef string) {
	correlationID, ctx := requestMeta(r)
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListIntegrationAuthProfiles(ctx, automation.IntegrationAuthProfileFilter{
		IntegrationRef: integrationRef,
		Limit:          limit,
		Status:         query.Get("status"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "integration_auth_profiles.list_failed", "automation", integrationRef, "Could not list integration auth profiles.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleIntegrationAuthProfile(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	ref := pathRef(r.URL.Path, "/v1/integration-auth-profiles/")
	if !strings.HasSuffix(ref, "/revoke") {
		s.writeError(w, correlationID, http.StatusNotFound, "integration_auth_profile.action_required", "automation", "integration_auth_profile", "Integration auth profile action is required.", nil)
		return
	}
	if r.Method != http.MethodPost {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	authRef := strings.Trim(strings.TrimSuffix(ref, "/revoke"), "/")
	var input automation.UpdateIntegrationAuthProfileStatusInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil && err != io.EOF {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "automation", "body", "Request body is not valid auth profile status JSON.", err)
		return
	}
	req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
	if err != nil {
		s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "automation", "bootstrap", "Could not resolve request context.", err)
		return
	}
	profile, err := s.services.Automation.RevokeIntegrationAuthProfile(ctx, req, authRef, input)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "integration_auth_profile.revoke_failed", "automation", authRef, "Could not revoke integration auth profile.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, profile))
}

func (s Server) handleDirectEvents(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListDirectEvents(ctx, automation.DirectEventFilter{
		Limit:          limit,
		Status:         query.Get("status"),
		EndpointRef:    query.Get("endpoint"),
		IntegrationRef: query.Get("integration"),
		AutomationRef:  query.Get("automation"),
		ProjectRef:     query.Get("project"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "direct_events.list_failed", "automation", "direct_events", "Could not list direct events.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleDirectEventStatus(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	status, err := s.services.Automation.DirectEventStatus(ctx)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "direct_events.status_failed", "automation", "direct_events", "Could not summarize direct events.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, status))
}

func (s Server) handleDirectEventFailures(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListDirectEventFailures(ctx, automation.DirectEventFilter{
		Limit:          limit,
		EndpointRef:    query.Get("endpoint"),
		IntegrationRef: query.Get("integration"),
		AutomationRef:  query.Get("automation"),
		ProjectRef:     query.Get("project"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "direct_events.failures_failed", "automation", "direct_events", "Could not list failed direct events.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleDirectEvent(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	ref := pathRef(r.URL.Path, "/v1/direct-events/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "direct_event.ref_required", "automation", "direct_event", "Direct event reference is required.", nil)
		return
	}
	if strings.HasSuffix(ref, "/raw") {
		if r.Method != http.MethodGet {
			s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
			return
		}
		eventRef := strings.Trim(strings.TrimSuffix(ref, "/raw"), "/")
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "automation", "bootstrap", "Could not resolve request context.", err)
			return
		}
		raw, err := s.services.Automation.GetDirectEventRawPayload(ctx, req, eventRef)
		if err != nil {
			s.writeLookupError(w, correlationID, "automation", eventRef, "Direct event raw payload was not found.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, raw))
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	detail, err := s.services.Automation.GetDirectEvent(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Direct event was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
}

func (s Server) handleDirectEventEndpoints(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleDirectEventEndpointList(w, r)
	default:
		correlationID, _ := requestMeta(r)
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
	}
}

func (s Server) handleDirectEventEndpointList(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListDirectEventEndpoints(ctx, automation.DirectEventEndpointFilter{
		Limit:          limit,
		Status:         query.Get("status"),
		IntegrationRef: query.Get("integration"),
		AutomationRef:  query.Get("automation"),
		ProjectRef:     query.Get("project"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "direct_event_endpoints.list_failed", "automation", "direct_event_endpoints", "Could not list direct event endpoints.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleDirectEventEndpoint(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	ref := pathRef(r.URL.Path, "/v1/direct-event-endpoints/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "direct_event_endpoint.ref_required", "automation", "direct_event_endpoint", "Direct event endpoint reference is required.", nil)
		return
	}
	for _, action := range []string{"pause", "disable"} {
		suffix := "/" + action
		if strings.HasSuffix(ref, suffix) {
			if r.Method != http.MethodPost {
				s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
				return
			}
			endpointRef := strings.Trim(strings.TrimSuffix(ref, suffix), "/")
			var input automation.UpdateDirectEventEndpointStatusInput
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&input); err != nil && err != io.EOF {
				s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "automation", "body", "Request body is not valid direct event endpoint status JSON.", err)
				return
			}
			req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
			if err != nil {
				s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "automation", "bootstrap", "Could not resolve request context.", err)
				return
			}
			var detail automation.DirectEventEndpointDetail
			switch action {
			case "pause":
				detail, err = s.services.Automation.PauseDirectEventEndpoint(ctx, req, endpointRef, input)
			default:
				detail, err = s.services.Automation.DisableDirectEventEndpoint(ctx, req, endpointRef, input)
			}
			if err != nil {
				s.writeError(w, correlationID, http.StatusBadRequest, "direct_event_endpoint.status_update_failed", "automation", endpointRef, "Could not update direct event endpoint status.", err)
				return
			}
			response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
			return
		}
	}
	if strings.HasSuffix(ref, "/preview") {
		if r.Method != http.MethodPost {
			s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
			return
		}
		endpointRef := strings.Trim(strings.TrimSuffix(ref, "/preview"), "/")
		var input automation.MappingPreviewInput
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil && err != io.EOF {
			s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_json", "automation", "body", "Request body is not valid mapping preview JSON.", err)
			return
		}
		req, err := requestctx.ResolveBootstrap(ctx, s.services.DB, correlationID)
		if err != nil {
			s.writeError(w, correlationID, http.StatusInternalServerError, "request.context_failed", "automation", "bootstrap", "Could not resolve request context.", err)
			return
		}
		result, err := s.services.Automation.PreviewDirectEventEndpointMapping(ctx, req, endpointRef, input)
		if err != nil {
			if s.writeProjectRuntimeArchivedError(w, correlationID, "automation", endpointRef, err) {
				return
			}
			s.writeError(w, correlationID, http.StatusBadRequest, "direct_event_endpoint.preview_failed", "automation", endpointRef, "Could not preview direct event mapping.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, result))
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	detail, err := s.services.Automation.GetDirectEventEndpoint(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Direct event endpoint was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
}

func (s Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleScheduleList(w, r)
	default:
		correlationID, _ := requestMeta(r)
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
	}
}

func (s Server) handleScheduleList(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListSchedules(ctx, automation.ScheduleFilter{
		Limit:         limit,
		Status:        query.Get("status"),
		AutomationRef: query.Get("automation"),
		ProjectRef:    query.Get("project"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "schedules.list_failed", "automation", "schedules", "Could not list schedules.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleScheduleStatus(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	status, err := s.services.Automation.ScheduleStatus(ctx)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "schedules.status_failed", "automation", "schedules", "Could not summarize schedules.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, status))
}

func (s Server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	ref := pathRef(r.URL.Path, "/v1/schedules/")
	if ref == "" || strings.Contains(ref, "/") {
		s.writeError(w, correlationID, http.StatusNotFound, "schedule.ref_required", "automation", "schedule", "Schedule reference is required.", nil)
		return
	}
	detail, err := s.services.Automation.GetSchedule(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Schedule was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, detail))
}

func (s Server) handleScheduleFires(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListScheduleFires(ctx, automation.ScheduleFireFilter{
		Limit:         limit,
		Status:        query.Get("status"),
		ScheduleRef:   query.Get("schedule"),
		AutomationRef: query.Get("automation"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "schedule_fires.list_failed", "automation", "schedule_fires", "Could not list schedule fires.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleScheduleFire(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	ref := pathRef(r.URL.Path, "/v1/schedule-fires/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "schedule_fire.ref_required", "automation", "schedule_fire", "Schedule fire reference is required.", nil)
		return
	}
	fire, err := s.services.Automation.GetScheduleFire(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Schedule fire was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, fire))
}

func (s Server) handleInvocations(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListInvocations(ctx, automation.InvocationFilter{
		Limit:         limit,
		Status:        query.Get("status"),
		AutomationRef: query.Get("automation"),
		ProjectRef:    query.Get("project"),
		SourceKind:    query.Get("source_kind"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "invocations.list_failed", "automation", "invocations", "Could not list invocations.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleInvocationFailures(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "automation", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Automation.ListInvocationFailures(ctx, automation.InvocationFilter{
		Limit:         limit,
		AutomationRef: query.Get("automation"),
		ProjectRef:    query.Get("project"),
		SourceKind:    query.Get("source_kind"),
	})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "invocations.failures_failed", "automation", "invocations", "Could not list failed invocations.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, items))
}

func (s Server) handleInvocation(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "automation", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	ref := pathRef(r.URL.Path, "/v1/invocations/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "invocation.ref_required", "automation", "invocation", "Invocation reference is required.", nil)
		return
	}
	invocation, err := s.services.Automation.GetInvocation(ctx, ref)
	if err != nil {
		s.writeLookupError(w, correlationID, "automation", ref, "Invocation was not found.", err)
		return
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, invocation))
}
