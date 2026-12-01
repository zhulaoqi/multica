package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// ── HITL attention fixture ──────────────────────────────────────────────────

// newAttentionFixture wires a public workspace agent with a running task on a
// fresh issue. The issue creator defaults to the seeded workspace owner, which
// also makes the owner the default attention recipient.
func newAttentionFixture(t *testing.T, issueOver testutil.Cols) attentionFixture {
	t.Helper()
	agentID := createHandlerTestAgent(t, "Attention Agent "+t.Name(), nil)
	issueID := dbfx.Issue(t, "Attention issue "+t.Name(), issueOver)
	taskID := createHandlerTestTaskForAgentOnIssue(t, agentID, issueID)
	cleanupAttentionTask(t, taskID)
	return attentionFixture{AgentID: agentID, IssueID: issueID, TaskID: taskID}
}

type attentionFixture struct {
	AgentID string
	IssueID string
	TaskID  string
}

// cleanupAttentionTask retires attention rows (which have no FK to tasks) and
// the wakeups/inbox items they created, before dbfx drops the task/issue.
func cleanupAttentionTask(t *testing.T, taskID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		for _, sql := range []string{
			`DELETE FROM inbox_item WHERE details->>'attention_id' IN
				(SELECT id::text FROM attention_request WHERE task_id = $1)`,
			`DELETE FROM issue_wakeup_receipt WHERE wakeup_id IN
				(SELECT id FROM issue_wakeup WHERE source_task_id = $1)`,
			`DELETE FROM issue_wakeup WHERE source_task_id = $1`,
			`DELETE FROM attention_request WHERE task_id = $1`,
		} {
			testPool.Exec(ctx, sql, taskID)
		}
	})
}

func newAttentionUser(t *testing.T) string {
	t.Helper()
	userID := dbfx.User(t, "Attention User "+t.Name(),
		fmt.Sprintf("attention-%d@test.local", time.Now().UnixNano()))
	dbfx.Member(t, testWorkspaceID, userID, "member")
	return userID
}

type attentionTestRequest struct {
	ID          string   `json:"id"`
	Status      string   `json:"status"`
	RecipientID string   `json:"recipient_id"`
	Question    string   `json:"question"`
	Options     []string `json:"options"`
	Answer      string   `json:"answer"`
	AnsweredBy  string   `json:"answered_by"`
	EscalateTo  string   `json:"escalate_to"`
	ExpiresAt   string   `json:"expires_at"`
}

type attentionTestPayload struct {
	Attention   attentionTestRequest `json:"attention"`
	InboxItemID string               `json:"inbox_item_id"`
	Created     bool                 `json:"created"`
	WakeupID    string               `json:"wakeup_id"`
}

func postAskAttention(t *testing.T, agentID, taskID string, body map[string]any) *testutil.Response {
	t.Helper()
	req := agentRequest(http.MethodPost, "/api/attention", body, agentID, taskID)
	return testutil.Call(t, testHandler.AskAttention, req)
}

func askAttention(t *testing.T, agentID, taskID string, body map[string]any) attentionTestPayload {
	t.Helper()
	var out attentionTestPayload
	postAskAttention(t, agentID, taskID, body).Want(http.StatusOK).JSON(&out)
	return out
}

func answerAttention(t *testing.T, attentionID, answer string) *testutil.Response {
	t.Helper()
	req := newRequest(http.MethodPost, "/api/attention/"+attentionID+"/answer", map[string]any{"answer": answer})
	req = withURLParam(req, "attentionId", attentionID)
	return testutil.Call(t, testHandler.AnswerAttention, req)
}

func expireAttentionNow(t *testing.T, attentionID string) {
	t.Helper()
	dbfx.Exec(t, `UPDATE attention_request SET expires_at = now() - interval '1 minute' WHERE id = $1`, attentionID)
}

func attentionStatus(t *testing.T, attentionID string) string {
	t.Helper()
	var status string
	dbfx.QueryRow(t, `SELECT status FROM attention_request WHERE id = $1`, attentionID).Scan(&status)
	return status
}

