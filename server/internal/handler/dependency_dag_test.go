package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// ── Task DAG fixture ────────────────────────────────────────────────────────

// newDagRuntime creates a dedicated runtime + workspace agent so claims and
// wakeups for one test never collide with another test's tasks.
func newDagRuntime(t *testing.T) (runtimeID, agentID string) {
	t.Helper()
	runtimeID = createClaimReclaimRuntime(t, context.Background(), "dag runtime "+t.Name())
	agentID = dbfx.Agent(t, "DAG Agent "+t.Name(), runtimeID, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
	})
	return runtimeID, agentID
}

// cleanupDagIssues retires dependency/wakeup rows before dbfx drops the issues.
func cleanupDagIssues(t *testing.T, ids ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		for _, id := range ids {
			for _, sql := range []string{
				`DELETE FROM issue_dependency WHERE issue_id = $1 OR depends_on_issue_id = $1`,
				`DELETE FROM agent_task_queue WHERE issue_id = $1`,
				`DELETE FROM issue_wakeup_receipt
				 WHERE wakeup_id IN (SELECT id FROM issue_wakeup WHERE issue_id = $1)`,
				`DELETE FROM issue_wakeup WHERE issue_id = $1`,
				`DELETE FROM issue_child_event WHERE parent_id = $1 OR child_id = $1`,
				`DELETE FROM inbox_item WHERE issue_id = $1`,
				`DELETE FROM activity_log WHERE issue_id = $1`,
			} {
				testPool.Exec(ctx, sql, id)
			}
		}
	})
}

func addDependencyForTest(t *testing.T, issueID, dependsOnID string, want int) {
	t.Helper()
	req := newRequest(http.MethodPost, "/api/issues/"+issueID+"/dependencies", map[string]any{
		"depends_on_issue_id": dependsOnID,
	})
	req = withURLParam(req, "id", issueID)
	testutil.Call(t, testHandler.AddIssueDependency, req).Want(want)
}

// addDependencyTypedForTest adds an edge with an explicit type and returns the
// response's created flag and effective edge state.
func addDependencyTypedForTest(t *testing.T, issueID, dependsOnID, edgeType string, want int) (created bool, typ string, gating bool) {
	t.Helper()
	req := newRequest(http.MethodPost, "/api/issues/"+issueID+"/dependencies", map[string]any{
		"depends_on_issue_id": dependsOnID,
		"type":                edgeType,
	})
	req = withURLParam(req, "id", issueID)
	resp := testutil.Call(t, testHandler.AddIssueDependency, req).Want(want)
	if want != http.StatusOK {
		return false, "", false
	}
	var out struct {
		Created    bool `json:"created"`
		Dependency struct {
			Type   string `json:"type"`
			Gating bool   `json:"gating"`
		} `json:"dependency"`
	}
	resp.JSON(&out)
	return out.Created, out.Dependency.Type, out.Dependency.Gating
}

func removeDependencyForTest(t *testing.T, issueID, dependsOnID string, want int) {
	t.Helper()
	req := newRequest(http.MethodDelete, "/api/issues/"+issueID+"/dependencies/"+dependsOnID, nil)
	req = withURLParams(req, "id", issueID, "dependsOnId", dependsOnID)
	testutil.Call(t, testHandler.RemoveIssueDependency, req).Want(want)
}

// armDependencyRuleNow makes the issue's dependency rule due immediately so a
// single scheduler tick can fire it.
func armDependencyRuleNow(t *testing.T, issueID string) {
	t.Helper()
	dbfx.Exec(t, `
		UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second'
		WHERE issue_id = $1 AND system_rule = 'dependencies_done'
	`, issueID)
}

func setIssueStatusDirect(t *testing.T, issueID, status string) {
	t.Helper()
	dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, issueID, status)
}

func dependencyRuleRuns(t *testing.T, issueID string) int {
	t.Helper()
	return dbfx.Count(t, `
		SELECT count(*) FROM agent_task_queue
		WHERE issue_id = $1 AND context->>'wakeup_system' = 'dependencies_done'
	`, issueID)
}

