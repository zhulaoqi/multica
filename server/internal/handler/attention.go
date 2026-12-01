package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ── HITL attention ──────────────────────────────────────────────────────────
//
// A running agent asks one human a structured question. The human answers from
// the inbox, which wakes the agent with the answer; if nobody answers in time,
// the timeout sweep wakes the agent to decide for itself and optionally
// notifies an escalation target.

type attentionResponse struct {
	ID              string   `json:"id"`
	WorkspaceID     string   `json:"workspace_id"`
	IssueID         string   `json:"issue_id"`
	TaskID          string   `json:"task_id"`
	AgentID         string   `json:"agent_id"`
	RecipientID     string   `json:"recipient_id"`
	Question        string   `json:"question"`
	Options         []string `json:"options"`
	Status          string   `json:"status"`
	Answer          string   `json:"answer,omitempty"`
	AnsweredBy      string   `json:"answered_by,omitempty"`
	EscalateTo      string   `json:"escalate_to,omitempty"`
	ClientRequestID string   `json:"client_request_id,omitempty"`
	ExpiresAt       string   `json:"expires_at"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
	AnsweredAt      *string  `json:"answered_at,omitempty"`
	TimedOutAt      *string  `json:"timed_out_at,omitempty"`
	CancelledAt     *string  `json:"cancelled_at,omitempty"`
}

func attentionToResponse(request db.AttentionRequest) attentionResponse {
	options := []string{}
	if len(request.Options) > 0 {
		if err := json.Unmarshal(request.Options, &options); err != nil {
			options = []string{}
		}
	}
	return attentionResponse{
		ID:              uuidToString(request.ID),
		WorkspaceID:     uuidToString(request.WorkspaceID),
		IssueID:         uuidToString(request.IssueID),
		TaskID:          uuidToString(request.TaskID),
		AgentID:         uuidToString(request.AgentID),
		RecipientID:     uuidToString(request.RecipientID),
		Question:        request.Question,
		Options:         options,
		Status:          request.Status,
		Answer:          textToString(request.Answer),
		AnsweredBy:      uuidToString(request.AnsweredBy),
		EscalateTo:      uuidToString(request.EscalateTo),
		ClientRequestID: textToString(request.ClientRequestID),
		ExpiresAt:       timestampToString(request.ExpiresAt),
		CreatedAt:       timestampToString(request.CreatedAt),
		UpdatedAt:       timestampToString(request.UpdatedAt),
		AnsweredAt:      timestampToPtr(request.AnsweredAt),
		TimedOutAt:      timestampToPtr(request.TimedOutAt),
		CancelledAt:     timestampToPtr(request.CancelledAt),
	}
}

func textToString(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}

func isAttentionStatus(status string) bool {
	switch status {
	case "", service.AttentionStatusOpen, service.AttentionStatusAnswered,
		service.AttentionStatusTimedOut, service.AttentionStatusCancelled:
		return true
	}
	return false
}

// AskAttention is the agent's structured question. It requires the calling
// task to still be running so a finished process cannot ask on the issue's
// behalf.
func (h *Handler) AskAttention(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
	if !ok {
		return
	}
	taskUUID, ok := parseUUIDOrBadRequest(w, r.Header.Get("X-Task-ID"), "task id")
	if !ok {
		return
	}
	task, err := h.Queries.GetAgentTaskInWorkspace(r.Context(), db.GetAgentTaskInWorkspaceParams{
		ID:          taskUUID,
		WorkspaceID: wsUUID,
	})
	if err != nil || !task.IssueID.Valid {
		writeError(w, http.StatusBadRequest, "task does not belong to this workspace")
		return
	}
	actorType, actorID := h.resolveActor(r, requestUserID(r), workspaceID)
	if actorType != "agent" || actorID != uuidToString(task.AgentID) {
		writeError(w, http.StatusForbidden, "only the task's agent can ask for attention")
		return
	}
	if task.Status != "running" {
		writeError(w, http.StatusConflict, "attention can only be requested from a running task")
		return
	}
	issue, ok := h.loadIssueForUser(w, r, uuidToString(task.IssueID))
	if !ok {
		return
	}

	var body struct {
		IssueID         string   `json:"issue_id"`
		Question        string   `json:"question"`
		Options         []string `json:"options"`
		TimeoutSeconds  int64    `json:"timeout_seconds"`
		RecipientID     string   `json:"recipient_id"`
		EscalateTo      string   `json:"escalate_to"`
		ClientRequestID string   `json:"client_request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.IssueID != "" && body.IssueID != uuidToString(issue.ID) {
		writeError(w, http.StatusBadRequest, "issue_id must match the running task's issue")
		return
	}
	if body.TimeoutSeconds < 0 || body.TimeoutSeconds > int64(service.AttentionTimeoutMax/time.Second) {
		writeError(w, http.StatusBadRequest, "timeout_seconds must be between 60 and 604800")
		return
	}
	recipientID, ok := parseOptionalUUID(w, body.RecipientID, "recipient_id")
	if !ok {
		return
	}
	escalateTo, ok := parseOptionalUUID(w, body.EscalateTo, "escalate_to")
	if !ok {
		return
	}
	agent, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{
		ID:          task.AgentID,
		WorkspaceID: wsUUID,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "agent not found")
		return
	}

	result, err := h.Attention.Ask(r.Context(), service.AttentionAskInput{
		WorkspaceID:     wsUUID,
		Issue:           issue,
		Agent:           agent,
		TaskID:          task.ID,
		Question:        body.Question,
		Options:         body.Options,
		Timeout:         time.Duration(body.TimeoutSeconds) * time.Second,
		RecipientID:     recipientID,
		EscalateTo:      escalateTo,
		ClientRequestID: body.ClientRequestID,
	})
	if err != nil {
		switch {
		case errors.Is(err, service.ErrAttentionInvalidQuestion):
			writeError(w, http.StatusBadRequest, "question must be 1–2000 characters")
		case errors.Is(err, service.ErrAttentionInvalidOptions):
			writeError(w, http.StatusBadRequest, "at most 10 options of 1–200 characters")
		case errors.Is(err, service.ErrAttentionInvalidTimeout):
			writeError(w, http.StatusBadRequest, "timeout_seconds must be between 60 and 604800")
		case errors.Is(err, service.ErrAttentionRecipient):
			writeError(w, http.StatusBadRequest, "recipient must be a workspace member who can invoke this agent")
		case errors.Is(err, service.ErrAttentionNoRecipient):
			writeError(w, http.StatusBadRequest, "no eligible recipient; pass an explicit recipient_id")
		default:
			slog.Error("ask attention failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to create attention request")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"attention":     attentionToResponse(result.Request),
		"inbox_item_id": uuidToString(result.InboxItemID),
		"created":       result.Created,
	})
}