func countAttentionWakeups(t *testing.T, taskID string) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM issue_wakeup WHERE source_task_id = $1`, taskID)
}

func inboxItemRead(t *testing.T, inboxItemID string) bool {
	t.Helper()
	var read bool
	dbfx.QueryRow(t, `SELECT read FROM inbox_item WHERE id = $1`, inboxItemID).Scan(&read)
	return read
}

// ── Ask ─────────────────────────────────────────────────────────────────────

func TestAttentionAskRequiresRunningTask(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newAttentionFixture(t, nil)

	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE id = $1`, fx.TaskID)
	postAskAttention(t, fx.AgentID, fx.TaskID, map[string]any{
		"question": "Which environment should I deploy to?",
	}).Want(http.StatusConflict)

	other := createHandlerTestAgent(t, "Attention Other "+t.Name(), nil)
	otherTask := createHandlerTestTaskForAgentOnIssue(t, other, fx.IssueID)
	cleanupAttentionTask(t, otherTask)
	// The task belongs to fx.AgentID; the caller is a different agent.
	postAskAttention(t, other, fx.TaskID, map[string]any{
		"question": "Which environment should I deploy to?",
	}).Want(http.StatusForbidden)
}

func TestAttentionDefaultRecipientFallsBack(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	t.Run("issue creator wins over squad creator and managers", func(t *testing.T) {
		creator := newAttentionUser(t)
		squadCreator := newAttentionUser(t)
		fx := newAttentionFixture(t, testutil.Cols{
			"creator_type": "member",
			"creator_id":   creator,
		})
		squad := dbfx.Squad(t, "Attention Squad "+t.Name(), fx.AgentID, testutil.Cols{
			"creator_id": squadCreator,
		})
		setIssueAssigneeDirect(t, fx.IssueID, "squad", squad)

		payload := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
			"question": "Ship it?",
		})
		if payload.Attention.RecipientID != creator {
			t.Fatalf("recipient = %q, want issue creator %q", payload.Attention.RecipientID, creator)
		}
	})

	t.Run("squad creator when the creator is an agent", func(t *testing.T) {
		squadCreator := newAttentionUser(t)
		fx := newAttentionFixture(t, nil)
		dbfx.Exec(t, `UPDATE issue SET creator_type = 'agent', creator_id = $2 WHERE id = $1`,
			fx.IssueID, fx.AgentID)
		squad := dbfx.Squad(t, "Attention Squad "+t.Name(), fx.AgentID, testutil.Cols{
			"creator_id": squadCreator,
		})
		setIssueAssigneeDirect(t, fx.IssueID, "squad", squad)

		payload := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
			"question": "Ship it?",
		})
		if payload.Attention.RecipientID != squadCreator {
			t.Fatalf("recipient = %q, want squad creator %q", payload.Attention.RecipientID, squadCreator)
		}
	})

	t.Run("workspace manager fallback", func(t *testing.T) {
		fx := newAttentionFixture(t, nil)
		dbfx.Exec(t, `UPDATE issue SET creator_type = 'agent', creator_id = $2 WHERE id = $1`,
			fx.IssueID, fx.AgentID)

		payload := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
			"question": "Ship it?",
		})
		if payload.Attention.RecipientID != testUserID {
			t.Fatalf("recipient = %q, want workspace manager %q", payload.Attention.RecipientID, testUserID)
		}
	})
}

