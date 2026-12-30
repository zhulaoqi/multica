package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/llm"
)

const (
	deliveryStatusPlanning = "planning"
	deliveryStatusFailed   = "failed"
	deliveryStatusApplied  = "applied"
	deliveryStatusSkipped  = "skipped"
	digestStatusReady      = "ready"
	digestStatusReview     = "needs_review"
	defaultDeliveryWIP     = 3
	defaultDeliveryMax     = 8
)

// DeliveryService plans a new request, splits it when the plan says so, and
// keeps a short digest for later runs.
type DeliveryService struct {
	Queries *db.Queries
	Issues  *IssueService
	Tasks   *TaskService
	LLM     TextGenerator
}

// DeliveryApplyInput is one parent issue that should be planned before work starts.
type DeliveryApplyInput struct {
	Issue       db.Issue
	ActorID     pgtype.UUID
	Candidates  []DeliveryCandidate
	WIPLimit    int
	MaxChildren int
	// StartUnsplit starts the original assignee path when the plan does not split.
	StartUnsplit func(context.Context, db.Issue) error
}

// Apply plans the issue and either starts the original executor or creates children.
// Existing children make the call a no-op so retries cannot create a second batch.
func (s *DeliveryService) Apply(ctx context.Context, in DeliveryApplyInput) error {
	if s == nil || s.Queries == nil || s.Issues == nil {
		return errors.New("delivery service unavailable")
	}
	children, err := s.Queries.ListChildIssues(ctx, in.Issue.ID)
	if err != nil {
		return err
	}
	if len(children) > 0 {
		return nil
	}
	if existing, err := s.Queries.GetIssueDelivery(ctx, in.Issue.ID); err == nil && existing.Status == deliveryStatusApplied {
		return nil
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return s.continueAsSingle(ctx, in, err.Error())
	}

	_, _ = s.Queries.UpsertIssueDelivery(ctx, db.UpsertIssueDeliveryParams{
		IssueID: in.Issue.ID, WorkspaceID: in.Issue.WorkspaceID, Status: deliveryStatusPlanning,
	})

	plan, err := s.buildPlan(ctx, in)
	if err != nil {
		if errors.Is(err, ErrDeliveryPlanInvalid) {
			s.postSystemComment(ctx, in.Issue, "计划不能拆分："+err.Error())
			plan = DeliveryPlan{Split: false, Reason: err.Error()}
		} else {
			return s.continueAsSingle(ctx, in, err.Error())
		}
	}
	if !plan.Split {
		_ = s.savePlan(ctx, in.Issue, deliveryStatusApplied, plan, "")
		if in.StartUnsplit != nil {
			return in.StartUnsplit(ctx, in.Issue)
		}
		return nil
	}
	if err := s.createChildren(ctx, in, plan); err != nil {
		return s.continueAsSingle(ctx, in, err.Error())
	}
	_ = s.savePlan(ctx, in.Issue, deliveryStatusApplied, plan, "")
	s.postSystemComment(ctx, in.Issue, "已拆成子任务："+plan.Reason)
	return s.startReadyChildren(ctx, in.Issue)
}

// Retry replans a failed delivery. It refuses when children already exist.
func (s *DeliveryService) Retry(ctx context.Context, in DeliveryApplyInput) error {
	row, err := s.Queries.GetIssueDelivery(ctx, in.Issue.ID)
	if err != nil {
		return err
	}
	if row.Status != deliveryStatusFailed {
		return errors.New("delivery is not waiting to retry")
	}
	return s.Apply(ctx, in)
}

func (s *DeliveryService) buildPlan(ctx context.Context, in DeliveryApplyInput) (DeliveryPlan, error) {
	if len(in.Candidates) == 0 {
		return DeliveryPlan{}, errors.New("no assignee available")
	}
	allowed := make(map[string]struct{}, len(in.Candidates))
	for _, candidate := range in.Candidates {
		allowed[candidate.ID] = struct{}{}
	}
	if s.LLM == nil {
		return unsplitPlan(in), nil
	}
	raw, err := s.LLM.GenerateText(ctx, "", deliveryPlanSystemPrompt, deliveryPlanPrompt(in.Issue.Title, textOrEmpty(in.Issue.Description), in.Candidates))
	if err != nil {
		if errors.Is(err, llm.ErrNotConfigured) {
			return unsplitPlan(in), nil
		}
		return DeliveryPlan{}, err
	}
	plan, err := ParseDeliveryPlan(raw, allowed)
	if err != nil {
		return DeliveryPlan{}, err
	}
	return capDeliveryPlan(plan, in.WIPLimit, in.MaxChildren), nil
}

func capDeliveryPlan(plan DeliveryPlan, wip, maxChildren int) DeliveryPlan {
	if wip <= 0 {
		wip = defaultDeliveryWIP
	}
	if maxChildren <= 0 {
		maxChildren = defaultDeliveryMax
	}
	if len(plan.Items) > maxChildren {
		plan.Items = plan.Items[:maxChildren]
	}
	started := 0
	stage := plan.Items[0].Stage
	for i := range plan.Items {
		if plan.Items[i].Stage != stage {
			continue
		}
		started++
		if started > wip {
			plan.Items[i].Stage = stage + 1
		}
	}
	return plan
}

