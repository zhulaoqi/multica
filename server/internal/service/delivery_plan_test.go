package service

import "testing"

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