func TestAttentionRejectsRecipientThatCannotInvokeAgent(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	// A private agent is only invocable by its owner, so a plain member cannot
	// be its attention recipient.
	agentID := dbfx.Agent(t, "Attention Private "+t.Name(), handlerTestRuntimeID(t))
	issueID := dbfx.Issue(t, "Attention private issue "+t.Name())
	taskID := createHandlerTestTaskForAgentOnIssue(t, agentID, issueID)
	cleanupAttentionTask(t, taskID)

	otherMember := newAttentionUser(t)
	postAskAttention(t, agentID, taskID, map[string]any{
		"question":     "Ship it?",
		"recipient_id": otherMember,
	}).Want(http.StatusBadRequest)

	nonMember := dbfx.User(t, "Attention Outsider "+t.Name(),
		fmt.Sprintf("attention-outsider-%d@test.local", time.Now().UnixNano()))
	postAskAttention(t, agentID, taskID, map[string]any{
		"question":     "Ship it?",
		"recipient_id": nonMember,
	}).Want(http.StatusBadRequest)
}

// ── Answer ──────────────────────────────────────────────────────────────────

func TestAnswerRequiresHumanMember(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	guarded := RequireHumanActor(http.HandlerFunc(testHandler.AnswerAttention))
	req := agentRequest(http.MethodPost,
		"/api/attention/00000000-0000-0000-0000-000000000000/answer",
		map[string]any{"answer": "production"},
		"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002")
	req = withURLParam(req, "attentionId", "00000000-0000-0000-0000-000000000000")

	w := httptest.NewRecorder()
	guarded.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("machine actor answer status = %d, want 403: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "human actors") {
		t.Fatalf("unexpected error body: %s", w.Body.String())
	}
}

func TestAnswerWakesAskingAgentWithAnswer(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newAttentionFixture(t, nil)
	question := "Which environment should I deploy to?"
	asked := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
		"question": question,
		"options":  []string{"staging", "production"},
	})
	if !asked.Created || asked.InboxItemID == "" {
		t.Fatalf("ask = %+v, want a created request with an inbox card", asked)
	}

	var answered attentionTestPayload
	answerAttention(t, asked.Attention.ID, "production").Want(http.StatusOK).JSON(&answered)
	if answered.Attention.Status != "answered" || answered.Attention.Answer != "production" {
		t.Fatalf("answered attention = %+v", answered.Attention)
	}
	if answered.Attention.AnsweredBy != testUserID {
		t.Fatalf("answered_by = %q, want %q", answered.Attention.AnsweredBy, testUserID)
	}
	if answered.WakeupID == "" {
		t.Fatal("answer must create a wakeup")
	}
	if !inboxItemRead(t, asked.InboxItemID) {
		t.Fatal("answering must mark the inbox card read")
	}

	var sourceTask, createdBy, agentID, kind, mode, instruction string
	dbfx.QueryRow(t, `
		SELECT source_task_id::text, created_by::text, agent_id::text, kind, mode, instruction
		FROM issue_wakeup WHERE id = $1
	`, answered.WakeupID).Scan(&sourceTask, &createdBy, &agentID, &kind, &mode, &instruction)
	if sourceTask != fx.TaskID || createdBy != testUserID || agentID != fx.AgentID {
		t.Fatalf("wakeup source=%s created_by=%s agent=%s, want %s/%s/%s",
			sourceTask, createdBy, agentID, fx.TaskID, testUserID, fx.AgentID)
	}
	if kind != "at" || mode != "once" {
		t.Fatalf("wakeup kind/mode = %s/%s, want at/once", kind, mode)
	}
	for _, want := range []string{question, "Answer: production", "Continue the task"} {
		if !strings.Contains(instruction, want) {
			t.Fatalf("wakeup instruction missing %q:\n%s", want, instruction)
		}
	}

	answerAttention(t, asked.Attention.ID, "staging").Want(http.StatusConflict)
}

// ── Timeout ─────────────────────────────────────────────────────────────────

