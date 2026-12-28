package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestTaskTokenReadsWorkspaceTheAgentBelongsTo(t *testing.T) {
	requireDB(t)
	fx := newProgressFixture(t, "agent-read")
	projectID := progressProjectID(t, fx.projectSlug)

	listReq := progressTaskRequest(fx.taskID, fx.runtimeOwner, "")
	listReq.URL.Path = "/api/workspaces"
	var listed []WorkspaceResponse
	testutil.Call(t, testHandler.ListWorkspaces, listReq).Want(http.StatusOK).JSON(&listed)
	for _, ws := range listed {
		if ws.Slug == fx.projectSlug {
			t.Fatalf("listed %s before the agent belonged to it", fx.projectSlug)
		}
	}

	get := chi.NewRouter()
	get.With(middleware.RequireWorkspaceViewerFromURL(testHandler.Queries, "id")).Get("/api/workspaces/{id}", testHandler.GetWorkspace)
	denied := progressTaskRequest(fx.taskID, fx.runtimeOwner, "")
	denied.Method = http.MethodGet
	denied.URL.Path = "/api/workspaces/" + projectID
	deniedRec := httptest.NewRecorder()
	get.ServeHTTP(deniedRec, denied)
	if deniedRec.Code != http.StatusNotFound {
		t.Fatalf("get before projection: status %d body %s", deniedRec.Code, deniedRec.Body.String())
	}

	placeProgressAgentInProject(t, fx)

	listed = nil
	testutil.Call(t, testHandler.ListWorkspaces, listReq).Want(http.StatusOK).JSON(&listed)
	seen := false
	for _, ws := range listed {
		if ws.Slug == fx.projectSlug {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("listed workspaces = %+v, want %s", listed, fx.projectSlug)
	}

	allowed := progressTaskRequest(fx.taskID, fx.runtimeOwner, "")
	allowed.URL.Path = "/api/workspaces/" + projectID
	allowedRec := httptest.NewRecorder()
	get.ServeHTTP(allowedRec, allowed)
	if allowedRec.Code != http.StatusOK {
		t.Fatalf("get after projection: status %d body %s", allowedRec.Code, allowedRec.Body.String())
	}
	var body WorkspaceResponse
	if err := json.Unmarshal(allowedRec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	if body.Slug != fx.projectSlug {
		t.Fatalf("workspace slug = %q, want %q", body.Slug, fx.projectSlug)
	}

	issues := chi.NewRouter()
	issues.With(middleware.RequireWorkspaceMember(testHandler.Queries)).Get("/api/issues", testHandler.ListIssues)
	issueReq := progressTaskRequest(fx.taskID, fx.runtimeOwner, "")
	issueReq.URL.Path = "/api/issues"
	issueReq.Header.Set(middleware.TaskTokenReadWorkspaceHeader, projectID)
	issueRec := httptest.NewRecorder()
	issues.ServeHTTP(issueRec, issueReq)
	if issueRec.Code != http.StatusOK {
		t.Fatalf("list issues: status %d body %s", issueRec.Code, issueRec.Body.String())
	}
	var issueBody struct {
		Issues []struct {
			Title string `json:"title"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(issueRec.Body.Bytes(), &issueBody); err != nil {
		t.Fatalf("decode issues: %v", err)
	}
	found := false
	for _, issue := range issueBody.Issues {
		if issue.Title == fx.issueTitle {
			found = true
		}
	}
	if !found {
		t.Fatalf("issues = %+v, want %q", issueBody.Issues, fx.issueTitle)
	}

	write := chi.NewRouter()
	write.With(middleware.RequireWorkspaceViewerFromURL(testHandler.Queries, "id")).Post("/api/workspaces/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	writeReq := progressTaskRequest(fx.taskID, fx.runtimeOwner, "")
	writeReq.Method = http.MethodPost
	writeReq.URL.Path = "/api/workspaces/" + projectID
	writeRec := httptest.NewRecorder()
	write.ServeHTTP(writeRec, writeReq)
	if writeRec.Code != http.StatusForbidden {
		t.Fatalf("write to another workspace: status %d, want 403", writeRec.Code)
	}
}
