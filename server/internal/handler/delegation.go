package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// ── Structured squad delegation ─────────────────────────────────────────────
//
// A leader agent delegates one child issue to one squad worker with an explicit
// goal/acceptance contract. The worker claims a run (which injects the brief),
// submits a result, and the leader accepts (closing the child) or rejects
// (re-queueing with a new revision). All state lives in squad_delegation;
// tasks are derived and fenced by delegation.fenced_at so a stale run cannot
// submit for a revision it never saw.

type delegationResponse struct {
	ID                  string  `json:"id"`
	WorkspaceID         string  `json:"workspace_id"`
	SquadID             string  `json:"squad_id"`
	ParentIssueID       string  `json:"parent_issue_id"`
	ChildIssueID        string  `json:"child_issue_id"`
	LeaderAgentID       string  `json:"leader_agent_id"`
	WorkerAgentID       string  `json:"worker_agent_id"`
	LeaderTaskID        string  `json:"leader_task_id"`
	Goal                string  `json:"goal"`
	Input               string  `json:"input"`
	Acceptance          string  `json:"acceptance"`
	Boundary            string  `json:"boundary"`
	Status              string  `json:"status"`
	Revision            int64   `json:"revision"`
	FencedAt            string  `json:"fenced_at"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
	AckedAt             *string `json:"acked_at,omitempty"`
	SubmittedAt         *string `json:"submitted_at,omitempty"`
	AcceptedAt          *string `json:"accepted_at,omitempty"`
	CancelledAt         *string `json:"cancelled_at,omitempty"`
	CurrentSubmissionID string  `json:"current_submission_id,omitempty"`
}

type delegationSubmissionResponse struct {
	ID                string  `json:"id"`
	DelegationID      string  `json:"delegation_id"`
	Revision          int64   `json:"revision"`
	Status            string  `json:"status"`
	Summary           string  `json:"summary"`
	CommentID         string  `json:"comment_id,omitempty"`
	SubmittedByTaskID string  `json:"submitted_by_task_id"`
	WorkerAgentID     string  `json:"worker_agent_id"`
	ClientRequestID   string  `json:"client_request_id,omitempty"`
	CreatedAt         string  `json:"created_at"`
	DecidedAt         *string `json:"decided_at,omitempty"`
	DecidedByTaskID   string  `json:"decided_by_task_id,omitempty"`
	DecisionNote      string  `json:"decision_note"`
}

func delegationToResponse(d db.SquadDelegation) delegationResponse {
	return delegationResponse{
		ID:                  uuidToString(d.ID),
		WorkspaceID:         uuidToString(d.WorkspaceID),
		SquadID:             uuidToString(d.SquadID),
		ParentIssueID:       uuidToString(d.ParentIssueID),
		ChildIssueID:        uuidToString(d.ChildIssueID),
		LeaderAgentID:       uuidToString(d.LeaderAgentID),
		WorkerAgentID:       uuidToString(d.WorkerAgentID),
		LeaderTaskID:        uuidToString(d.LeaderTaskID),
		Goal:                d.Goal,
		Input:               d.Input,
		Acceptance:          d.Acceptance,
		Boundary:            d.Boundary,
		Status:              d.Status,
		Revision:            d.Revision,
		FencedAt:            timestampToString(d.FencedAt),
		CreatedAt:           timestampToString(d.CreatedAt),
		UpdatedAt:           timestampToString(d.UpdatedAt),
		AckedAt:             timestampToPtr(d.AckedAt),
		SubmittedAt:         timestampToPtr(d.SubmittedAt),
		AcceptedAt:          timestampToPtr(d.AcceptedAt),
		CancelledAt:         timestampToPtr(d.CancelledAt),
		CurrentSubmissionID: uuidToString(d.CurrentSubmissionID),
	}
}

func delegationSubmissionToResponse(s db.SquadDelegationSubmission) delegationSubmissionResponse {
	return delegationSubmissionResponse{
		ID:                uuidToString(s.ID),
		DelegationID:      uuidToString(s.DelegationID),
		Revision:          s.Revision,
		Status:            s.Status,
		Summary:           s.Summary,
		CommentID:         uuidToString(s.CommentID),
		SubmittedByTaskID: uuidToString(s.SubmittedByTaskID),
		WorkerAgentID:     uuidToString(s.WorkerAgentID),
		ClientRequestID:   s.ClientRequestID.String,
		CreatedAt:         timestampToString(s.CreatedAt),
		DecidedAt:         timestampToPtr(s.DecidedAt),
		DecidedByTaskID:   uuidToString(s.DecidedByTaskID),
		DecisionNote:      s.DecisionNote,
	}
}

func (h *Handler) delegationPayload(ctx context.Context, d db.SquadDelegation) map[string]any {
	payload := map[string]any{"delegation": delegationToResponse(d)}
	if child, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
		ID:          d.ChildIssueID,
		WorkspaceID: d.WorkspaceID,
	}); err == nil {
		prefix := h.getIssuePrefix(ctx, d.WorkspaceID)
		payload["child_issue"] = issueToResponse(child, prefix)
	}
	return payload
}

// requireSquadLeaderTask is the shared authority check for every leader-only
// delegation action. It mirrors RecordSquadLeaderEvaluation: task provenance
// first, then the live leader identity, so a leader rotated away mid-run cannot
// keep delegating or accepting.
func (h *Handler) requireSquadLeaderTask(w http.ResponseWriter, r *http.Request, issue db.Issue) (db.AgentTaskQueue, db.Squad, bool) {
	workspaceID := uuidToString(issue.WorkspaceID)
	userID := requestUserID(r)
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	if actorType != "agent" {
		writeError(w, http.StatusForbidden, "only the squad leader agent can manage delegations")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	taskID := r.Header.Get("X-Task-ID")
	taskUUID, ok := parseUUIDOrBadRequest(w, taskID, "task id")
	if !ok {
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	task, err := h.Queries.GetAgentTaskInWorkspace(r.Context(), db.GetAgentTaskInWorkspaceParams{
		ID:          taskUUID,
		WorkspaceID: issue.WorkspaceID,
	})
	if err != nil || !task.IssueID.Valid {
		writeError(w, http.StatusBadRequest, "task does not belong to issue")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	if !task.AgentID.Valid || actorID != uuidToString(task.AgentID) {
		writeError(w, http.StatusForbidden, "only the squad leader agent can manage delegations")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	if uuidToString(task.IssueID) != uuidToString(issue.ID) {
		writeError(w, http.StatusBadRequest, "task does not belong to issue")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	if !task.IsLeaderTask {
		writeError(w, http.StatusBadRequest, "task is not a squad leader task")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	if !task.SquadID.Valid {
		writeError(w, http.StatusBadRequest, "leader task has no squad_id")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	squad, err := h.Queries.GetSquadInWorkspace(r.Context(), db.GetSquadInWorkspaceParams{
		ID:          task.SquadID,
		WorkspaceID: issue.WorkspaceID,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "squad not found")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	if actorID != uuidToString(squad.LeaderID) {
		writeError(w, http.StatusForbidden, "only the squad leader agent can manage delegations")
		return db.AgentTaskQueue{}, db.Squad{}, false
	}
	return task, squad, true
}

// loadDelegationAndParent resolves the delegation from the URL and applies the
// caller's issue visibility to its parent. Every /api/delegations/{id} route
// shares this so a foreign-workspace id reads as 404, not as a conflict.
func (h *Handler) loadDelegationAndParent(w http.ResponseWriter, r *http.Request) (db.SquadDelegation, db.Issue, bool) {
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeError(w, http.StatusBadRequest, "workspace_id is required")
		return db.SquadDelegation{}, db.Issue{}, false
	}
	wsUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workspace_id")
		return db.SquadDelegation{}, db.Issue{}, false
	}
	delegationID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "delegationId"), "delegation id")
	if !ok {
		return db.SquadDelegation{}, db.Issue{}, false
	}
	del, err := h.Delegations.Get(r.Context(), wsUUID, delegationID)
	if errors.Is(err, service.ErrDelegationNotFound) {
		writeError(w, http.StatusNotFound, "delegation not found")
		return db.SquadDelegation{}, db.Issue{}, false
	}
	if err != nil {
		slog.Error("load delegation failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to load delegation")
		return db.SquadDelegation{}, db.Issue{}, false
	}
	parent, ok := h.loadIssueForUser(w, r, uuidToString(del.ParentIssueID))
	if !ok {
		return db.SquadDelegation{}, db.Issue{}, false
	}
	return del, parent, true
}

// requireDelegationSquad binds the delegation to the caller's own squad. Being
// the leader of *some* squad whose task runs on the parent issue is not enough:
// the delegation id is workspace-scoped, and another squad's leader must not be
// able to accept, reject or cancel work it never assigned.
func requireDelegationSquad(w http.ResponseWriter, del db.SquadDelegation, squad db.Squad) bool {
	if uuidToString(del.SquadID) != uuidToString(squad.ID) {
		writeError(w, http.StatusForbidden, "only this delegation's squad leader can manage it")
		return false
	}
	return true
}

func validDelegationText(w http.ResponseWriter, field, value string, minRunes, maxRunes int) bool {
	n := utf8.RuneCountInString(strings.TrimSpace(value))
	if n < minRunes || n > maxRunes {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s must be %d–%d characters", field, minRunes, maxRunes))
		return false
	}
	return true
}

// CreateDelegation is the leader's delegate call.
func (h *Handler) CreateDelegation(w http.ResponseWriter, r *http.Request) {
	parent, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	task, squad, ok := h.requireSquadLeaderTask(w, r, parent)
	if !ok {
		return
	}

	var req struct {
		ChildIssueID    string `json:"child_issue_id"`
		WorkerAgentID   string `json:"worker_agent_id"`
		Goal            string `json:"goal"`
		Input           string `json:"input"`
		Acceptance      string `json:"acceptance"`
		Boundary        string `json:"boundary"`
		ClientRequestID string `json:"client_request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validDelegationText(w, "goal", req.Goal, 1, 2000) ||
		!validDelegationText(w, "acceptance", req.Acceptance, 1, 2000) {
		return
	}
	goal := strings.TrimSpace(req.Goal)
	acceptance := strings.TrimSpace(req.Acceptance)
	if n := utf8.RuneCountInString(req.Input); n > 8000 {
		writeError(w, http.StatusBadRequest, "input must be at most 8000 characters")
		return
	}
	if n := utf8.RuneCountInString(req.Boundary); n > 4000 {
		writeError(w, http.StatusBadRequest, "boundary must be at most 4000 characters")
		return
	}
	if n := utf8.RuneCountInString(req.ClientRequestID); n > 200 {
		writeError(w, http.StatusBadRequest, "client_request_id must be at most 200 characters")
		return
	}

	childID, ok := parseUUIDOrBadRequest(w, req.ChildIssueID, "child_issue_id")
	if !ok {
		return
	}
	workerID, ok := parseUUIDOrBadRequest(w, req.WorkerAgentID, "worker_agent_id")
	if !ok {
		return
	}

	child, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{
		ID:          childID,
		WorkspaceID: parent.WorkspaceID,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "child issue not found")
		return
	}
	if !child.ParentIssueID.Valid || uuidToString(child.ParentIssueID) != uuidToString(parent.ID) {
		writeError(w, http.StatusBadRequest, "child_issue_id must be a sub-issue of this issue")
		return
	}
	if category := issuestatus.Category(r.Context(), h.Queries, child.WorkspaceID, child.Status); category == "done" || category == "closed" {
		writeError(w, http.StatusBadRequest, "child issue is already closed")
		return
	}
	if child.AssigneeID.Valid && uuidToString(child.AssigneeID) != uuidToString(workerID) {
		writeError(w, http.StatusConflict, "child issue is assigned to someone else")
		return
	}

	if active, err := h.Delegations.ActiveForChild(r.Context(), parent.WorkspaceID, child.ID); err == nil {
		// A retry of the same delegate call is answered by Create's dedupe path;
		// anything else targeting this child is a conflict.
		if active.DedupeKey != service.DelegationDedupeKey(req.ClientRequestID, child.ID, workerID, goal, acceptance) {
			writeError(w, http.StatusConflict, "child issue already has an active delegation")
			return
		}
	} else if !errors.Is(err, service.ErrDelegationNotFound) {
		slog.Error("load active delegation failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to check active delegation")
		return
	}

	if !h.squadHasAgentMember(r.Context(), squad.ID, workerID) {
		writeError(w, http.StatusBadRequest, "worker_agent_id is not an agent member of this squad")
		return
	}
	worker, err := h.Queries.GetAgent(r.Context(), workerID)
	if err != nil || worker.ArchivedAt.Valid {
		writeError(w, http.StatusBadRequest, "worker agent not found or archived")
		return
	}
	if !worker.RuntimeID.Valid {
		writeError(w, http.StatusBadRequest, "worker agent has no runtime")
		return
	}

	actorUserID := task.AccountableUserID
	if !actorUserID.Valid {
		actorUserID = task.OriginatorUserID
	}

	del, deduplicated, err := h.Delegations.Create(r.Context(), service.CreateDelegationInput{
		WorkspaceID:     parent.WorkspaceID,
		SquadID:         squad.ID,
		ParentIssueID:   parent.ID,
		ChildIssueID:    child.ID,
		LeaderAgentID:   task.AgentID,
		WorkerAgentID:   workerID,
		LeaderTaskID:    task.ID,
		Goal:            goal,
		Input:           strings.TrimSpace(req.Input),
		Acceptance:      acceptance,
		Boundary:        strings.TrimSpace(req.Boundary),
		ClientRequestID: strings.TrimSpace(req.ClientRequestID),
	})
	if service.IsActiveDelegationConflict(err) {
		writeError(w, http.StatusConflict, "child issue already has an active delegation")
		return
	}
	if errors.Is(err, service.ErrDelegationRetired) {
		writeError(w, http.StatusConflict, "the matching delegation already finished; pass a new client_request_id to delegate again")
		return
	}
	if err != nil {
		slog.Error("create delegation failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to create delegation")
		return
	}

	// Adopt an unassigned child so the issue page shows who is doing the work.
	// Loss races (rows=0) are not fatal: the task below still reaches the worker.
	if !child.AssigneeID.Valid {
		if assigned, err := h.Queries.AssignIssueToDelegationWorker(r.Context(), db.AssignIssueToDelegationWorkerParams{
			ID:            child.ID,
			WorkspaceID:   child.WorkspaceID,
			WorkerAgentID: workerID,
		}); err == nil {
			child = assigned
			h.publishAssignedChild(r.Context(), assigned, task.AgentID)
		}
	}

	if del.Status == "assigned" || del.Status == "acked" {
		if err := h.ensureDelegationWorkerTask(r.Context(), del, child, actorUserID); err != nil {
			slog.Error("delegation worker enqueue failed", append(logger.RequestAttrs(r),
				"delegation_id", uuidToString(del.ID), "error", err)...)
			writeError(w, http.StatusInternalServerError, "delegation created but the worker task could not be queued; retry the same call")
			return
		}
	}

	payload := h.delegationPayload(r.Context(), del)
	payload["deduplicated"] = deduplicated
	payload["child_issue"] = issueToResponse(child, h.getIssuePrefix(r.Context(), child.WorkspaceID))
	status := http.StatusCreated
	if deduplicated {
		status = http.StatusOK
	}
	writeJSON(w, status, payload)
}