func TestAttentionAnswerTimeoutRace(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	t.Run("expired request rejects answers and settles on the sweep", func(t *testing.T) {
		fx := newAttentionFixture(t, nil)
		asked := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
			"question": "Ship it?",
		})
		expireAttentionNow(t, asked.Attention.ID)

		answerAttention(t, asked.Attention.ID, "yes").Want(http.StatusConflict)

		if _, err := testHandler.Attention.TimeoutExpired(context.Background(), 50); err != nil {
			t.Fatalf("timeout sweep: %v", err)
		}
		if got := attentionStatus(t, asked.Attention.ID); got != "timed_out" {
			t.Fatalf("status = %q, want timed_out", got)
		}
		if n := countAttentionWakeups(t, fx.TaskID); n != 1 {
			t.Fatalf("timeout wakeups = %d, want 1", n)
		}
		if !inboxItemRead(t, asked.InboxItemID) {
			t.Fatal("timeout must mark the inbox card read")
		}
		answerAttention(t, asked.Attention.ID, "yes").Want(http.StatusConflict)
	})

	t.Run("answered request survives a sweep", func(t *testing.T) {
		fx := newAttentionFixture(t, nil)
		asked := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
			"question": "Ship it?",
		})
		answerAttention(t, asked.Attention.ID, "yes").Want(http.StatusOK)
		expireAttentionNow(t, asked.Attention.ID)

		if _, err := testHandler.Attention.TimeoutExpired(context.Background(), 50); err != nil {
			t.Fatalf("timeout sweep: %v", err)
		}
		if got := attentionStatus(t, asked.Attention.ID); got != "answered" {
			t.Fatalf("status = %q, want answered", got)
		}
		if n := countAttentionWakeups(t, fx.TaskID); n != 1 {
			t.Fatalf("wakeups = %d, want the answer wakeup only", n)
		}
	})
}

func TestTimeoutJobEscalatesAndWakesAgent(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newAttentionFixture(t, nil)
	escalateTo := newAttentionUser(t)
	asked := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
		"question":    "Ship it?",
		"escalate_to": escalateTo,
	})
	expireAttentionNow(t, asked.Attention.ID)

	if _, err := testHandler.Attention.TimeoutExpired(context.Background(), 50); err != nil {
		t.Fatalf("timeout sweep: %v", err)
	}
	if got := attentionStatus(t, asked.Attention.ID); got != "timed_out" {
		t.Fatalf("status = %q, want timed_out", got)
	}
	if n := countAttentionWakeups(t, fx.TaskID); n != 1 {
		t.Fatalf("timeout wakeups = %d, want 1", n)
	}

	var escalated, status string
	dbfx.QueryRow(t, `
		SELECT details->>'escalated_from', details->>'status'
		FROM inbox_item
		WHERE recipient_id = $1 AND type = 'agent_attention'
		  AND details->>'attention_id' = $2
	`, escalateTo, asked.Attention.ID).Scan(&escalated, &status)
	originalRecipient := testUserID
	if escalated != originalRecipient || status != "timed_out" {
		t.Fatalf("escalation item = escalated_from %q status %q, want %q/timed_out",
			escalated, status, originalRecipient)
	}
	if !inboxItemRead(t, asked.InboxItemID) {
		t.Fatal("timeout must mark the original inbox card read")
	}
}

func TestAnswerRejectsNonRecipient(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newAttentionFixture(t, nil)
	asked := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
		"question": "Ship it?",
	})

	// Another workspace member can see the issue, but the decision is the
	// recipient's alone.
	other := newAttentionUser(t)
	req := newRequestAs(other, http.MethodPost,
		"/api/attention/"+asked.Attention.ID+"/answer", map[string]any{"answer": "yes"})
	req = withURLParam(req, "attentionId", asked.Attention.ID)
	testutil.Call(t, testHandler.AnswerAttention, req).Want(http.StatusForbidden)

	if got := attentionStatus(t, asked.Attention.ID); got != "open" {
		t.Fatalf("status = %q, want the request to stay open", got)
	}
	answerAttention(t, asked.Attention.ID, "yes").Want(http.StatusOK)
}