func parseOptionalUUID(w http.ResponseWriter, raw, field string) (pgtype.UUID, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return pgtype.UUID{}, true
	}
	return parseUUIDOrBadRequest(w, trimmed, field)
}

func (h *Handler) GetAttentionRequest(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
	if !ok {
		return
	}
	attentionID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "attentionId"), "attention id")
	if !ok {
		return
	}
	request, err := h.Attention.Get(r.Context(), wsUUID, attentionID)
	if err != nil {
		if errors.Is(err, service.ErrAttentionNotFound) {
			writeError(w, http.StatusNotFound, "attention request not found")
			return
		}
		slog.Error("load attention request failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to load attention request")
		return
	}
	if _, ok := h.loadIssueForUser(w, r, uuidToString(request.IssueID)); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attention": attentionToResponse(request)})
}

// ListAttentionRequests shows the caller their own pending work: an agent sees
// requests it asked, a member sees requests addressed to them unless an issue
// filter narrows it.
func (h *Handler) ListAttentionRequests(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
	if !ok {
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if !isAttentionStatus(status) {
		writeError(w, http.StatusBadRequest, "status must be open, answered, timed_out or cancelled")
		return
	}
	params := service.AttentionListParams{WorkspaceID: wsUUID, Status: status}

	if rawIssueID := strings.TrimSpace(r.URL.Query().Get("issue_id")); rawIssueID != "" {
		issue, ok := h.loadIssueForUser(w, r, rawIssueID)
		if !ok {
			return
		}
		params.IssueID = issue.ID
	}

	actorType, actorID := h.resolveActor(r, requestUserID(r), workspaceID)
	if actorType == "agent" {
		agentUUID, err := util.ParseUUID(actorID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid agent id")
			return
		}
		params.AgentID = agentUUID
	} else if !params.IssueID.Valid {
		userUUID, err := util.ParseUUID(requestUserID(r))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "user not authenticated")
			return
		}
		params.RecipientID = userUUID
	}

	rows, err := h.Attention.List(r.Context(), params)
	if err != nil {
		slog.Error("list attention requests failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list attention requests")
		return
	}
	out := make([]attentionResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, attentionToResponse(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"attention_requests": out})
}

