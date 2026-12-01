package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// ── Structured delegation shell ─────────────────────────────────────────────
//
// The fixture mirrors the production shape: a squad with a leader and one
// worker agent, a parent issue whose assignee is a separate agent (so the
// accept wakeup is observable), and one unassigned child issue to delegate.
// Leader and worker each get their own runtime so claims are isolated.

type delegationFixture struct {
	LeaderRuntimeID string
	WorkerRuntimeID string
	LeaderID        string
	WorkerID        string
	NotifyID        string
	SquadID         string
	ParentID        string
	ChildID         string
	LeaderTaskID    string
}

func newDelegationFixture(t *testing.T) delegationFixture {
	t.Helper()
	ctx := context.Background()

	leaderRuntime := createClaimReclaimRuntime(t, ctx, "delegation leader runtime "+t.Name())
	workerRuntime := createClaimReclaimRuntime(t, ctx, "delegation worker runtime "+t.Name())
	leader := dbfx.Agent(t, "Delegation Leader "+t.Name(), leaderRuntime, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
	})
	worker := dbfx.Agent(t, "Delegation Worker "+t.Name(), workerRuntime, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
	})
	notify := createHandlerTestAgent(t, "Delegation Notify "+t.Name(), nil)
	squad := dbfx.Squad(t, "Delegation Squad "+t.Name(), leader)
	dbfx.SquadMember(t, squad, "agent", worker)

	parent := dbfx.Issue(t, "Delegation parent "+t.Name(), testutil.Cols{
		"status":        "in_progress",
		"assignee_type": "agent",
		"assignee_id":   notify,
	})
	child := dbfx.Issue(t, "Delegation child "+t.Name(), testutil.Cols{
		"parent_issue_id": parent,
	})
	cleanupDelegationIssues(t, parent, child)

	leaderTask := dbfx.Task(t, leader, testutil.Cols{
		"runtime_id":          leaderRuntime,
		"issue_id":            parent,
		"status":              "running",
		"is_leader_task":      true,
		"squad_id":            squad,
		"originator_user_id":  testUserID,
		"accountable_user_id": testUserID,
		"started_at":          testutil.Raw("now()"),
	})

	return delegationFixture{
		LeaderRuntimeID: leaderRuntime,
		WorkerRuntimeID: workerRuntime,
		LeaderID:        leader,
		WorkerID:        worker,
		NotifyID:        notify,
		SquadID:         squad,
		ParentID:        parent,
		ChildID:         child,
		LeaderTaskID:    leaderTask,
	}
}

// cleanupDelegationIssues retires the derived rows a delegation/accept test
// creates before dbfx drops the issues themselves.
func cleanupDelegationIssues(t *testing.T, parentID, childID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		for _, sql := range []string{
			`DELETE FROM squad_delegation
			 WHERE parent_issue_id = $1 OR child_issue_id = $1
			    OR parent_issue_id = $2 OR child_issue_id = $2`,
			`DELETE FROM agent_task_queue WHERE issue_id = $1 OR issue_id = $2`,
			`DELETE FROM issue_wakeup_receipt
			 WHERE wakeup_id IN (SELECT id FROM issue_wakeup WHERE issue_id = $1 OR issue_id = $2)`,
			`DELETE FROM issue_wakeup WHERE issue_id = $1 OR issue_id = $2`,
			`DELETE FROM issue_child_event
			 WHERE parent_id = $1 OR child_id = $1 OR parent_id = $2 OR child_id = $2`,
			`DELETE FROM inbox_item WHERE issue_id = $1 OR issue_id = $2`,
			`DELETE FROM activity_log WHERE issue_id = $1 OR issue_id = $2`,
			`DELETE FROM issue_dependency
			 WHERE issue_id = $1 OR issue_id = $2
			    OR depends_on_issue_id = $1 OR depends_on_issue_id = $2`,
		} {
			testPool.Exec(ctx, sql, parentID, childID)
		}
	})
}

// ── Payload and request helpers ─────────────────────────────────────────────

type delegationTestDelegation struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	Revision      int64  `json:"revision"`
	WorkerAgentID string `json:"worker_agent_id"`
	ChildIssueID  string `json:"child_issue_id"`
	FencedAt      string `json:"fenced_at"`
}

