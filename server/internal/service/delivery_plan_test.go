package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/llm"
)

func TestParseDeliveryPlanRejectsOverlappingCurrentStage(t *testing.T) {
	allowed := map[string]struct{}{"a": {}, "b": {}}
	raw := `{"split":true,"reason":"two parts","items":[
		{"title":"A","goal":"g","acceptance":"ok","assignee_id":"a","stage":1,"code_scope":"server/internal","out_of_scope":"web"},
		{"title":"B","goal":"g","acceptance":"ok","assignee_id":"b","stage":1,"code_scope":"server/internal/handler","out_of_scope":"web"}
	]}`
	if _, err := ParseDeliveryPlan(raw, allowed); err == nil {
		t.Fatal("expected overlapping scopes to fail")
	}
}

func TestParseDeliveryPlanAcceptsSeparateScopes(t *testing.T) {
	allowed := map[string]struct{}{"a": {}, "b": {}}
	raw := `{"split":true,"reason":"two parts","items":[
		{"title":"A","goal":"g","acceptance":"ok","assignee_id":"a","stage":1,"code_scope":"apps/web","out_of_scope":"server"},
		{"title":"B","goal":"g","acceptance":"ok","assignee_id":"b","stage":1,"code_scope":"apps/docs","out_of_scope":"server"}
	]}`
	plan, err := ParseDeliveryPlan(raw, allowed)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Split || len(plan.Items) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestParseDeliveryPlanCollapsesSingleSplit(t *testing.T) {
	allowed := map[string]struct{}{"a": {}}
	raw := `{"split":true,"reason":"one","items":[
		{"title":"A","goal":"g","acceptance":"ok","assignee_id":"a","stage":1,"code_scope":"apps/web","out_of_scope":"server"}
	]}`
	plan, err := ParseDeliveryPlan(raw, allowed)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Split {
		t.Fatal("single item must not stay split")
	}
}

type stubDeliveryPlanner struct {
	err error
}

func (s stubDeliveryPlanner) GenerateText(context.Context, string, string, string) (string, error) {
	return "", s.err
}

func TestBuildPlanWithoutConfiguredModelKeepsSingleTask(t *testing.T) {
	svc := &DeliveryService{LLM: stubDeliveryPlanner{err: llm.ErrNotConfigured}}
	plan, err := svc.buildPlan(context.Background(), DeliveryApplyInput{
		Issue:      db.Issue{Title: "short"},
		Candidates: []DeliveryCandidate{{ID: "agent-1", Name: "A"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Split {
		t.Fatal("unconfigured planner must keep a single task")
	}
}

func TestContinueAsSingleStartsOriginalExecutor(t *testing.T) {
	started := false
	svc := &DeliveryService{}
	err := svc.continueAsSingle(context.Background(), DeliveryApplyInput{
		Issue: db.Issue{Title: "short", ID: pgtype.UUID{Valid: true}},
		StartUnsplit: func(context.Context, db.Issue) error {
			started = true
			return nil
		},
	}, "model timeout")
	if err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("plan failure must still hand off to the original executor")
	}
}

func TestBuildPlanCallFailureIsReturned(t *testing.T) {
	svc := &DeliveryService{LLM: stubDeliveryPlanner{err: errors.New("upstream down")}}
	_, err := svc.buildPlan(context.Background(), DeliveryApplyInput{
		Issue:      db.Issue{Title: "short"},
		Candidates: []DeliveryCandidate{{ID: "agent-1", Name: "A"}},
	})
	if err == nil {
		t.Fatal("expected planner call failure")
	}
}
