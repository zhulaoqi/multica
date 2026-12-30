package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) GetIssueDelivery(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if h.Delivery == nil {
		writeJSON(w, http.StatusOK, service.DeliveryView{Digest: []service.DigestEntry{}})
		return
	}
	view, err := h.Delivery.View(r.Context(), issue)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load delivery")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) PlanIssueDelivery(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if h.Delivery == nil {
		writeError(w, http.StatusConflict, "delivery planning is unavailable")
		return
	}
	actor, err := util.ParseUUID(userID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user")
		return
	}
	input, err := h.deliveryRetryInput(r, issue, actor)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err := h.Delivery.Apply(r.Context(), input); err != nil {
		writeError(w, http.StatusConflict, "还没开始")
		return
	}
	view, err := h.Delivery.View(r.Context(), issue)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load delivery")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) RetryIssueDelivery(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if h.Delivery == nil {
		writeError(w, http.StatusConflict, "delivery planning is unavailable")
		return
	}
	actor, err := util.ParseUUID(userID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user")
		return
	}
	input, err := h.deliveryRetryInput(r, issue, actor)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err := h.Delivery.Retry(r.Context(), input); err != nil {
		writeError(w, http.StatusConflict, "还没开始")
		return
	}
	view, err := h.Delivery.View(r.Context(), issue)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load delivery")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) deliveryRetryInput(r *http.Request, issue db.Issue, actor pgtype.UUID) (service.DeliveryApplyInput, error) {
	input := service.DeliveryApplyInput{Issue: issue, ActorID: actor}
	switch {
	case issue.AssigneeType.Valid && issue.AssigneeType.String == "squad":
		squad, err := h.Queries.GetSquadInWorkspace(r.Context(), db.GetSquadInWorkspaceParams{ID: issue.AssigneeID, WorkspaceID: issue.WorkspaceID})
		if err != nil {
			return input, err
		}
		candidates, wip, maxChildren, err := h.Delivery.SquadCandidates(r.Context(), squad)
		if err != nil {
			return input, err
		}
		input.Candidates = candidates
		input.WIPLimit = wip
		input.MaxChildren = maxChildren
		input.StartUnsplit = func(ctx context.Context, parent db.Issue) error {
			return h.Delivery.StartOriginal(ctx, parent, actor)
		}
	case issue.AssigneeType.Valid && issue.AssigneeType.String == "agent":
		candidates, err := h.Delivery.AgentCandidate(r.Context(), issue.AssigneeID)
		if err != nil {
			return input, err
		}
		input.Candidates = candidates
		input.StartUnsplit = func(ctx context.Context, parent db.Issue) error {
			return h.Delivery.StartOriginal(ctx, parent, actor)
		}
	default:
		return input, errors.New("issue has no executor")
	}
	return input, nil
}

func (h *Handler) parentReviewBlocked(r *http.Request, issue db.Issue, nextStatus string) bool {
	if nextStatus != "in_review" || issue.ParentIssueID.Valid {
		return false
	}
	children, err := h.Queries.ListChildIssues(r.Context(), issue.ID)
	if err != nil || len(children) == 0 {
		return false
	}
	for _, child := range children {
		if child.Status != "done" && child.Status != "cancelled" {
			return true
		}
	}
	return false
}

func (h *Handler) refreshIssueDigest(r *http.Request, issueID pgtype.UUID) {
	if h.Delivery == nil || !issueID.Valid {
		return
	}
	issue, err := h.Queries.GetIssue(r.Context(), issueID)
	if err != nil {
		return
	}
	_ = h.Delivery.RefreshDigest(r.Context(), issue)
}

func (h *Handler) attachDeliveryDigest(r *http.Request, resp *AgentTaskResponse) {
	if h.Delivery == nil || resp == nil || resp.IssueID == "" {
		return
	}
	issueID, err := util.ParseUUID(resp.IssueID)
	if err != nil {
		return
	}
	digest := h.Delivery.DigestPrompt(r.Context(), issueID)
	if digest == "" {
		return
	}
	if resp.HandoffNote != "" {
		resp.HandoffNote += "\n"
	}
	resp.HandoffNote += digest
}
