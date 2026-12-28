package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDispatchWork_ProgressQuestionDoesNotCreateIssue(t *testing.T) {
	startDispatchTest(t)
	admin := createOrgTestAdmin(t, "progress-inquiry-admin@example.com")
	before := countDispatchOrigins(t)

	rec := httptest.NewRecorder()
	testHandler.DispatchWork(rec, newRequestAs(admin, "POST", "/api/org/dispatch", map[string]any{
		"text":              "我的任务进度咋样了",
		"client_request_id": "11111111-1111-1111-1111-111111111111",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Inquiry bool   `json:"inquiry"`
		Reply   string `json:"reply"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Inquiry || strings.TrimSpace(body.Reply) == "" {
		t.Fatalf("body = %s, want an inquiry reply", rec.Body.String())
	}
	if countDispatchOrigins(t) != before {
		t.Fatalf("progress question created a dispatch")
	}
}

func TestDispatchWork_UnclearQuestionAsksBeforeCreate(t *testing.T) {
	startDispatchTest(t)
	admin := createOrgTestAdmin(t, "progress-clarify-admin@example.com")
	before := countDispatchOrigins(t)

	rec := httptest.NewRecorder()
	testHandler.DispatchWork(rec, newRequestAs(admin, "POST", "/api/org/dispatch", map[string]any{
		"text":              "看下",
		"client_request_id": "22222222-2222-2222-2222-222222222222",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "查进度") {
		t.Fatalf("body = %s, want a clarifying question", rec.Body.String())
	}
	if countDispatchOrigins(t) != before {
		t.Fatalf("unclear question created a dispatch")
	}
}

func TestProgressInquiry_ProjectAnswerUsesAskerVisibility(t *testing.T) {
	requireDB(t)
	fx := newProgressFixture(t, "inquiry-adclaw")
	inquiry := testHandler.progressInquiry()
	reply, err := inquiry.AnswerProgress(context.Background(), parseUUID(fx.askerID), "看下inquiry-adclaw下面的工作情况")
	if err != nil {
		t.Fatalf("AnswerProgress: %v", err)
	}
	if !strings.Contains(reply, fx.issueTitle) {
		t.Fatalf("reply = %q, want visible issue %q", reply, fx.issueTitle)
	}

	hidden, err := inquiry.AnswerProgress(context.Background(), parseUUID(fx.outsiderID), "看下inquiry-adclaw下面的工作情况")
	if err != nil {
		t.Fatalf("outsider AnswerProgress: %v", err)
	}
	if strings.Contains(hidden, fx.issueTitle) {
		t.Fatalf("outsider saw project issue: %q", hidden)
	}
}
