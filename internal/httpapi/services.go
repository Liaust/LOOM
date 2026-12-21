package httpapi

import (
	"net/http"
	"strings"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/serviceregistry"
)

func (s Server) handleServices(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	if r.Method != http.MethodGet {
		s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "services", r.URL.Path, "Method is not allowed.", nil)
		return
	}
	limit, err := parseLimit(r, 50)
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "request.invalid_limit", "services", "limit", "Limit must be a positive integer.", err)
		return
	}
	query := r.URL.Query()
	items, err := s.services.Capabilities.ListProviders(ctx, capabilities.ProviderFilter{Limit: limit, NodeRef: query.Get("node"), ScopeRef: query.Get("scope"), ProjectRef: query.Get("project"), ProviderType: capabilities.ProviderTypeService, Status: query.Get("status"), Health: query.Get("health")})
	if err != nil {
		s.writeError(w, correlationID, http.StatusBadRequest, "services.list_failed", "services", "list", "Could not list services.", err)
		return
	}
	services := make([]serviceregistry.ServiceListItem, 0, len(items))
	for _, item := range items {
		projected, err := serviceregistry.ProjectServiceListItem(item)
		if err != nil {
			continue
		}
		services = append(services, projected)
	}
	response.WriteJSON(w, http.StatusOK, response.Success(correlationID, services))
}

func (s Server) handleService(w http.ResponseWriter, r *http.Request) {
	correlationID, ctx := requestMeta(r)
	ref := pathRef(r.URL.Path, "/v1/services/")
	if ref == "" {
		s.writeError(w, correlationID, http.StatusNotFound, "service.ref_required", "services", "service", "Service reference is required.", nil)
		return
	}
	parts := strings.Split(strings.Trim(ref, "/"), "/")
	if len(parts) > 2 {
		s.writeError(w, correlationID, http.StatusNotFound, "service.path_invalid", "services", r.URL.Path, "Service path is not supported.", nil)
		return
	}
	providerRef := parts[0]
	if len(parts) == 1 {
		if r.Method != http.MethodGet {
			s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "services", r.URL.Path, "Method is not allowed.", nil)
			return
		}
		inspection, err := s.services.Capabilities.InspectProvider(ctx, providerRef)
		if err != nil {
			s.writeLookupError(w, correlationID, "services", providerRef, "Service was not found.", err)
			return
		}
		projected, err := serviceregistry.ProjectServiceInspection(inspection)
		if err != nil {
			s.writeError(w, correlationID, http.StatusBadRequest, "service.invalid", "services", providerRef, "Provider is not a registered service.", err)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(correlationID, projected))
		return
	}
	switch serviceregistry.Operation(parts[1]) {
	case serviceregistry.OperationStatus, serviceregistry.OperationStart, serviceregistry.OperationStop, serviceregistry.OperationRestart, serviceregistry.OperationLogs:
		if r.Method != http.MethodPost {
			s.writeError(w, correlationID, http.StatusMethodNotAllowed, "method.not_allowed", "services", r.URL.Path, "Method is not allowed.", nil)
			return
		}
		s.writeError(w, correlationID, http.StatusGone, "service_operation.retired", "services", providerRef, "Use the service's native manager. Read its last recorded observation with service inspect.", nil)
	default:
		s.writeError(w, correlationID, http.StatusNotFound, "service.operation_unknown", "services", parts[1], "Service operation is not supported.", nil)
	}
}

func (s Server) handleServiceRegistration(w http.ResponseWriter, r *http.Request) {
	correlationID, _ := requestMeta(r)
	s.writeError(w, correlationID, http.StatusGone, "service_registration.retired", "services", "registration", "Configure the service at its native owner.", nil)
}