// ── Edge validation ─────────────────────────────────────────────────────────

func TestDependencyRejectsSelfCycleAndCrossWorkspace(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	a := dbfx.Issue(t, "DAG A "+t.Name())
	b := dbfx.Issue(t, "DAG B "+t.Name())
	c := dbfx.Issue(t, "DAG C "+t.Name())
	cleanupDagIssues(t, a, b, c)

	addDependencyForTest(t, a, a, http.StatusBadRequest)

	addDependencyForTest(t, a, b, http.StatusOK)
	addDependencyForTest(t, b, c, http.StatusOK)
	// C -> A would close the loop A -> B -> C -> A.
	addDependencyForTest(t, c, a, http.StatusConflict)

	foreignWorkspace := dbfx.Workspace(t, "DAG Foreign "+t.Name(),
		fmt.Sprintf("dag-foreign-%d", time.Now().UnixNano()))
	foreignIssue := dbfx.Issue(t, "DAG Foreign Issue "+t.Name(), testutil.Cols{
		"workspace_id": foreignWorkspace,
	})
	addDependencyForTest(t, a, foreignIssue, http.StatusNotFound)
}

// TestDependencyCycleIgnoresRelatedEdges: 'related' edges do not gate, so a
// loop through them is not a cycle. The check must walk the gating graph only.
func TestDependencyCycleIgnoresRelatedEdges(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	a := dbfx.Issue(t, "DAG related A "+t.Name())
	b := dbfx.Issue(t, "DAG related B "+t.Name())
	cleanupDagIssues(t, a, b)

	addDependencyTypedForTest(t, a, b, "related", http.StatusOK)
	// A related-waits B; B gating-waits A is allowed because the gating graph
	// stays acyclic.
	addDependencyTypedForTest(t, b, a, "blocked_by", http.StatusOK)
	// Promoting A -> B now would close a real gating loop.
	addDependencyTypedForTest(t, a, b, "blocked_by", http.StatusConflict)
}