// TestTimeoutSweepIsolatesPoisonedEscalation pins the per-row settlement: an
// escalation target that left the workspace makes delivery fail, but the
// timeout itself must still commit and must not roll back the rest of the
// batch (which used to leave the same row open and first in line forever).
func TestTimeoutSweepIsolatesPoisonedEscalation(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	poisoned := newAttentionFixture(t, nil)
	escalateTo := newAttentionUser(t)
	poisonedAsked := askAttention(t, poisoned.AgentID, poisoned.TaskID, map[string]any{
		"question":    "Ship it?",
		"escalate_to": escalateTo,
	})
	expireAttentionNow(t, poisonedAsked.Attention.ID)

	// A second fixture needs its own agent name: two fixtures with the same
	// test name would collide on the workspace-unique agent name.
	healthyAgent := createHandlerTestAgent(t, "Attention Healthy "+t.Name(), nil)
	healthyIssue := dbfx.Issue(t, "Attention healthy issue "+t.Name())
	healthyTask := createHandlerTestTaskForAgentOnIssue(t, healthyAgent, healthyIssue)
	cleanupAttentionTask(t, healthyTask)
	healthy := attentionFixture{AgentID: healthyAgent, IssueID: healthyIssue, TaskID: healthyTask}
	healthyAsked := askAttention(t, healthy.AgentID, healthy.TaskID, map[string]any{
		"question": "Ship it?",
	})
	expireAttentionNow(t, healthyAsked.Attention.ID)

	dbfx.Exec(t, `DELETE FROM member WHERE workspace_id = $1 AND user_id = $2`,
		testWorkspaceID, escalateTo)

	settled, err := testHandler.Attention.TimeoutExpired(context.Background(), 50)
	if err == nil {
		t.Fatal("escalation delivery failure must be reported to the scheduler")
	}
	if settled < 1 {
		t.Fatalf("settled = %d, want at least the healthy request", settled)
	}
	if got := attentionStatus(t, poisonedAsked.Attention.ID); got != "timed_out" {
		t.Fatalf("poisoned status = %q, want timed_out (the settlement must commit)", got)
	}
	if got := attentionStatus(t, healthyAsked.Attention.ID); got != "timed_out" {
		t.Fatalf("healthy status = %q, want timed_out", got)
	}
	if n := countAttentionWakeups(t, poisoned.TaskID); n != 1 {
		t.Fatalf("poisoned wakeups = %d, want the timeout wakeup", n)
	}
	if n := countAttentionWakeups(t, healthy.TaskID); n != 1 {
		t.Fatalf("healthy wakeups = %d, want 1", n)
	}
	// The poisoned row is terminal now, so the next sweep has nothing to retry.
	if _, err := testHandler.Attention.TimeoutExpired(context.Background(), 50); err != nil {
		t.Fatalf("second sweep must not repeat the failure: %v", err)
	}
}

// ── Inbox payload contract ──────────────────────────────────────────────────

func TestAttentionInboxDetailsAreStrings(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newAttentionFixture(t, nil)
	asked := askAttention(t, fx.AgentID, fx.TaskID, map[string]any{
		"question": "Which environment should I deploy to?",
		"options":  []string{"staging", "production"},
	})

	var raw []byte
	dbfx.QueryRow(t, `SELECT details FROM inbox_item WHERE id = $1`, asked.InboxItemID).Scan(&raw)
	var details map[string]any
	if err := json.Unmarshal(raw, &details); err != nil {
		t.Fatalf("decode inbox details: %v", err)
	}
	for key, value := range details {
		if _, ok := value.(string); !ok {
			t.Fatalf("details[%q] is %T, want string (inbox details are all strings)", key, value)
		}
	}
	if details["question"] != "Which environment should I deploy to?" {
		t.Fatalf("details question = %v", details["question"])
	}
	if details["agent_name"] == "" || details["status"] != "open" || details["expires_at"] == "" {
		t.Fatalf("details = %v, want agent_name/status/expires_at", details)
	}
	var options []string
	if err := json.Unmarshal([]byte(details["options"].(string)), &options); err != nil {
		t.Fatalf("options are not a JSON array string: %v", err)
	}
	if len(options) != 2 || options[0] != "staging" || options[1] != "production" {
		t.Fatalf("options = %v", options)
	}
}
