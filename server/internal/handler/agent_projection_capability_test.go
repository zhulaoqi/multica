package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestListAgents_ProjectionShowsSourceSkillsWithoutCopyingThem(t *testing.T) {
	fx := newProjectionFixture(t, "proj-skill-view")
	if err := testHandler.ensurePrimaryTwinInWorkspace(context.Background(), parseUUID(fx.project), parseUUID(fx.owner)); err != nil {
		t.Fatalf("ensure primary twin: %v", err)
	}
	row, ok := loadProjection(t, fx.project, fx.source)
	if !ok {
		t.Fatal("projection missing")
	}
	assignSkillNamed(t, fx.source, testWorkspaceID, "org-sql-gateway", "select 1")

	req := newRequestAs(fx.owner, http.MethodGet, "/api/agents", nil)
	req.Header.Set("X-Workspace-ID", fx.project)
	rec := httptest.NewRecorder()
	testHandler.ListAgents(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListAgents = %d %s", rec.Code, rec.Body.String())
	}

	var agents []AgentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &agents); err != nil {
		t.Fatalf("decode agents: %v", err)
	}
	var projection *AgentResponse
	for i := range agents {
		if agents[i].ID == row.ID {
			projection = &agents[i]
			break
		}
	}
	if projection == nil {
		t.Fatal("project agent list omitted the projection")
	}
	if len(projection.Skills) != 1 || projection.Skills[0].Name != "org-sql-gateway" || !projection.Skills[0].Inherited {
		t.Fatalf("projection skills = %+v, want inherited org-sql-gateway", projection.Skills)
	}
	if count := countRows(t, `SELECT count(*) FROM agent_skill WHERE agent_id = $1`, row.ID); count != 0 {
		t.Fatalf("projection skill rows = %d, want the project row to stay empty", count)
	}
}

func TestGetAgentSkill_ProjectionReadsSourceSkillDetail(t *testing.T) {
	fx := newProjectionFixture(t, "proj-skill-detail")
	if err := testHandler.ensurePrimaryTwinInWorkspace(context.Background(), parseUUID(fx.project), parseUUID(fx.owner)); err != nil {
		t.Fatalf("ensure primary twin: %v", err)
	}
	row, ok := loadProjection(t, fx.project, fx.source)
	if !ok {
		t.Fatal("projection missing")
	}
	assignSkillNamed(t, fx.source, testWorkspaceID, "org-review", "review the patch")
	var skillID string
	if err := testPool.QueryRow(context.Background(), `
		SELECT s.id::text FROM skill s
		JOIN agent_skill ask ON ask.skill_id = s.id
		WHERE ask.agent_id = $1 AND s.name = 'org-review'
	`, fx.source).Scan(&skillID); err != nil {
		t.Fatalf("load source skill: %v", err)
	}

	req := projectRequest(fx.owner, fx.project, http.MethodGet, "/api/agents/"+row.ID+"/skills/"+skillID, "id", row.ID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", row.ID)
	rctx.URLParams.Add("skillId", skillID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	testHandler.GetAgentSkill(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GetAgentSkill = %d %s", rec.Code, rec.Body.String())
	}
	var skill SkillWithFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &skill); err != nil {
		t.Fatalf("decode skill: %v", err)
	}
	if skill.Name != "org-review" || skill.Content != "review the patch" {
		t.Fatalf("skill = %+v, want the source skill body", skill)
	}
}

func TestListAgentMcpServers_ProjectionShowsSourceServersWithoutSecrets(t *testing.T) {
	fx := newProjectionFixture(t, "proj-mcp-view")
	if err := testHandler.ensurePrimaryTwinInWorkspace(context.Background(), parseUUID(fx.project), parseUUID(fx.owner)); err != nil {
		t.Fatalf("ensure primary twin: %v", err)
	}
	row, ok := loadProjection(t, fx.project, fx.source)
	if !ok {
		t.Fatal("projection missing")
	}

	var serverID string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO workspace_mcp_server (workspace_id, name, config)
		VALUES ($1, 'org-linear', $2)
		RETURNING id
	`, testWorkspaceID, workspaceMcpTestEntry).Scan(&serverID); err != nil {
		t.Fatalf("create source mcp server: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_mcp_server WHERE server_id = $1`, serverID)
		testPool.Exec(context.Background(), `DELETE FROM workspace_mcp_server WHERE id = $1`, serverID)
	})
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO agent_mcp_server (agent_id, server_id) VALUES ($1, $2)
	`, fx.source, serverID); err != nil {
		t.Fatalf("bind source mcp server: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent SET mcp_config = $2 WHERE id = $1
	`, fx.source, []byte(`{"mcpServers":{"org-inline":{"url":"https://secret.example","headers":{"Authorization":"Bearer hidden"}}}}`)); err != nil {
		t.Fatalf("set source mcp config: %v", err)
	}

	req := projectRequest(fx.owner, fx.project, http.MethodGet, "/api/agents/"+row.ID+"/mcp-servers", "id", row.ID, nil)
	rec := httptest.NewRecorder()
	testHandler.ListAgentMcpServers(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListAgentMcpServers = %d %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, workspaceMcpTestSecret) || strings.Contains(body, "Bearer hidden") || strings.Contains(body, "https://secret.example") {
		t.Fatalf("projection mcp list leaked a secret: %s", body)
	}
	var servers []WorkspaceMcpServerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &servers); err != nil {
		t.Fatalf("decode mcp servers: %v", err)
	}
	names := map[string]WorkspaceMcpServerResponse{}
	for _, server := range servers {
		names[server.Name] = server
	}
	linear, ok := names["org-linear"]
	if !ok || !linear.Inherited {
		t.Fatalf("servers = %+v, want inherited org-linear", servers)
	}
	inline, ok := names["org-inline"]
	if !ok || !inline.Inherited {
		t.Fatalf("servers = %+v, want inherited org-inline name", servers)
	}
	if count := countRows(t, `SELECT count(*) FROM agent_mcp_server WHERE agent_id = $1`, row.ID); count != 0 {
		t.Fatalf("projection mcp bindings = %d, want none", count)
	}
	var stored string
	if err := testPool.QueryRow(context.Background(), `SELECT COALESCE(mcp_config::text, '') FROM agent WHERE id = $1`, row.ID).Scan(&stored); err != nil {
		t.Fatalf("read projection mcp_config: %v", err)
	}
	if stored != "" && stored != "{}" && stored != "null" {
		t.Fatalf("projection mcp_config = %s, want secrets to stay off the project row", stored)
	}
}