type delegationTestSubmission struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	Revision     int64  `json:"revision"`
	DecisionNote string `json:"decision_note"`
}

type delegationTestPayload struct {
	Delegation   delegationTestDelegation  `json:"delegation"`
	Submission   *delegationTestSubmission `json:"submission"`
	ChildIssue   *struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"child_issue"`
	Deduplicated bool `json:"deduplicated"`
}

func defaultDelegationBody(fx delegationFixture) map[string]any {
	return map[string]any{
		"child_issue_id":  fx.ChildID,
		"worker_agent_id": fx.WorkerID,
		"goal":            "Implement the login flow",
		"input":           "Design doc on the parent issue",
		"acceptance":      "Login page tests pass",
		"boundary":        "Do not touch the signup flow",
	}
}

func leaderDelegationRequest(fx delegationFixture, action, delegationID string, body map[string]any) *http.Request {
	req := agentRequest(http.MethodPost, "/api/delegations/"+delegationID+"/"+action, body, fx.LeaderID, fx.LeaderTaskID)
	return withURLParam(req, "delegationId", delegationID)
}

func workerDelegationRequest(fx delegationFixture, action, delegationID, taskID string, body map[string]any) *http.Request {
	req := agentRequest(http.MethodPost, "/api/delegations/"+delegationID+"/"+action, body, fx.WorkerID, taskID)
	return withURLParam(req, "delegationId", delegationID)
}

func postDelegation(t *testing.T, fx delegationFixture, body map[string]any) delegationTestPayload {
	t.Helper()
	req := withURLParam(
		agentRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations", body, fx.LeaderID, fx.LeaderTaskID),
		"id", fx.ParentID,
	)
	var out delegationTestPayload
	testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusCreated).JSON(&out)
	return out
}

// latestQueuedWorkerTask returns the worker's single pending run on the child.
func latestQueuedWorkerTask(t *testing.T, childID, workerID string) string {
	t.Helper()
	var taskID string
	dbfx.QueryRow(t, `
		SELECT id::text FROM agent_task_queue
		WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued'
		ORDER BY created_at DESC, id DESC LIMIT 1
	`, childID, workerID).Scan(&taskID)
	return taskID
}

func countDelegationRows(t *testing.T, childID string) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM squad_delegation WHERE child_issue_id = $1`, childID)
}

