package http

import (
	"net/http"
	"strconv"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

// listInstallations exposes canonical registry representatives only to Core mTLS.
func (h *CoreEnrollmentHandler) listInstallations(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	values := r.URL.Query()
	limit := 20
	var err error
	if values.Has("limit") {
		limit, err = strconv.Atoi(values.Get("limit"))
	}
	valid := err == nil && limit >= 1 && limit <= 50
	for key, items := range values {
		if len(items) != 1 || (key != "cursor" && key != "limit" && key != "node_id" && key != "status") {
			valid = false
		}
	}
	status := values.Get("status")
	if status != "" && status != "ACTIVE" && status != "REVOKED" {
		valid = false
	}
	if !valid {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Invalid installation query.")
		return
	}
	page, err := h.queriesUseCase.ListInstallations(r.Context(), port.InstallationListQuery{After: values.Get("cursor"), Limit: limit, NodeID: values.Get("node_id"), Status: status})
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	items := make([]installationResponse, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, installationResponse{InstallationID: item.InstallationID, NodeID: item.NodeID, Status: item.Status, CredentialID: item.CredentialID})
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	writeEnrollmentJSON(w, r, http.StatusOK, struct {
		Items      []installationResponse `json:"items"`
		NextCursor *string                `json:"next_cursor"`
	}{items, next})
}
