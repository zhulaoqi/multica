package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentProgress_RequiresTaskTokenAndOriginator(t *testing.T) {
	requireDB(t)

	human := newRequestAs(testUserID, http.MethodGet, "/api/agent/progress?workspace=handler-tests", nil)
	testutil.Call(t, testHandler.AgentProgress, human).Want(http.StatusForbidden)

	agentID := dbfx.Agent(t, "progress-no-originator", testRuntimeID)
	taskID := dbfx.Task(t, agentID, testutil.Cols{"status": "running", "runtime_id": testRuntimeID})
	req := progressTaskRequest(taskID, testUserID, "handler-tests")
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusForbidden)
}

func TestAgentProgress_AskerSeesJoinedProject(t *testing.T) {
	requireDB(t)
	fx := newProgressFixture(t, "progress-join")

	// The task token's user is the runtime owner. Authorization must follow
	// the person asking, not that owner. The agent also has to belong to the
	// project it is asked about.
	placeProgressAgentInProject(t, fx)
	req := progressTaskRequest(fx.taskID, fx.outsiderID, fx.projectSlug)
	var body progressResponse
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusOK).JSON(&body)
	if body.Workspace.Slug != fx.projectSlug {
		t.Fatalf("workspace slug = %q, want %q", body.Workspace.Slug, fx.projectSlug)
	}
	if len(body.Issues) != 1 || body.Issues[0].Title != fx.issueTitle {
		t.Fatalf("issues = %+v, want the project issue", body.Issues)
	}
	raw, _ := json.Marshal(body)
	if json.Valid(raw) && containsJSONKey(raw, "description") {
		t.Fatalf("progress payload leaked a description: %s", raw)
	}
}

func TestAgentProgress_HidesWorkspaceAskerCannotEnter(t *testing.T) {
	requireDB(t)
	fx := newProgressFixture(t, "progress-deny")

	// Runtime owner is in the project. The person asking is not.
	req := progressTaskRequest(fx.taskID, fx.runtimeOwner, fx.projectSlug)
	req = withProgressOriginator(t, req, fx.outsiderID)
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusNotFound)
}

func TestAgentProgress_ReadsWorkspaceWhereTheRunningAgentBelongs(t *testing.T) {
	requireDB(t)
	fx := newProgressFixture(t, "progress-belong")

	req := progressTaskRequest(fx.taskID, fx.askerID, fx.projectSlug)
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusNotFound)

	projectID := progressProjectID(t, fx.projectSlug)
	projectionID := dbfx.Agent(t, "progress-belong-projection", "", testutil.Cols{
		"workspace_id":    projectID,
		"source_agent_id": fx.agentID,
	})
	_ = projectionID

	var body progressResponse
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusOK).JSON(&body)
	if body.Workspace == nil || body.Workspace.Slug != fx.projectSlug {
		t.Fatalf("workspace = %+v, want %s", body.Workspace, fx.projectSlug)
	}
	if len(body.Issues) != 1 || body.Issues[0].Title != fx.issueTitle {
		t.Fatalf("issues = %+v, want the project issue", body.Issues)
	}
}

func TestAgentProgress_ListsOnlyAskerWorkspaces(t *testing.T) {
	requireDB(t)
	fx := newProgressFixture(t, "progress-list")

	req := progressTaskRequest(fx.taskID, fx.outsiderID, "")
	var body progressResponse
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusOK).JSON(&body)
	for _, ws := range body.Workspaces {
		if ws.Slug == fx.projectSlug {
			t.Fatalf("listed %s before the agent belonged to it", fx.projectSlug)
		}
	}

	placeProgressAgentInProject(t, fx)
	body = progressResponse{}
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusOK).JSON(&body)
	seen := map[string]bool{}
	for _, ws := range body.Workspaces {
		seen[ws.Slug] = true
	}
	if !seen[fx.projectSlug] {
		t.Fatalf("asker workspaces = %+v, want %s", body.Workspaces, fx.projectSlug)
	}

	req = withProgressOriginator(t, progressTaskRequest(fx.taskID, fx.runtimeOwner, ""), fx.outsiderID)
	body = progressResponse{}
	testutil.Call(t, testHandler.AgentProgress, req).Want(http.StatusOK).JSON(&body)
	for _, ws := range body.Workspaces {
		if ws.Slug == fx.projectSlug {
			t.Fatalf("outsider listed project %s", fx.projectSlug)
		}
	}
}

type progressFixture struct {
	runtimeOwner string
	askerID      string
	outsiderID   string
	projectSlug  string
	issueTitle   string
	taskID       string
	agentID      string
}

func newProgressFixture(t *testing.T, slug string) progressFixture {
	t.Helper()
	ctx := context.Background()
	asker := createPermissionTestMember(t, slug+"-asker@example.com")
	outsider := createPermissionTestMember(t, slug+"-outsider@example.com")

	var projectID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ($1, $2, '', 'PRG')
		RETURNING id::text
	`, slug+"-project", slug).Scan(&projectID); err != nil {
		t.Fatalf("create project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE workspace_id = $1`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM member WHERE workspace_id = $1`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, projectID)
	})
	if _, err := testPool.Exec(ctx, `
		INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'member'), ($1, $3, 'owner')
	`, projectID, asker, testUserID); err != nil {
		t.Fatalf("join project: %v", err)
	}

	title := slug + " shipping"
	dbfx.Issue(t, title, testutil.Cols{
		"workspace_id": projectID,
		"creator_id":   asker,
		"status":       "in_progress",
	})

	agentID := dbfx.Agent(t, slug+"-bot", testRuntimeID)
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"status":              "running",
		"runtime_id":          testRuntimeID,
		"originator_user_id":  asker,
		"accountable_user_id": asker,
	})
	return progressFixture{
		runtimeOwner: testUserID,
		askerID:      asker,
		outsiderID:   outsider,
		projectSlug:  slug,
		issueTitle:   title,
		taskID:       taskID,
		agentID:      agentID,
	}
}

func placeProgressAgentInProject(t *testing.T, fx progressFixture) {
	t.Helper()
	dbfx.Agent(t, fx.projectSlug+"-projection", "", testutil.Cols{
		"workspace_id":    progressProjectID(t, fx.projectSlug),
		"source_agent_id": fx.agentID,
	})
}

func progressProjectID(t *testing.T, slug string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(), `SELECT id::text FROM workspace WHERE slug = $1`, slug).Scan(&id); err != nil {
		t.Fatalf("load project %s: %v", slug, err)
	}
	return id
}

func progressTaskRequest(taskID, userID, workspace string) *http.Request {
	path := "/api/agent/progress"
	if workspace != "" {
		path += "?workspace=" + workspace
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-User-ID", userID)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Task-ID", taskID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	return req
}

func withProgressOriginator(t *testing.T, req *http.Request, originatorID string) *http.Request {
	t.Helper()
	taskID := req.Header.Get("X-Task-ID")
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent_task_queue SET originator_user_id = $2, accountable_user_id = $2 WHERE id = $1
	`, taskID, originatorID); err != nil {
		t.Fatalf("set originator: %v", err)
	}
	return req
}

func containsJSONKey(raw []byte, key string) bool {
	var walk func(any) bool
	walk = func(v any) bool {
		switch typed := v.(type) {
		case map[string]any:
			if _, ok := typed[key]; ok {
				return true
			}
			for _, child := range typed {
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range typed {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return false
	}
	return walk(decoded)
}