// ListIssueDelegations lists delegations by parent issue.
func (h *Handler) ListIssueDelegations(w http.ResponseWriter, r *http.Request) {
	parent, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	switch status {
	case "", "assigned", "acked", "submitted", "accepted", "cancelled":
	default:
		writeError(w, http.StatusBadRequest, "invalid status filter")
		return
	}
	rows, err := h.Delegations.List(r.Context(), parent.WorkspaceID, parent.ID, status)
	if err != nil {
		slog.Error("list delegations failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list delegations")
		return
	}
	out := make([]delegationResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, delegationToResponse(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"delegations": out})
}

// GetDelegation returns one delegation plus its current submission.
func (h *Handler) GetDelegation(w http.ResponseWriter, r *http.Request) {
	del, _, ok := h.loadDelegationAndParent(w, r)
	if !ok {
		return
	}
	payload := h.delegationPayload(r.Context(), del)
	if del.CurrentSubmissionID.Valid {
		if sub, err := h.Queries.GetSquadDelegationSubmission(r.Context(), db.GetSquadDelegationSubmissionParams{
			ID:           del.CurrentSubmissionID,
			DelegationID: del.ID,
		}); err == nil {
			payload["submission"] = delegationSubmissionToResponse(sub)
		}
	}
	if rejected, found, err := h.Delegations.LatestRejection(r.Context(), del.ID); err == nil && found {
		payload["last_rejection"] = delegationSubmissionToResponse(rejected)
	}
	writeJSON(w, http.StatusOK, payload)
}