func countDelegationSubmissions(t *testing.T, delegationID string) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM squad_delegation_submission WHERE delegation_id = $1`, delegationID)
}

func taskStatusForTest(t *testing.T, taskID string) string {
	t.Helper()
	var status string
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&status)
	return status
}

// ── Create ──────────────────────────────────────────────────────────────────

func TestDelegateRequiresLeaderTask(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	body := defaultDelegationBody(fx)

	t.Run("member forbidden", func(t *testing.T) {
		req := withURLParam(newRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations", body), "id", fx.ParentID)
		testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusForbidden)
	})

	t.Run("non leader task rejected", func(t *testing.T) {
		plainTask := dbfx.Task(t, fx.LeaderID, testutil.Cols{
			"runtime_id": fx.LeaderRuntimeID,
			"issue_id":   fx.ParentID,
			"status":     "running",
			"started_at": testutil.Raw("now()"),
		})
		req := withURLParam(
			agentRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations", body, fx.LeaderID, plainTask),
			"id", fx.ParentID,
		)
		testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusBadRequest)
	})

	if n := countDelegationRows(t, fx.ChildID); n != 0 {
		t.Fatalf("rejected delegate calls must not create delegations, got %d", n)
	}
}

func TestDelegateRejectsWorkerOutsideSquad(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	outsider := dbfx.Agent(t, "Delegation Outsider "+t.Name(), fx.LeaderRuntimeID, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
	})
	body := defaultDelegationBody(fx)
	body["worker_agent_id"] = outsider

	req := withURLParam(
		agentRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations", body, fx.LeaderID, fx.LeaderTaskID),
		"id", fx.ParentID,
	)
	testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusBadRequest)
}

func TestDelegateDeduplicatesClientRequest(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	body := defaultDelegationBody(fx)
	body["client_request_id"] = "delegate-retry-1"

	first := postDelegation(t, fx, body)

	var second delegationTestPayload
	req := withURLParam(
		agentRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations", body, fx.LeaderID, fx.LeaderTaskID),
		"id", fx.ParentID,
	)
	testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusOK).JSON(&second)

	if second.Deduplicated != true {
		t.Fatalf("second delegate with the same client_request_id must replay, got %+v", second)
	}
	if first.Delegation.ID != second.Delegation.ID {
		t.Fatalf("deduplicated delegate returned %s, want %s", second.Delegation.ID, first.Delegation.ID)
	}
	if n := countDelegationRows(t, fx.ChildID); n != 1 {
		t.Fatalf("delegations = %d, want 1", n)
	}
	if n := dbfx.Count(t, `
		SELECT count(*) FROM agent_task_queue
		WHERE issue_id = $1 AND agent_id = $2 AND status IN ('queued', 'dispatched')
	`, fx.ChildID, fx.WorkerID); n != 1 {
		t.Fatalf("pending worker tasks = %d, want 1", n)
	}
}

func TestDelegateRejectsActiveChildTwice(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	first := postDelegation(t, fx, defaultDelegationBody(fx))

	body := defaultDelegationBody(fx)
	body["goal"] = "A different goal for the same child"
	req := withURLParam(
		agentRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations", body, fx.LeaderID, fx.LeaderTaskID),
		"id", fx.ParentID,
	)
	testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusConflict)

	if n := countDelegationRows(t, fx.ChildID); n != 1 {
		t.Fatalf("delegations = %d, want the original only", n)
	}
	if first.Delegation.Status != "assigned" {
		t.Fatalf("status = %q, want assigned", first.Delegation.Status)
	}
}

// ── Claim ───────────────────────────────────────────────────────────────────

func TestWorkerClaimInjectsBriefAndAcks(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	created := postDelegation(t, fx, defaultDelegationBody(fx))
	expectedTask := latestQueuedWorkerTask(t, fx.ChildID, fx.WorkerID)
	if expectedTask == "" {
		t.Fatal("delegation did not queue a worker task")
	}

	taskID, instructions, isLeader, raw := claimAgentInstructionsForTest(t, fx.WorkerRuntimeID)
	if taskID != expectedTask {
		t.Fatalf("claimed task = %q, want %q: %s", taskID, expectedTask, raw)
	}
	if isLeader {
		t.Fatalf("delegation worker claim must not be a leader task: %s", raw)
	}
	for _, want := range []string{
		"## Structured delegation (revision 1)",
		"Implement the login flow",
		"Login page tests pass",
		"Do not touch the signup flow",
		"multica squad delegation submit " + created.Delegation.ID,
	} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("claim instructions missing %q:\n%s", want, instructions)
		}
	}

	var status string
	var acked bool
	dbfx.QueryRow(t, `SELECT status, acked_at IS NOT NULL FROM squad_delegation WHERE id = $1`,
		created.Delegation.ID).Scan(&status, &acked)
	if status != "acked" || !acked {
		t.Fatalf("delegation status = %q acked = %v, want acked", status, acked)
	}
}

// ── Submit ──────────────────────────────────────────────────────────────────

func TestSubmitRejectsTaskOlderThanFence(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	created := postDelegation(t, fx, defaultDelegationBody(fx))

	staleTask := dbfx.Task(t, fx.WorkerID, testutil.Cols{
		"runtime_id": fx.WorkerRuntimeID,
		"issue_id":   fx.ChildID,
		"status":     "running",
		"created_at": testutil.Raw("now() - interval '2 hours'"),
		"started_at": testutil.Raw("now()"),
	})
	req := workerDelegationRequest(fx, "submit", created.Delegation.ID, staleTask, map[string]any{
		"summary": "Submitted from a run that predates the fence",
	})
	testutil.Call(t, testHandler.SubmitDelegation, req).Want(http.StatusConflict)

	if n := countDelegationSubmissions(t, created.Delegation.ID); n != 0 {
		t.Fatalf("submissions = %d, want none", n)
	}
}

func TestSubmitIdempotentByClientRequestID(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	created := postDelegation(t, fx, defaultDelegationBody(fx))
	taskID := latestQueuedWorkerTask(t, fx.ChildID, fx.WorkerID)
	body := map[string]any{
		"summary":           "Login flow implemented",
		"client_request_id": "submit-retry-1",
	}

	var first delegationTestPayload
	req := workerDelegationRequest(fx, "submit", created.Delegation.ID, taskID, body)
	testutil.Call(t, testHandler.SubmitDelegation, req).Want(http.StatusOK).JSON(&first)
	if first.Submission == nil || first.Deduplicated {
		t.Fatalf("first submit = %+v, want a fresh submission", first)
	}
	if first.Delegation.Status != "submitted" {
		t.Fatalf("delegation status = %q, want submitted", first.Delegation.Status)
	}

	var second delegationTestPayload
	req = workerDelegationRequest(fx, "submit", created.Delegation.ID, taskID, body)
	testutil.Call(t, testHandler.SubmitDelegation, req).Want(http.StatusOK).JSON(&second)
	if !second.Deduplicated {
		t.Fatalf("repeat submit must replay, got %+v", second)
	}
	if second.Submission == nil || second.Submission.ID != first.Submission.ID {
		t.Fatalf("replayed submission = %+v, want %s", second.Submission, first.Submission.ID)
	}
	if n := countDelegationSubmissions(t, created.Delegation.ID); n != 1 {
		t.Fatalf("submissions = %d, want 1", n)
	}
}

// ── Accept / Reject / Cancel ────────────────────────────────────────────────

// submitOnce drives create -> submit and returns the delegation id, the
// submission id, and the worker task that submitted.
func submitOnce(t *testing.T, fx delegationFixture, summary string) (delegationID, submissionID, taskID string) {
	t.Helper()
	created := postDelegation(t, fx, defaultDelegationBody(fx))
	taskID = latestQueuedWorkerTask(t, fx.ChildID, fx.WorkerID)
	var payload delegationTestPayload
	req := workerDelegationRequest(fx, "submit", created.Delegation.ID, taskID, map[string]any{"summary": summary})
	testutil.Call(t, testHandler.SubmitDelegation, req).Want(http.StatusOK).JSON(&payload)
	if payload.Submission == nil {
		t.Fatalf("submit response has no submission: %+v", payload)
	}
	return created.Delegation.ID, payload.Submission.ID, taskID
}

func TestAcceptRequiresCurrentSubmission(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	delegationID, firstSubmission, _ := submitOnce(t, fx, "First attempt")

	var rejected delegationTestPayload
	req := leaderDelegationRequest(fx, "reject", delegationID, map[string]any{
		"submission_id": firstSubmission,
		"reason":        "Needs more tests",
	})
	testutil.Call(t, testHandler.RejectDelegation, req).Want(http.StatusOK).JSON(&rejected)
	if rejected.Delegation.Revision != 2 || rejected.Delegation.Status != "assigned" {
		t.Fatalf("after reject: revision=%d status=%q, want 2/assigned",
			rejected.Delegation.Revision, rejected.Delegation.Status)
	}

	newTask := latestQueuedWorkerTask(t, fx.ChildID, fx.WorkerID)
	if newTask == "" {
		t.Fatal("reject did not requeue the worker")
	}
	var second delegationTestPayload
	req = workerDelegationRequest(fx, "submit", delegationID, newTask, map[string]any{"summary": "Second attempt"})
	testutil.Call(t, testHandler.SubmitDelegation, req).Want(http.StatusOK).JSON(&second)

	// The old submission is no longer current.
	req = leaderDelegationRequest(fx, "accept", delegationID, map[string]any{"submission_id": firstSubmission})
	testutil.Call(t, testHandler.AcceptDelegation, req).Want(http.StatusConflict)

	req = leaderDelegationRequest(fx, "accept", delegationID, map[string]any{"submission_id": second.Submission.ID})
	testutil.Call(t, testHandler.AcceptDelegation, req).Want(http.StatusOK)
}

func TestAcceptClosesChildAndWakesParent(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	delegationID, submissionID, _ := submitOnce(t, fx, "Login flow implemented")

	var accepted delegationTestPayload
	req := leaderDelegationRequest(fx, "accept", delegationID, map[string]any{"submission_id": submissionID})
	testutil.Call(t, testHandler.AcceptDelegation, req).Want(http.StatusOK).JSON(&accepted)

	if accepted.Delegation.Status != "accepted" {
		t.Fatalf("delegation status = %q, want accepted", accepted.Delegation.Status)
	}
	if accepted.Submission == nil || accepted.Submission.Status != "accepted" {
		t.Fatalf("submission = %+v, want accepted", accepted.Submission)
	}
	if accepted.ChildIssue == nil || accepted.ChildIssue.Status != "done" {
		t.Fatalf("child issue = %+v, want done", accepted.ChildIssue)
	}

	var childStatus, parentStatus string
	dbfx.QueryRow(t, `SELECT status FROM issue WHERE id = $1`, fx.ChildID).Scan(&childStatus)
	dbfx.QueryRow(t, `SELECT status FROM issue WHERE id = $1`, fx.ParentID).Scan(&parentStatus)
	if childStatus != "done" {
		t.Fatalf("child status = %q, want done", childStatus)
	}
	if parentStatus != "in_progress" {
		t.Fatalf("parent status = %q, want in_progress (humans still accept the parent)", parentStatus)
	}

	entries := childDoneEntries(t, fx.ParentID)
	if len(entries) != 1 {
		t.Fatalf("child_done entries = %+v, want one wakeup", entries)
	}
	if entries[0].TargetID != fx.NotifyID {
		t.Fatalf("wakeup target = %q, want notify agent %q", entries[0].TargetID, fx.NotifyID)
	}
	runs := childDoneRuns(t, fx.ParentID)
	if len(runs) != 1 || runs[0].AgentID != fx.NotifyID {
		t.Fatalf("child_done runs = %+v, want one run for %s", runs, fx.NotifyID)
	}
	if n := countPendingTasksForAgent(t, fx.ParentID, fx.NotifyID); n != 1 {
		t.Fatalf("pending parent tasks = %d, want 1", n)
	}
}

func TestAcceptIsIdempotent(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	delegationID, submissionID, _ := submitOnce(t, fx, "Login flow implemented")
	body := map[string]any{"submission_id": submissionID}

	req := leaderDelegationRequest(fx, "accept", delegationID, body)
	testutil.Call(t, testHandler.AcceptDelegation, req).Want(http.StatusOK)

	var second delegationTestPayload
	req = leaderDelegationRequest(fx, "accept", delegationID, body)
	testutil.Call(t, testHandler.AcceptDelegation, req).Want(http.StatusOK).JSON(&second)
	if !second.Deduplicated || second.Delegation.Status != "accepted" {
		t.Fatalf("replayed accept = %+v, want deduplicated accepted", second)
	}
	// The replay must not dispatch the parent's child_done wakeup twice.
	if entries := childDoneEntries(t, fx.ParentID); len(entries) != 1 {
		t.Fatalf("child_done entries = %+v, want one", entries)
	}
}

func TestRejectBumpsRevisionAndRequeuesWorker(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	delegationID, submissionID, firstTask := submitOnce(t, fx, "First attempt")

	var rejected delegationTestPayload
	req := leaderDelegationRequest(fx, "reject", delegationID, map[string]any{
		"submission_id": submissionID,
		"reason":        "Needs more tests",
	})
	testutil.Call(t, testHandler.RejectDelegation, req).Want(http.StatusOK).JSON(&rejected)

	if rejected.Delegation.Revision != 2 {
		t.Fatalf("revision = %d, want 2", rejected.Delegation.Revision)
	}
	if rejected.Delegation.Status != "assigned" {
		t.Fatalf("status = %q, want assigned", rejected.Delegation.Status)
	}
	if rejected.Submission == nil || rejected.Submission.Status != "rejected" ||
		rejected.Submission.DecisionNote != "Needs more tests" {
		t.Fatalf("submission = %+v, want rejected with the reason", rejected.Submission)
	}
	if got := taskStatusForTest(t, firstTask); got != "cancelled" {
		t.Fatalf("stale task status = %q, want cancelled", got)
	}
	newTask := latestQueuedWorkerTask(t, fx.ChildID, fx.WorkerID)
	if newTask == "" || newTask == firstTask {
		t.Fatalf("new worker task = %q, want a fresh queued task", newTask)
	}
}

// TestDelegationManagementRejectsOtherSquadLeader: a leader task of another
// squad running on the same parent issue must not manage a delegation it never
// assigned, even though the workspace and parent issue check out.
func TestDelegationManagementRejectsOtherSquadLeader(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	created := postDelegation(t, fx, defaultDelegationBody(fx))

	otherRuntime := createClaimReclaimRuntime(t, context.Background(), "delegation other leader "+t.Name())
	otherLeader := dbfx.Agent(t, "Delegation Other Leader "+t.Name(), otherRuntime, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
	})
	otherSquad := dbfx.Squad(t, "Delegation Other Squad "+t.Name(), otherLeader)
	otherTask := dbfx.Task(t, otherLeader, testutil.Cols{
		"runtime_id":          otherRuntime,
		"issue_id":            fx.ParentID,
		"status":              "running",
		"is_leader_task":      true,
		"squad_id":            otherSquad,
		"originator_user_id":  testUserID,
		"accountable_user_id": testUserID,
		"started_at":          testutil.Raw("now()"),
	})

	req := agentRequest(http.MethodPost, "/api/delegations/"+created.Delegation.ID+"/cancel",
		nil, otherLeader, otherTask)
	req = withURLParam(req, "delegationId", created.Delegation.ID)
	testutil.Call(t, testHandler.CancelDelegation, req).Want(http.StatusForbidden)

	var status string
	dbfx.QueryRow(t, `SELECT status FROM squad_delegation WHERE id = $1`,
		created.Delegation.ID).Scan(&status)
	if status != "assigned" {
		t.Fatalf("status = %q, want the delegation untouched", status)
	}

	req = leaderDelegationRequest(fx, "cancel", created.Delegation.ID, nil)
	testutil.Call(t, testHandler.CancelDelegation, req).Want(http.StatusOK)
}

// TestRedelegateAfterCancelRequiresNewClientID: the content-hash dedupe key
// still points at the cancelled delegation. A retry with the same key must be
// rejected rather than answered with a "deduplicated" row that will never run.
func TestRedelegateAfterCancelRequiresNewClientID(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	created := postDelegation(t, fx, defaultDelegationBody(fx))
	req := leaderDelegationRequest(fx, "cancel", created.Delegation.ID, nil)
	testutil.Call(t, testHandler.CancelDelegation, req).Want(http.StatusOK)

	req = withURLParam(
		agentRequest(http.MethodPost, "/api/issues/"+fx.ParentID+"/delegations",
			defaultDelegationBody(fx), fx.LeaderID, fx.LeaderTaskID),
		"id", fx.ParentID,
	)
	testutil.Call(t, testHandler.CreateDelegation, req).Want(http.StatusConflict)

	body := defaultDelegationBody(fx)
	body["client_request_id"] = "delegation-retry-1"
	second := postDelegation(t, fx, body)
	if second.Deduplicated {
		t.Fatal("a new client_request_id must create a new delegation")
	}
	if n := countDelegationRows(t, fx.ChildID); n != 2 {
		t.Fatalf("delegations = %d, want the cancelled one plus the retry", n)
	}
}

func TestCancelSupersedesOpenSubmission(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	fx := newDelegationFixture(t)
	delegationID, submissionID, taskID := submitOnce(t, fx, "Login flow implemented")

	var cancelled delegationTestPayload
	req := leaderDelegationRequest(fx, "cancel", delegationID, nil)
	testutil.Call(t, testHandler.CancelDelegation, req).Want(http.StatusOK).JSON(&cancelled)
	if cancelled.Delegation.Status != "cancelled" {
		t.Fatalf("status = %q, want cancelled", cancelled.Delegation.Status)
	}

	var submissionStatus string
	dbfx.QueryRow(t, `SELECT status FROM squad_delegation_submission WHERE id = $1`, submissionID).Scan(&submissionStatus)
	if submissionStatus != "superseded" {
		t.Fatalf("submission status = %q, want superseded", submissionStatus)
	}
	if got := taskStatusForTest(t, taskID); got != "cancelled" {
		t.Fatalf("worker task status = %q, want cancelled", got)
	}
}
