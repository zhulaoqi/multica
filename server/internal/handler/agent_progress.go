package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/workspaceaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	progressScanLimit = 80
	progressPageLimit = 20
)

type progressMatch int

const (
	progressMatchNone progressMatch = iota
	progressMatchOK
	progressMatchAmbiguous
)

type progressWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type progressIssue struct {
	ID         string `json:"id"`
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	Priority   string `json:"priority"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

type progressResponse struct {
	Workspaces []progressWorkspace `json:"workspaces,omitempty"`
	Workspace  *progressWorkspace  `json:"workspace,omitempty"`
	Issues     []progressIssue     `json:"issues,omitempty"`
}

// AgentProgress lets a running agent read issue progress in a workspace it
// belongs to and the person asking can already open. The task token stays
// bound to its home workspace for every write. The read follows the agent
// family and the asker, not the workspace this run happens to be in.
func (h *Handler) AgentProgress(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "progress is available only inside an agent run")
		return
	}
	taskID, err := util.ParseUUID(r.Header.Get("X-Task-ID"))
	if err != nil {
		writeError(w, http.StatusForbidden, "progress requires a running task")
		return
	}
	task, err := h.Queries.GetAgentTask(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusForbidden, "progress requires a running task")
			return
		}
		slog.Warn("agent progress: load task failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to load task")
		return
	}
	if isTerminalTaskStatus(task.Status) {
		writeError(w, http.StatusForbidden, "progress requires a running task")
		return
	}
	if !task.OriginatorUserID.Valid {
		writeError(w, http.StatusForbidden, "progress requires the person asking")
		return
	}

	workspaces, err := h.progressWorkspacesForRun(r.Context(), task)
	if err != nil {
		slog.Warn("agent progress: list readable workspaces failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list workspaces")
		return
	}

	ref := strings.TrimSpace(r.URL.Query().Get("workspace"))
	if ref == "" {
		writeJSON(w, http.StatusOK, progressResponse{Workspaces: progressWorkspaceList(workspaces)})
		return
	}

	matched, status := matchProgressWorkspace(workspaces, ref)
	switch status {
	case progressMatchAmbiguous:
		writeError(w, http.StatusConflict, "workspace name is ambiguous")
		return
	case progressMatchNone:
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}

	access, err := workspaceaccess.Resolve(r.Context(), h.Queries, matched.ID, task.OriginatorUserID, false)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		slog.Warn("agent progress: resolve asker access failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve workspace access")
		return
	}
	if !access.Allowed() {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}

	scope, err := workspaceaccess.ResolveIssueScope(r.Context(), h.Queries, access)
	if err != nil {
		slog.Warn("agent progress: resolve issue scope failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve issue visibility")
		return
	}

	rows, err := h.Queries.ListIssuesForProgress(r.Context(), db.ListIssuesForProgressParams{
		WorkspaceID: matched.ID,
		Limit:       progressScanLimit,
	})
	if err != nil {
		slog.Warn("agent progress: list issues failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list issues")
		return
	}

	ids := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	visible, err := scope.VisibleIDs(r.Context(), h.DB, ids)
	if err != nil {
		slog.Warn("agent progress: filter visible issues failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve issue visibility")
		return
	}

	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	issues := make([]progressIssue, 0, progressPageLimit)
	for _, row := range rows {
		if !visible[row.ID] {
			continue
		}
		if !progressIssueOpen(r, h, matched.ID, row.Status) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(row.Title), query) {
			continue
		}
		item := progressIssue{
			ID:         uuidToString(row.ID),
			Identifier: service.IssueIdentifier(matched.IssuePrefix, row.Number),
			Title:      row.Title,
			Status:     row.Status,
			Priority:   row.Priority,
		}
		if row.UpdatedAt.Valid {
			item.UpdatedAt = row.UpdatedAt.Time.UTC().Format("2006-01-02T15:04:05Z07:00")
		}
		issues = append(issues, item)
		if len(issues) == progressPageLimit {
			break
		}
	}

	ws := progressWorkspace{ID: uuidToString(matched.ID), Name: matched.Name, Slug: matched.Slug}
	writeJSON(w, http.StatusOK, progressResponse{Workspace: &ws, Issues: issues})
}

func progressIssueOpen(r *http.Request, h *Handler, workspaceID pgtype.UUID, status string) bool {
	category := issuestatus.Category(r.Context(), h.Queries, workspaceID, status)
	return category != issuestatus.CategoryDone && category != issuestatus.CategoryClosed
}

// progressWorkspacesForRun returns workspaces this running agent belongs to
// and the person asking can already open. The run's own workspace does not
// limit the read: a projection in another workspace still counts as belonging.
func (h *Handler) progressWorkspacesForRun(ctx context.Context, task db.AgentTaskQueue) ([]db.Workspace, error) {
	asker, err := h.Queries.ListWorkspaces(ctx, task.OriginatorUserID)
	if err != nil {
		return nil, err
	}
	present, err := h.agentWorkspaceIDs(ctx, task.AgentID)
	if err != nil {
		return nil, err
	}
	out := make([]db.Workspace, 0, len(asker))
	for _, ws := range asker {
		if present[uuidToString(ws.ID)] {
			out = append(out, ws)
		}
	}
	return out, nil
}

func (h *Handler) agentWorkspaceIDs(ctx context.Context, agentID pgtype.UUID) (map[string]bool, error) {
	agent, err := h.Queries.GetAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	sourceID := agent.ID
	if agent.SourceAgentID.Valid {
		sourceID = agent.SourceAgentID
	}
	source, err := h.Queries.GetAgent(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	if !source.ArchivedAt.Valid {
		present[uuidToString(source.WorkspaceID)] = true
	}
	projections, err := h.Queries.ListAgentProjectionsForSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	for _, projection := range projections {
		if projection.ArchivedAt.Valid {
			continue
		}
		present[uuidToString(projection.WorkspaceID)] = true
	}
	return present, nil
}

func progressWorkspaceList(workspaces []db.Workspace) []progressWorkspace {
	out := make([]progressWorkspace, 0, len(workspaces))
	for _, ws := range workspaces {
		out = append(out, progressWorkspace{ID: uuidToString(ws.ID), Name: ws.Name, Slug: ws.Slug})
	}
	return out
}

func matchProgressWorkspace(workspaces []db.Workspace, ref string) (db.Workspace, progressMatch) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return db.Workspace{}, progressMatchNone
	}
	if id, err := util.ParseUUID(ref); err == nil {
		want := util.UUIDToString(id)
		for _, ws := range workspaces {
			if util.UUIDToString(ws.ID) == want {
				return ws, progressMatchOK
			}
		}
		return db.Workspace{}, progressMatchNone
	}

	lower := strings.ToLower(ref)
	var exact []db.Workspace
	for _, ws := range workspaces {
		if strings.ToLower(ws.Slug) == lower || strings.ToLower(ws.Name) == lower {
			exact = append(exact, ws)
		}
	}
	if len(exact) == 1 {
		return exact[0], progressMatchOK
	}
	if len(exact) > 1 {
		return db.Workspace{}, progressMatchAmbiguous
	}

	var prefix []db.Workspace
	for _, ws := range workspaces {
		if strings.HasPrefix(strings.ToLower(ws.Slug), lower) || strings.HasPrefix(strings.ToLower(ws.Name), lower) {
			prefix = append(prefix, ws)
		}
	}
	if len(prefix) == 1 {
		return prefix[0], progressMatchOK
	}
	if len(prefix) > 1 {
		return db.Workspace{}, progressMatchAmbiguous
	}
	return db.Workspace{}, progressMatchNone
}