// SubmitDelegation is the worker's submit call.
func (h *Handler) SubmitDelegation(w http.ResponseWriter, r *http.Request) {
	del, parent, ok := h.loadDelegationAndParent(w, r)
	if !ok {
		return
	}

	workspaceID := uuidToString(del.WorkspaceID)
	userID := requestUserID(r)
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	if actorType != "agent" {
		writeError(w, http.StatusForbidden, "only the delegated worker agent can submit")
		return
	}
	taskID := r.Header.Get("X-Task-ID")
	taskUUID, ok := parseUUIDOrBadRequest(w, taskID, "task id")
	if !ok {
		return
	}
	task, err := h.Queries.GetAgentTaskInWorkspace(r.Context(), db.GetAgentTaskInWorkspaceParams{
		ID:          taskUUID,
		WorkspaceID: del.WorkspaceID,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "task does not belong to this delegation")
		return
	}
	if actorID != uuidToString(task.AgentID) || uuidToString(task.AgentID) != uuidToString(del.WorkerAgentID) ||
		uuidToString(task.IssueID) != uuidToString(del.ChildIssueID) {
		writeError(w, http.StatusForbidden, "only the delegated worker agent can submit")
		return
	}

	var req struct {
		Summary         string `json:"summary"`
		CommentID       string `json:"comment_id"`
		ClientRequestID string `json:"client_request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validDelegationText(w, "summary", req.Summary, 1, 2000) {
		return
	}
	if n := utf8.RuneCountInString(req.ClientRequestID); n > 200 {
		writeError(w, http.StatusBadRequest, "client_request_id must be at most 200 characters")
		return
	}
	var commentID pgtype.UUID
	if strings.TrimSpace(req.CommentID) != "" {
		parsed, ok := parseUUIDOrBadRequest(w, req.CommentID, "comment_id")
		if !ok {
			return
		}
		comment, err := h.Queries.GetCommentInWorkspace(r.Context(), db.GetCommentInWorkspaceParams{
			ID:          parsed,
			WorkspaceID: del.WorkspaceID,
		})
		if err != nil || uuidToString(comment.IssueID) != uuidToString(del.ChildIssueID) {
			writeError(w, http.StatusBadRequest, "comment_id must be a comment on the delegated issue")
			return
		}
		commentID = parsed
	}

	result, err := h.Delegations.Submit(r.Context(), service.SubmitDelegationInput{
		WorkspaceID:     del.WorkspaceID,
		DelegationID:    del.ID,
		TaskID:          task.ID,
		Summary:         strings.TrimSpace(req.Summary),
		CommentID:       commentID,
		ClientRequestID: strings.TrimSpace(req.ClientRequestID),
	})
	switch {
	case err == nil:
	case errors.Is(err, service.ErrDelegationTaskFenced):
		writeError(w, http.StatusConflict, "this run predates the current delegation revision; wait for the new assignment")
		return
	case errors.Is(err, service.ErrDelegationTaskMismatch):
		writeError(w, http.StatusForbidden, "task does not belong to this delegation")
		return
	case errors.Is(err, service.ErrDelegationSubmitted):
		h.writeOpenSubmissionConflict(w, r, del)
		return
	case errors.Is(err, service.ErrDelegationClientIDTaken):
		writeError(w, http.StatusConflict, "client_request_id was already used by a decided submission; use a new id")
		return
	case errors.Is(err, service.ErrDelegationNotFound):
		writeError(w, http.StatusNotFound, "delegation not found")
		return
	case errors.Is(err, service.ErrDelegationConflict):
		writeError(w, http.StatusConflict, "delegation state changed; reload and retry")
		return
	default:
		slog.Error("delegation submit failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to submit delegation")
		return
	}

	if !result.Replayed {
		actorUserID := task.AccountableUserID
		if !actorUserID.Valid {
			actorUserID = task.OriginatorUserID
		}
		h.wakeLeaderForSubmission(r.Context(), result.Delegation, result.Submission, parent, actorUserID)
	}

	payload := h.delegationPayload(r.Context(), result.Delegation)
	payload["submission"] = delegationSubmissionToResponse(result.Submission)
	payload["deduplicated"] = result.Replayed
	writeJSON(w, http.StatusOK, payload)
}

func (h *Handler) writeOpenSubmissionConflict(w http.ResponseWriter, r *http.Request, del db.SquadDelegation) {
	payload := map[string]any{"error": "delegation already has an open submission"}
	if sub, err := h.Queries.GetOpenSquadDelegationSubmission(r.Context(), del.ID); err == nil {
		payload["submission"] = delegationSubmissionToResponse(sub)
		payload["submission_id"] = uuidToString(sub.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(payload)
}

// AcceptDelegation accepts the current submission and closes the child issue.
func (h *Handler) AcceptDelegation(w http.ResponseWriter, r *http.Request) {
	del, parent, ok := h.loadDelegationAndParent(w, r)
	if !ok {
		return
	}
	task, squad, ok := h.requireSquadLeaderTask(w, r, parent)
	if !ok {
		return
	}
	if !requireDelegationSquad(w, del, squad) {
		return
	}
	var req struct {
		SubmissionID string `json:"submission_id"`
		Note         string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if n := utf8.RuneCountInString(req.Note); n > 2000 {
		writeError(w, http.StatusBadRequest, "note must be at most 2000 characters")
		return
	}
	submissionID, ok := parseUUIDOrBadRequest(w, req.SubmissionID, "submission_id")
	if !ok {
		return
	}

	result, err := h.Delegations.Accept(r.Context(), service.AcceptDelegationInput{
		WorkspaceID:   del.WorkspaceID,
		DelegationID:  del.ID,
		SubmissionID:  submissionID,
		DeciderTaskID: task.ID,
		Note:          strings.TrimSpace(req.Note),
	})
	switch {
	case err == nil:
	case errors.Is(err, service.ErrDelegationChildClosed):
		writeError(w, http.StatusConflict, "delegated issue was cancelled; reopen it before accepting")
		return
	case errors.Is(err, service.ErrDelegationChildChanged):
		writeError(w, http.StatusConflict, "delegated issue changed concurrently; reload and retry")
		return
	case errors.Is(err, service.ErrDelegationConflict):
		writeError(w, http.StatusConflict, "submission is not the current open submission")
		return
	case errors.Is(err, service.ErrDelegationNotFound):
		writeError(w, http.StatusNotFound, "delegation or submission not found")
		return
	default:
		slog.Error("delegation accept failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to accept delegation")
		return
	}

	if !result.Replayed {
		h.afterDelegationChildClosed(r.Context(), result)
	}

	payload := h.delegationPayload(r.Context(), result.Delegation)
	payload["submission"] = delegationSubmissionToResponse(result.Submission)
	payload["deduplicated"] = result.Replayed
	writeJSON(w, http.StatusOK, payload)
}

func (h *Handler) afterDelegationChildClosed(ctx context.Context, result service.AcceptDelegationResult) {
	if len(result.CancelledWakeups) > 0 {
		h.broadcastCancelledWakeups(ctx, result.ChildIssue.WorkspaceID, result.CancelledWakeups)
	}
	if !result.ClosedChild {
		return
	}
	prefix := h.getIssuePrefix(ctx, result.ChildIssue.WorkspaceID)
	resp := issueToResponse(result.ChildIssue, prefix)
	h.fillStatusCategory(ctx, result.ChildIssue.WorkspaceID, &resp)
	h.publish(protocol.EventIssueUpdated, uuidToString(result.ChildIssue.WorkspaceID), "system", "", map[string]any{
		"issue":          resp,
		"status_changed": true,
		"prev_status":    result.PrevStatus,
		"source":         "delegation_accept",
	})
	if result.ChildIssue.ParentIssueID.Valid {
		h.processChildEvents(ctx, result.ChildIssue.ParentIssueID)
	}
}

// RejectDelegation sends the delegation back for another revision.
func (h *Handler) RejectDelegation(w http.ResponseWriter, r *http.Request) {
	del, parent, ok := h.loadDelegationAndParent(w, r)
	if !ok {
		return
	}
	task, squad, ok := h.requireSquadLeaderTask(w, r, parent)
	if !ok {
		return
	}
	if !requireDelegationSquad(w, del, squad) {
		return
	}
	var req struct {
		SubmissionID string `json:"submission_id"`
		Reason       string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validDelegationText(w, "reason", req.Reason, 1, 2000) {
		return
	}
	submissionID, ok := parseUUIDOrBadRequest(w, req.SubmissionID, "submission_id")
	if !ok {
		return
	}

	result, err := h.Delegations.Reject(r.Context(), service.RejectDelegationInput{
		WorkspaceID:   del.WorkspaceID,
		DelegationID:  del.ID,
		SubmissionID:  submissionID,
		DeciderTaskID: task.ID,
		Reason:        strings.TrimSpace(req.Reason),
	})
	switch {
	case err == nil:
	case errors.Is(err, service.ErrDelegationConflict):
		writeError(w, http.StatusConflict, "submission is not the current open submission")
		return
	case errors.Is(err, service.ErrDelegationNotFound):
		writeError(w, http.StatusNotFound, "delegation or submission not found")
		return
	default:
		slog.Error("delegation reject failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to reject delegation")
		return
	}

	if !result.Replayed {
		actorUserID := task.AccountableUserID
		if !actorUserID.Valid {
			actorUserID = task.OriginatorUserID
		}
		h.requeueWorkerAfterReject(r.Context(), result.Delegation, actorUserID)
	}

	payload := h.delegationPayload(r.Context(), result.Delegation)
	payload["submission"] = delegationSubmissionToResponse(result.Submission)
	payload["deduplicated"] = result.Replayed
	writeJSON(w, http.StatusOK, payload)
}

// CancelDelegation retires an active delegation and stops its pending worker
// runs. A running run is left alone; the revision fence stops it submitting.
func (h *Handler) CancelDelegation(w http.ResponseWriter, r *http.Request) {
	del, parent, ok := h.loadDelegationAndParent(w, r)
	if !ok {
		return
	}
	_, squad, ok := h.requireSquadLeaderTask(w, r, parent)
	if !ok {
		return
	}
	if !requireDelegationSquad(w, del, squad) {
		return
	}

	cancelled, replayed, err := h.Delegations.Cancel(r.Context(), del.WorkspaceID, del.ID)
	switch {
	case err == nil:
	case errors.Is(err, service.ErrDelegationConflict):
		writeError(w, http.StatusConflict, "accepted delegations cannot be cancelled")
		return
	case errors.Is(err, service.ErrDelegationNotFound):
		writeError(w, http.StatusNotFound, "delegation not found")
		return
	default:
		slog.Error("delegation cancel failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to cancel delegation")
		return
	}

	if !replayed {
		h.cancelDelegationWorkerTasks(r.Context(), cancelled)
	}

	payload := h.delegationPayload(r.Context(), cancelled)
	payload["deduplicated"] = replayed
	writeJSON(w, http.StatusOK, payload)
}

// ensureDelegationWorkerTask gives the worker exactly one pending run. The
// claim path injects the brief, so reusing an existing queued row is correct.
func (h *Handler) ensureDelegationWorkerTask(ctx context.Context, del db.SquadDelegation, child db.Issue, actorUserID pgtype.UUID) error {
	// A pending run created before this delegation/revision was fenced cannot
	// submit for the current revision, so it must not keep the slot. Newer
	// pending rows (a coalesced trigger from after the fence) are kept.
	cancelled, err := h.Queries.CancelPendingTasksBeforeFence(ctx, db.CancelPendingTasksBeforeFenceParams{
		IssueID: child.ID,
		AgentID: del.WorkerAgentID,
		Fence:   del.FencedAt,
	})
	if err != nil {
		return err
	}
	if len(cancelled) > 0 {
		h.broadcastCancelledWakeups(ctx, del.WorkspaceID, cancelled)
	}
	has, err := h.Queries.HasPendingTaskForIssueAndAgent(ctx, db.HasPendingTaskForIssueAndAgentParams{
		IssueID: child.ID,
		AgentID: del.WorkerAgentID,
	})
	if err != nil {
		return err
	}
	if has {
		return nil
	}
	_, err = h.TaskService.EnqueueTaskForDelegation(ctx, child, del.WorkerAgentID, actorUserID)
	if errors.Is(err, service.ErrDuplicatePendingTask) {
		return nil
	}
	return err
}

// requeueWorkerAfterReject retires only tasks older than the new fence, then
// queues a fresh run. A task enqueued after the fence is either the new run or
// an unrelated newer trigger and must survive.
func (h *Handler) requeueWorkerAfterReject(ctx context.Context, del db.SquadDelegation, actorUserID pgtype.UUID) {
	child, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
		ID:          del.ChildIssueID,
		WorkspaceID: del.WorkspaceID,
	})
	if err != nil {
		slog.Warn("delegation reject: reload child failed",
			"delegation_id", uuidToString(del.ID), "error", err)
		return
	}
	if err := h.ensureDelegationWorkerTask(ctx, del, child, actorUserID); err != nil {
		slog.Error("delegation reject: re-enqueue worker failed",
			"delegation_id", uuidToString(del.ID), "error", err)
	}
}

func (h *Handler) cancelDelegationWorkerTasks(ctx context.Context, del db.SquadDelegation) {
	cancelled, err := h.Queries.CancelPendingTasksByIssueAndAgent(ctx, db.CancelPendingTasksByIssueAndAgentParams{
		IssueID: del.ChildIssueID,
		AgentID: del.WorkerAgentID,
	})
	if err != nil {
		slog.Warn("delegation cancel: cancel worker tasks failed",
			"delegation_id", uuidToString(del.ID), "error", err)
		return
	}
	if len(cancelled) > 0 {
		h.broadcastCancelledWakeups(ctx, del.WorkspaceID, cancelled)
	}
}

// wakeLeaderForSubmission enqueues the leader run that reviews the submission.
// When a pending leader task already exists the note is folded into it; a
// dispatched leader run simply sees the submission on its next turn.
func (h *Handler) wakeLeaderForSubmission(ctx context.Context, del db.SquadDelegation, sub db.SquadDelegationSubmission, parent db.Issue, actorUserID pgtype.UUID) {
	workerName := uuidToString(del.WorkerAgentID)
	if worker, err := h.Queries.GetAgent(ctx, del.WorkerAgentID); err == nil {
		workerName = worker.Name
	}
	childLabel := uuidToString(del.ChildIssueID)
	if child, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
		ID:          del.ChildIssueID,
		WorkspaceID: del.WorkspaceID,
	}); err == nil {
		childLabel = fmt.Sprintf("%s %q", h.getIssuePrefix(ctx, del.WorkspaceID), child.Title)
	}
	note := fmt.Sprintf(`Structured delegation submission received.
- Delegation: %s (revision %d)
- Sub-issue: %s
- Worker: %s
- Submission: %s

Summary:
%s

Decide with:
  multica squad delegation accept %s --submission %s [--note "..."]
  multica squad delegation reject %s --submission %s --reason "..."

Accept closes the sub-issue automatically. Do not @mention the worker to report back; the delegation protocol carries the decision.`,
		uuidToString(del.ID), del.Revision, childLabel, workerName, uuidToString(sub.ID), sub.Summary,
		uuidToString(del.ID), uuidToString(sub.ID), uuidToString(del.ID), uuidToString(sub.ID))

	_, err := h.TaskService.EnqueueTaskForSquadLeaderWithHandoff(ctx, parent, del.LeaderAgentID, del.SquadID, note, actorUserID)
	if err == nil {
		return
	}
	if !errors.Is(err, service.ErrDuplicatePendingTask) {
		slog.Warn("delegation submit: leader wakeup failed",
			"delegation_id", uuidToString(del.ID), "error", err)
		return
	}
	rows, err := h.Queries.AppendTaskHandoffNote(ctx, db.AppendTaskHandoffNoteParams{
		IssueID:        parent.ID,
		AgentID:        del.LeaderAgentID,
		Note:           pgtype.Text{String: note, Valid: true},
		TriggerSummary: pgtype.Text{String: "Delegation submission " + uuidToString(sub.ID), Valid: true},
	})
	if err != nil {
		slog.Warn("delegation submit: append leader handoff note failed",
			"delegation_id", uuidToString(del.ID), "error", err)
		return
	}
	if rows == 0 {
		slog.Debug("delegation submit: leader task already dispatched; note rides the next run",
			"delegation_id", uuidToString(del.ID))
	}
}

func (h *Handler) publishAssignedChild(ctx context.Context, child db.Issue, leaderAgentID pgtype.UUID) {
	prefix := h.getIssuePrefix(ctx, child.WorkspaceID)
	resp := issueToResponse(child, prefix)
	h.fillStatusCategory(ctx, child.WorkspaceID, &resp)
	h.publish(protocol.EventIssueUpdated, uuidToString(child.WorkspaceID), "agent", uuidToString(leaderAgentID), map[string]any{
		"issue":  resp,
		"source": "delegation_create",
	})
}

func (h *Handler) squadHasAgentMember(ctx context.Context, squadID, agentID pgtype.UUID) bool {
	members, err := h.Queries.ListSquadMembers(ctx, squadID)
	if err != nil {
		slog.Warn("load squad members failed", "squad_id", uuidToString(squadID), "error", err)
		return false
	}
	for _, m := range members {
		if m.MemberType == "agent" && uuidToString(m.MemberID) == uuidToString(agentID) {
			return true
		}
	}
	return false
}