// TestRelatedEdgePromotesToGating: adding an edge that already exists as
// 'related' with a gating type must promote it instead of silently keeping the
// non-gating row, and the promotion must start gating claims immediately.
func TestRelatedEdgePromotesToGating(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	runtimeID, agentID := newDagRuntime(t)
	a := dbfx.Issue(t, "DAG promote A "+t.Name())
	b := dbfx.Issue(t, "DAG promote B "+t.Name())
	cleanupDagIssues(t, a, b)

	if created, typ, gating := addDependencyTypedForTest(t, a, b, "related", http.StatusOK); !created || typ != "related" || gating {
		t.Fatalf("related add = created %v type %q gating %v", created, typ, gating)
	}
	dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": a, "status": "queued"})
	firstTask, _, _, _ := claimAgentInstructionsForTest(t, runtimeID)
	if firstTask == "" {
		t.Fatal("a related edge must not gate the claim")
	}
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE id = $1`, firstTask)

	created, typ, gating := addDependencyTypedForTest(t, a, b, "blocked_by", http.StatusOK)
	if created || typ != "blocked_by" || !gating {
		t.Fatalf("promoted add = created %v type %q gating %v", created, typ, gating)
	}
	dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": a, "status": "queued"})
	if taskID, _, _, _ := claimAgentInstructionsForTest(t, runtimeID); taskID != "" {
		t.Fatalf("promoted edge did not gate the claim: %s", taskID)
	}
	setIssueStatusDirect(t, b, "done")
	if taskID, _, _, _ := claimAgentInstructionsForTest(t, runtimeID); taskID == "" {
		t.Fatal("task must be claimable after the prerequisite closed")
	}
}

func TestConcurrentEdgesCannotFormCycle(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	a := dbfx.Issue(t, "DAG concurrent A "+t.Name())
	b := dbfx.Issue(t, "DAG concurrent B "+t.Name())
	cleanupDagIssues(t, a, b)

	makeRequest := func(issueID, dependsOn string) *http.Request {
		req := newRequest(http.MethodPost, "/api/issues/"+issueID+"/dependencies", map[string]any{
			"depends_on_issue_id": dependsOn,
		})
		return withURLParam(req, "id", issueID)
	}

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	post := func(req *http.Request) {
		<-start
		w := httptest.NewRecorder()
		testHandler.AddIssueDependency(w, req)
		results <- result{code: w.Code, body: w.Body.String()}
	}
	go post(makeRequest(a, b))
	go post(makeRequest(b, a))
	close(start)

	first, second := <-results, <-results
	codes := map[int]int{first.code: 1}
	codes[second.code]++
	if codes[http.StatusOK] != 1 || codes[http.StatusConflict] != 1 {
		t.Fatalf("concurrent adds = %d and %d, want one 200 and one 409: %s / %s",
			first.code, second.code, first.body, second.body)
	}
	if n := dbfx.Count(t, `
		SELECT count(*) FROM issue_dependency
		WHERE (issue_id = $1 AND depends_on_issue_id = $2)
		   OR (issue_id = $2 AND depends_on_issue_id = $1)
	`, a, b); n != 1 {
		t.Fatalf("edges = %d, want exactly one", n)
	}
}

// ── Claim gating ────────────────────────────────────────────────────────────

func TestBlockedIssueTaskWaitsThenClaimsOnce(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	runtimeID, agentID := newDagRuntime(t)
	a := dbfx.Issue(t, "DAG blocked A "+t.Name())
	b := dbfx.Issue(t, "DAG blocked B "+t.Name())
	cleanupDagIssues(t, a, b)
	addDependencyForTest(t, a, b, http.StatusOK)

	dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   a,
		"status":     "queued",
	})

	if taskID, _, _, _ := claimAgentInstructionsForTest(t, runtimeID); taskID != "" {
		t.Fatalf("task claimed before the prerequisite closed: %s", taskID)
	}

	setIssueStatusDirect(t, b, "done")

	taskID, _, _, _ := claimAgentInstructionsForTest(t, runtimeID)
	if taskID == "" {
		t.Fatal("task was not claimable after the prerequisite closed")
	}
	if again, _, _, _ := claimAgentInstructionsForTest(t, runtimeID); again != "" {
		t.Fatalf("task claimed twice: %s", again)
	}
}

func TestDependencySatisfiedByAcceptedDelegation(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	runtimeID, agentID := newDagRuntime(t)
	a := dbfx.Issue(t, "DAG delegation A "+t.Name())
	b := dbfx.Issue(t, "DAG delegation B "+t.Name())
	cleanupDagIssues(t, a, b)

	// B is still todo; its accepted delegation is what satisfies A. Delegation
	// rows deliberately have no FK to issues/agents, so a direct insert is the
	// isolated way to reproduce an accepted-but-unclosed prerequisite.
	dbfx.Exec(t, `
		INSERT INTO squad_delegation (
			workspace_id, squad_id, parent_issue_id, child_issue_id,
			leader_agent_id, worker_agent_id, leader_task_id,
			goal, acceptance, status, dedupe_key
		) VALUES (
			$1, gen_random_uuid(), $2, $3,
			gen_random_uuid(), gen_random_uuid(), gen_random_uuid(),
			'accepted prerequisite', 'tests pass', 'accepted', 'test:' || gen_random_uuid()
		)
	`, testWorkspaceID, a, b)

	addDependencyForTest(t, a, b, http.StatusOK)
	dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   a,
		"status":     "queued",
	})

	if taskID, _, _, _ := claimAgentInstructionsForTest(t, runtimeID); taskID == "" {
		t.Fatal("task must be claimable when the prerequisite delegation is accepted")
	}

	var resp struct {
		Dependencies []struct {
			Satisfied    bool   `json:"satisfied"`
			SatisfiedVia string `json:"satisfied_via"`
		} `json:"dependencies"`
	}
	req := newRequest(http.MethodGet, "/api/issues/"+a+"/dependencies", nil)
	req = withURLParam(req, "id", a)
	testutil.Call(t, testHandler.ListIssueDependencies, req).Want(http.StatusOK).JSON(&resp)
	if len(resp.Dependencies) != 1 ||
		!resp.Dependencies[0].Satisfied || resp.Dependencies[0].SatisfiedVia != "delegation" {
		t.Fatalf("dependencies = %+v, want satisfied via delegation", resp.Dependencies)
	}
}

// ── dependencies_done rule ──────────────────────────────────────────────────

func TestDependencyRuleWakesAgentOnce(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	_, agentID := newDagRuntime(t)
	a := dbfx.Issue(t, "DAG wake A "+t.Name(), testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentID,
	})
	b := dbfx.Issue(t, "DAG wake B "+t.Name())
	cleanupDagIssues(t, a, b)

	addDependencyForTest(t, a, b, http.StatusOK)
	armDependencyRuleNow(t, a)
	setIssueStatusDirect(t, b, "done")

	runWakeupTick(t)
	if n := dependencyRuleRuns(t, a); n != 1 {
		t.Fatalf("dependency wakeup runs = %d, want 1", n)
	}
	runWakeupTick(t)
	if n := dependencyRuleRuns(t, a); n != 1 {
		t.Fatalf("dependency wakeup runs = %d after a second tick, want still 1", n)
	}
}

func TestDependencyRuleNotifiesMemberAssignee(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	a := dbfx.Issue(t, "DAG member A "+t.Name(), testutil.Cols{
		"assignee_type": "member",
		"assignee_id":   testUserID,
	})
	b := dbfx.Issue(t, "DAG member B "+t.Name())
	cleanupDagIssues(t, a, b)

	addDependencyForTest(t, a, b, http.StatusOK)
	armDependencyRuleNow(t, a)
	setIssueStatusDirect(t, b, "done")

	runWakeupTick(t)

	if n := dbfx.Count(t, `
		SELECT count(*) FROM inbox_item
		WHERE issue_id = $1 AND recipient_id = $2 AND type = 'dependencies_done'
	`, a, testUserID); n != 1 {
		t.Fatalf("dependencies_done inbox items = %d, want 1", n)
	}
	if n := dependencyRuleRuns(t, a); n != 0 {
		t.Fatalf("member assignee must not get an agent run, got %d", n)
	}
}

// TestDependencyRuleRearmDoesNotFireWhenAlreadySatisfied: removing the last
// gating edge disarms the rule and clears its state; re-adding a prerequisite
// that is already satisfied must re-baseline, not look like a fresh unblock.
func TestDependencyRuleRearmDoesNotFireWhenAlreadySatisfied(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	_, agentID := newDagRuntime(t)
	a := dbfx.Issue(t, "DAG rearm A "+t.Name(), testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentID,
	})
	b := dbfx.Issue(t, "DAG rearm B "+t.Name(), testutil.Cols{"status": "done"})
	cleanupDagIssues(t, a, b)

	addDependencyForTest(t, a, b, http.StatusOK)
	removeDependencyForTest(t, a, b, http.StatusOK)
	addDependencyForTest(t, a, b, http.StatusOK)
	armDependencyRuleNow(t, a)

	runWakeupTick(t)
	if n := dependencyRuleRuns(t, a); n != 0 {
		t.Fatalf("re-armed rule for an already-satisfied gate fired %d runs, want none", n)
	}
}

func TestDependencyRuleDoesNotFireWhenAlreadySatisfied(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	_, agentID := newDagRuntime(t)
	a := dbfx.Issue(t, "DAG ready A "+t.Name(), testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentID,
	})
	b := dbfx.Issue(t, "DAG ready B "+t.Name(), testutil.Cols{"status": "done"})
	cleanupDagIssues(t, a, b)

	addDependencyForTest(t, a, b, http.StatusOK)
	armDependencyRuleNow(t, a)

	runWakeupTick(t)
	if n := dependencyRuleRuns(t, a); n != 0 {
		t.Fatalf("already-satisfied rule fired %d runs, want none", n)
	}
}
