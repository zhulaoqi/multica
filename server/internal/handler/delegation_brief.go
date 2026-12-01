package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// injectDelegationWorkerBrief appends the structured delegation protocol to a
// claiming worker's instructions and acks the delegation. The lookup is keyed
// on (child issue, worker agent) rather than on the task row, so an initial
// run, a coalesced pending task, and an automatic retry all receive the brief.
//
// Every failure here degrades to "no brief" and never blocks the claim: the
// worker can still do the work, and the leader can see the missing ack in
// `multica squad delegation list`.
func (h *Handler) injectDelegationWorkerBrief(ctx context.Context, r *http.Request, issue db.Issue, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	if resp.Agent == nil || task.IsLeaderTask || !task.AgentID.Valid {
		return
	}
	del, err := h.Delegations.ActiveForClaim(ctx, issue.WorkspaceID, issue.ID, task.AgentID)
	if errors.Is(err, service.ErrDelegationNotFound) {
		return
	}
	if err != nil {
		slog.Warn("claim: load delegation brief failed; claim continues without it",
			append(logger.RequestAttrs(r), "issue_id", uuidToString(issue.ID), "error", err)...)
		return
	}

	squadName := uuidToString(del.SquadID)
	if squad, err := h.Queries.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{
		ID:          del.SquadID,
		WorkspaceID: del.WorkspaceID,
	}); err == nil {
		squadName = squad.Name
	}
	rejected, found, err := h.Delegations.LatestRejection(ctx, del.ID)
	if err != nil {
		slog.Warn("claim: load delegation rejection failed; brief omits it",
			append(logger.RequestAttrs(r), "delegation_id", uuidToString(del.ID), "error", err)...)
	}

	brief := buildDelegationWorkerBrief(del, squadName, rejected, found && rejected.Revision == del.Revision-1)
	if strings.TrimSpace(resp.Agent.Instructions) == "" {
		resp.Agent.Instructions = brief
	} else {
		resp.Agent.Instructions += "\n\n" + brief
	}
	if err := h.Delegations.AckClaim(ctx, del.WorkspaceID, del.ID); err != nil {
		slog.Warn("claim: ack delegation failed",
			append(logger.RequestAttrs(r), "delegation_id", uuidToString(del.ID), "error", err)...)
	}
	slog.Debug("injected delegation worker brief",
		"delegation_id", uuidToString(del.ID),
		"revision", del.Revision,
		"worker_agent_id", uuidToString(del.WorkerAgentID),
	)
}

func buildDelegationWorkerBrief(del db.SquadDelegation, squadName string, rejected db.SquadDelegationSubmission, hasRejection bool) string {
	var b strings.Builder
	b.WriteString("## Structured delegation (revision ")
	b.WriteString(strconv.FormatInt(del.Revision, 10))
	b.WriteString(")\n\n")
	b.WriteString("You are the assigned worker for a structured squad delegation. Work on THIS issue and report through the delegation protocol below, not through @mentions.\n\n")
	b.WriteString("- Delegation ID: ")
	b.WriteString(uuidToString(del.ID))
	b.WriteString("\n- Squad: ")
	b.WriteString(squadName)
	b.WriteString("\n- Goal: ")
	b.WriteString(strings.TrimSpace(del.Goal))
	if s := strings.TrimSpace(del.Input); s != "" {
		b.WriteString("\n- Input / context: ")
		b.WriteString(s)
	}
	b.WriteString("\n- Acceptance criteria: ")
	b.WriteString(strings.TrimSpace(del.Acceptance))
	if s := strings.TrimSpace(del.Boundary); s != "" {
		b.WriteString("\n- Boundary (do not do): ")
		b.WriteString(s)
	}
	b.WriteString("\n\n### Submitting\n\n")
	b.WriteString("When the acceptance criteria are met, run:\n\n  multica squad delegation submit ")
	b.WriteString(uuidToString(del.ID))
	b.WriteString(" --summary \"<what changed and how you verified it>\"\n\n")
	b.WriteString("The leader is woken with your summary and decides:\n")
	b.WriteString("- accept closes this issue automatically;\n")
	b.WriteString("- reject sends a new revision back to you with the reason.\n\n")
	b.WriteString("Do not close this issue yourself and do not report back with an @mention. If you cannot meet the criteria, still submit, with a summary that states the blocker.\n")

	if hasRejection {
		b.WriteString("\n### Previous revision rejected\n\nRevision ")
		b.WriteString(strconv.FormatInt(rejected.Revision, 10))
		b.WriteString(" was rejected")
		if note := strings.TrimSpace(rejected.DecisionNote); note != "" {
			b.WriteString(": ")
			b.WriteString(note)
		}
		b.WriteString("\nAddress the rejection before submitting again.\n")
	}
	return b.String()
}
