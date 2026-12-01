package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Task DAG endpoints. The edge (issue -> depends_on) parks the dependent's
// runs at claim time until the prerequisite closes or its delegation is
// accepted. Only the dependent issue's own page lists and edits its edges.

type dependencyResponse struct {
	ID               string `json:"id"`
	IssueID          string `json:"issue_id"`
	DependsOnIssueID string `json:"depends_on_issue_id"`
	Type             string `json:"type"`
	Gating           bool   `json:"gating"`
	Identifier       string `json:"identifier"`
	Title            string `json:"title"`
	Status           string `json:"status"`
	Category         string `json:"category"`
	Satisfied        bool   `json:"satisfied"`
	SatisfiedVia     string `json:"satisfied_via,omitempty"`
	CreatedAt        string `json:"created_at"`
}

func dependencyToResponse(row db.ListIssueDependenciesRow, prefix string) dependencyResponse {
	gating := row.Type != service.DependencyTypeRelated
	satisfied := service.DependencySatisfied(row.DependsStatus, row.DependsCategory, row.DependsDelegationAccepted)
	via := ""
	switch {
	case row.DependsDelegationAccepted:
		via = "delegation"
	case satisfied:
		via = "status"
	}
	identifier := fmt.Sprintf("#%d", row.DependsNumber)
	if prefix != "" {
		identifier = fmt.Sprintf("%s-%d", prefix, row.DependsNumber)
	}
	return dependencyResponse{
		ID:               uuidToString(row.ID),
		IssueID:          uuidToString(row.IssueID),
		DependsOnIssueID: uuidToString(row.DependsOnIssueID),
		Type:             row.Type,
		Gating:           gating,
		Identifier:       identifier,
		Title:            row.DependsTitle,
		Status:           row.DependsStatus,
		Category:         row.DependsCategory,
		Satisfied:        !gating || satisfied,
		SatisfiedVia:     via,
		CreatedAt:        timestampToString(row.CreatedAt),
	}
}

// ListIssueDependencies returns every edge of the issue, related included.
func (h *Handler) ListIssueDependencies(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	rows, err := h.Dependencies.List(r.Context(), issue.WorkspaceID, issue.ID)
	if err != nil {
		slog.Error("list issue dependencies failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list dependencies")
		return
	}
	// Edges can predate the visibility check on Add (or point at an issue that
	// later moved into another department), so redact them on the way out too.
	scope, ok := h.requireIssueScope(w, r)
	if !ok {
		return
	}
	rows, err = filterVisible(r.Context(), h, scope, rows, func(row db.ListIssueDependenciesRow) pgtype.UUID {
		return row.DependsOnIssueID
	})
	if err != nil {
		slog.Warn("filter issue dependencies failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list dependencies")
		return
	}
	prefix := h.getIssuePrefix(r.Context(), issue.WorkspaceID)
	out := make([]dependencyResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, dependencyToResponse(row, prefix))
	}
	writeJSON(w, http.StatusOK, map[string]any{"dependencies": out})
}

// AddIssueDependency creates the edge "this issue waits for depends_on".
func (h *Handler) AddIssueDependency(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var body struct {
		DependsOnIssueID string `json:"depends_on_issue_id"`
		Type             string `json:"type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	targetRef := strings.TrimSpace(body.DependsOnIssueID)
	if targetRef == "" {
		writeError(w, http.StatusBadRequest, "depends_on_issue_id is required")
		return
	}
	// Resolve the prerequisite under the caller's own issue scope. The plain
	// workspace lookup would let any member link (and then read the title and
	// status of) an issue in another department they cannot open.
	target, ok := h.loadIssueForUser(w, r, targetRef)
	if !ok {
		return
	}
	dependsOn := target.ID

	result, err := h.Dependencies.Add(r.Context(), issue.WorkspaceID, issue.ID, dependsOn, body.Type)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDependencyCycle):
			writeError(w, http.StatusConflict, "this dependency would create a cycle")
		case errors.Is(err, service.ErrDependencySelf):
			writeError(w, http.StatusBadRequest, "an issue cannot depend on itself")
		case errors.Is(err, service.ErrDependencyType):
			writeError(w, http.StatusBadRequest, "type must be blocked_by, blocks or related")
		default:
			slog.Error("add issue dependency failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to add dependency")
		}
		return
	}

	rows, err := h.Dependencies.List(r.Context(), issue.WorkspaceID, issue.ID)
	if err != nil {
		slog.Warn("list dependencies after add failed", append(logger.RequestAttrs(r), "error", err)...)
	}
	prefix := h.getIssuePrefix(r.Context(), issue.WorkspaceID)
	var payload map[string]any = map[string]any{
		"created":    result.Created,
		"dependency": dependencyToResponse(dependencyRowFor(rows, dependsOn, result), prefix),
	}
	writeJSON(w, http.StatusOK, payload)
}

// dependencyRowFor finds the joined row of the edge that was just added, so
// the response carries the prerequisite's current state. Falls back to the
// bare edge when the row is not visible yet.
func dependencyRowFor(rows []db.ListIssueDependenciesRow, dependsOn pgtype.UUID, result service.AddDependencyResult) db.ListIssueDependenciesRow {
	for _, row := range rows {
		if uuidToString(row.DependsOnIssueID) == uuidToString(dependsOn) {
			return row
		}
	}
	return db.ListIssueDependenciesRow{
		ID:               result.Edge.ID,
		IssueID:          result.Edge.IssueID,
		DependsOnIssueID: result.Edge.DependsOnIssueID,
		Type:             result.Edge.Type,
		CreatedAt:        result.Edge.CreatedAt,
	}
}

// RemoveIssueDependency deletes the edge "this issue waits for dependsOnId".
func (h *Handler) RemoveIssueDependency(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	dependsOn, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "dependsOnId"), "depends_on_issue_id")
	if !ok {
		return
	}
	if err := h.Dependencies.Remove(r.Context(), issue.WorkspaceID, issue.ID, dependsOn); err != nil {
		if errors.Is(err, service.ErrDependencyNotFound) {
			writeError(w, http.StatusNotFound, "dependency not found")
			return
		}
		slog.Error("remove issue dependency failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to remove dependency")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issue_id":            uuidToString(issue.ID),
		"depends_on_issue_id": util.UUIDToString(dependsOn),
		"removed":             true,
	})
}