// AnswerAttention is the human side: chosen option or free text. The answer
// settles the request and wakes the asking agent.
func (h *Handler) AnswerAttention(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
	if !ok {
		return
	}
	attentionID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "attentionId"), "attention id")
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	userUUID, err := util.ParseUUID(userID)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "user not authenticated")
		return
	}
	request, err := h.Attention.Get(r.Context(), wsUUID, attentionID)
	if err != nil {
		if errors.Is(err, service.ErrAttentionNotFound) {
			writeError(w, http.StatusNotFound, "attention request not found")
			return
		}
		slog.Error("load attention request failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to load attention request")
		return
	}
	if _, ok := h.loadIssueForUser(w, r, uuidToString(request.IssueID)); !ok {
		return
	}

	var body struct {
		Answer string `json:"answer"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	updated, wakeup, err := h.Attention.Answer(r.Context(), service.AttentionAnswerInput{
		WorkspaceID: wsUUID,
		ID:          attentionID,
		AnsweredBy:  userUUID,
		Answer:      body.Answer,
	})
	if err != nil {
		switch {
		case errors.Is(err, service.ErrAttentionNotFound):
			writeError(w, http.StatusNotFound, "attention request not found")
		case errors.Is(err, service.ErrAttentionForbidden):
			writeError(w, http.StatusForbidden, "only the recipient can answer this attention request")
		case errors.Is(err, service.ErrAttentionNotOpen):
			writeError(w, http.StatusConflict, "attention request is no longer open")
		case errors.Is(err, service.ErrAttentionExpired):
			writeError(w, http.StatusConflict, "attention request has expired")
		case errors.Is(err, service.ErrAttentionInvalidAnswer):
			writeError(w, http.StatusBadRequest, "answer must be one of the options or 1–4000 characters")
		default:
			slog.Error("answer attention failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to answer attention request")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"attention": attentionToResponse(updated),
		"wakeup_id": uuidToString(wakeup.ID),
	})
}

// CancelAttention lets the asking agent withdraw its own request.
func (h *Handler) CancelAttention(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
	if !ok {
		return
	}
	attentionID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "attentionId"), "attention id")
	if !ok {
		return
	}
	actorType, actorID := h.resolveActor(r, requestUserID(r), workspaceID)
	if actorType != "agent" {
		writeError(w, http.StatusForbidden, "only the asking agent can cancel an attention request")
		return
	}
	agentUUID, err := util.ParseUUID(actorID)
	if err != nil {
		writeError(w, http.StatusForbidden, "only the asking agent can cancel an attention request")
		return
	}
	updated, err := h.Attention.Cancel(r.Context(), wsUUID, attentionID, agentUUID)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrAttentionNotFound):
			writeError(w, http.StatusNotFound, "attention request not found")
		case errors.Is(err, service.ErrAttentionForbidden):
			writeError(w, http.StatusForbidden, "only the asking agent can cancel an attention request")
		case errors.Is(err, service.ErrAttentionNotOpen):
			writeError(w, http.StatusConflict, "attention request is no longer open")
		default:
			slog.Error("cancel attention failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to cancel attention request")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attention": attentionToResponse(updated)})
}