func (s *DeliveryService) createChildren(ctx context.Context, in DeliveryApplyInput, plan DeliveryPlan) error {
	stage := plan.Items[0].Stage
	for _, item := range plan.Items {
		if item.Stage < stage {
			stage = item.Stage
		}
	}
	var created []pgtype.UUID
	for _, item := range plan.Items {
		status := issuestatus.Backlog
		if item.Stage == stage {
			status = issuestatus.Todo
		}
		assignee, err := util.ParseUUID(item.AssigneeID)
		if err != nil {
			s.deleteCreatedChildren(ctx, in.Issue.WorkspaceID, created)
			return err
		}
		result, err := s.Issues.Create(ctx, IssueCreateParams{
			WorkspaceID:    in.Issue.WorkspaceID,
			Title:          item.Title,
			Description:    pgtype.Text{String: childDescription(item), Valid: true},
			Status:         status,
			Priority:       in.Issue.Priority,
			AssigneeType:   pgtype.Text{String: "agent", Valid: true},
			AssigneeID:     assignee,
			CreatorType:    "member",
			CreatorID:      in.ActorID,
			ParentIssueID:  in.Issue.ID,
			ProjectID:      in.Issue.ProjectID,
			OrgUnitID:      in.Issue.OrgUnitID,
			Stage:          pgtype.Int4{Int32: int32(item.Stage), Valid: true},
			AllowDuplicate: true,
		}, IssueCreateOpts{
			ActorID:                 util.UUIDToString(in.ActorID),
			SkipAssignedTaskEnqueue: true,
		})
		if err != nil {
			s.deleteCreatedChildren(ctx, in.Issue.WorkspaceID, created)
			return err
		}
		created = append(created, result.Issue.ID)
	}
	return nil
}

func (s *DeliveryService) deleteCreatedChildren(ctx context.Context, workspaceID pgtype.UUID, ids []pgtype.UUID) {
	for _, id := range ids {
		if err := s.Queries.DeleteIssue(ctx, db.DeleteIssueParams{ID: id, WorkspaceID: workspaceID}); err != nil {
			slog.Warn("delivery: rollback child failed", "issue_id", util.UUIDToString(id), "error", err)
		}
	}
}

// StartOriginal starts the parent the way its entry point did before planning.
func (s *DeliveryService) StartOriginal(ctx context.Context, issue db.Issue, actor pgtype.UUID) error {
	if issue.AssigneeType.Valid && issue.AssigneeType.String == "squad" {
		s.Issues.enqueueSquadLeaderTask(ctx, issue, pgtype.UUID{}, "member", util.UUIDToString(actor))
		return nil
	}
	if s.Tasks == nil {
		return nil
	}
	_, err := s.Tasks.EnqueueTaskForIssue(ctx, issue)
	return err
}

func (s *DeliveryService) startReadyChildren(ctx context.Context, parent db.Issue) error {
	children, err := s.Queries.ListChildIssues(ctx, parent.ID)
	if err != nil {
		return err
	}
	for _, child := range children {
		if child.Status != issuestatus.Todo || !child.AssigneeID.Valid || child.AssigneeType.String != "agent" {
			continue
		}
		agent, err := s.Queries.GetAgent(ctx, child.AssigneeID)
		if err != nil || agent.ArchivedAt.Valid {
			s.postSystemComment(ctx, parent, "子任务负责人不可用："+child.Title)
			continue
		}
		if s.Tasks == nil {
			continue
		}
		if _, err := s.Tasks.EnqueueTaskForIssue(ctx, child); err != nil {
			slog.Warn("delivery: enqueue child failed", "issue_id", util.UUIDToString(child.ID), "error", err)
		}
	}
	return nil
}

func unsplitPlan(in DeliveryApplyInput) DeliveryPlan {
	assignee := ""
	if len(in.Candidates) > 0 {
		assignee = in.Candidates[0].ID
	}
	return DeliveryPlan{
		Split:  false,
		Reason: "planner unavailable",
		Items: []DeliveryPlanItem{{
			Title: in.Issue.Title, Goal: in.Issue.Title, Acceptance: "按任务描述完成",
			AssigneeID: assignee, Stage: 1, CodeScope: "issue", OutOfScope: "未列出的范围",
		}},
	}
}

// continueAsSingle keeps the original handoff when planning cannot finish.
// The parent still starts with its original executor.
func (s *DeliveryService) continueAsSingle(ctx context.Context, in DeliveryApplyInput, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "计划失败"
	}
	if s.Queries != nil {
		_ = s.savePlan(ctx, in.Issue, deliveryStatusSkipped, DeliveryPlan{}, reason)
		s.postSystemComment(ctx, in.Issue, "计划未完成，按原任务开工："+reason)
	}
	if in.StartUnsplit != nil {
		return in.StartUnsplit(ctx, in.Issue)
	}
	return nil
}

func (s *DeliveryService) savePlan(ctx context.Context, issue db.Issue, status string, plan DeliveryPlan, reason string) error {
	var raw []byte
	if len(plan.Items) > 0 || plan.Reason != "" {
		encoded, err := json.Marshal(plan)
		if err != nil {
			return err
		}
		raw = encoded
	}
	_, err := s.Queries.UpsertIssueDelivery(ctx, db.UpsertIssueDeliveryParams{
		IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, Status: status, Plan: raw, FailureReason: reason,
	})
	return err
}

func (s *DeliveryService) postSystemComment(ctx context.Context, issue db.Issue, content string) {
	_, err := s.Queries.CreateComment(ctx, db.CreateCommentParams{
		IssueID:     issue.ID,
		WorkspaceID: issue.WorkspaceID,
		AuthorType:  "system",
		AuthorID:    pgtype.UUID{Valid: true},
		Content:     content,
		Type:        "system",
	})
	if err != nil {
		slog.Warn("delivery: system comment failed", "issue_id", util.UUIDToString(issue.ID), "error", err)
	}
}

func textOrEmpty(value pgtype.Text) string {
	if !value.Valid {
		return ""
	}
	return value.String
}
