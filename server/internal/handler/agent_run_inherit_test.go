package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestLoadRunSkills_ProjectionInheritsSourceAndLetsProjectWin(t *testing.T) {
	requireDB(t)
	sourceID := dbfx.Agent(t, "inherit-source", testRuntimeID)
	var projectID string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('inherit-project', 'inherit-project', '', 'INH')
		RETURNING id::text
	`).Scan(&projectID); err != nil {
		t.Fatalf("create project workspace: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent WHERE workspace_id = $1`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM skill WHERE workspace_id = $1`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, projectID)
	})
	projectionID := dbfx.Agent(t, "inherit-projection", "", testutil.Cols{
		"workspace_id":    projectID,
		"source_agent_id": sourceID,
	})
	assignSkillNamed(t, sourceID, testWorkspaceID, "sql-gateway", "org-sql")
	assignSkillNamed(t, sourceID, testWorkspaceID, "org-only", "org-only")
	assignSkillNamed(t, projectionID, projectID, "sql-gateway", "project-sql")

	got, err := testHandler.TaskService.LoadRunSkills(context.Background(), parseUUID(projectionID))
	if err != nil {
		t.Fatalf("LoadRunSkills: %v", err)
	}
	byName := map[string]string{}
	for _, skill := range got {
		byName[skill.Name] = skill.Content
	}
	if byName["sql-gateway"] != "project-sql" {
		t.Fatalf("sql-gateway content = %q, want project override", byName["sql-gateway"])
	}
	if byName["org-only"] != "org-only" {
		t.Fatalf("projection did not inherit org-only skill: %+v", byName)
	}
}

func TestMcpConfigForRun_ProjectionInheritsSourceWithoutWritingTheRow(t *testing.T) {
	requireDB(t)
	sourceID := dbfx.Agent(t, "mcp-source", testRuntimeID)
	projectionID := dbfx.Agent(t, "mcp-projection", testRuntimeID, testutil.Cols{
		"source_agent_id": sourceID,
		"mcp_config":      testutil.Raw(`'{}'::jsonb`),
	})
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent SET mcp_config = $2 WHERE id = $1
	`, sourceID, []byte(`{"mcpServers":{"org-sql":{"url":"https://org.example"}}}`)); err != nil {
		t.Fatalf("set source mcp: %v", err)
	}

	agent, err := testHandler.Queries.GetAgent(context.Background(), parseUUID(projectionID))
	if err != nil {
		t.Fatalf("load projection: %v", err)
	}
	got, err := testHandler.mcpConfigForRun(context.Background(), agent)
	if err != nil {
		t.Fatalf("mcpConfigForRun: %v", err)
	}
	var doc struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("decode mcp: %v (%s)", err, got)
	}
	if _, ok := doc.McpServers["org-sql"]; !ok {
		t.Fatalf("projection run mcp = %s, want inherited org-sql", got)
	}

	var stored string
	if err := testPool.QueryRow(context.Background(), `SELECT mcp_config::text FROM agent WHERE id = $1`, projectionID).Scan(&stored); err != nil {
		t.Fatalf("read stored mcp: %v", err)
	}
	if stored != "{}" {
		t.Fatalf("projection row mcp_config = %s, want secrets to stay off the project row", stored)
	}
}

func TestClaim_ProjectionCarriesSourceSkillsAndMCP(t *testing.T) {
	requireDB(t)
	sourceID := dbfx.Agent(t, "claim-source", testRuntimeID)
	projectionID := dbfx.Agent(t, "claim-projection", testRuntimeID, testutil.Cols{
		"source_agent_id": sourceID,
	})
	assignSkillNamed(t, sourceID, testWorkspaceID, "claim-org-skill", "from-org")
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent SET mcp_config = $2 WHERE id = $1
	`, sourceID, []byte(`{"mcpServers":{"claim-org":{"url":"https://org.example"}}}`)); err != nil {
		t.Fatalf("set source mcp: %v", err)
	}

	issueID := dbfx.Issue(t, "projection claim inherit")
	taskID := dbfx.Task(t, projectionID, testutil.Cols{
		"issue_id": issueID, "runtime_id": testRuntimeID, "status": "dispatched",
	})
	task, err := testHandler.Queries.GetAgentTask(context.Background(), parseUUID(taskID))
	if err != nil {
		t.Fatalf("load task: %v", err)
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(context.Background(), parseUUID(testRuntimeID))
	if err != nil {
		t.Fatalf("load runtime: %v", err)
	}
	req := newOwnerDaemonRequest(http.MethodPost, "/claim", nil)
	resp, _, _, _, _, failure := testHandler.buildClaimedTaskResponse(req, &task, runtime, testRuntimeID, testWorkspaceID)
	if failure != nil {
		t.Fatalf("claim: %+v", failure)
	}
	if resp.Agent == nil {
		t.Fatal("claim missing agent payload")
	}
	found := false
	for _, skill := range resp.Agent.Skills {
		if skill.Name == "claim-org-skill" {
			found = true
		}
	}
	if !found {
		t.Fatalf("claim skills = %+v, want inherited claim-org-skill", resp.Agent.Skills)
	}
	if !jsonContainsServer(resp.Agent.McpConfig, "claim-org") {
		t.Fatalf("claim mcp = %s, want inherited claim-org", resp.Agent.McpConfig)
	}
}

func assignSkillNamed(t *testing.T, agentID, workspaceID, name, content string) {
	t.Helper()
	ctx := context.Background()
	var skillID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO skill (workspace_id, name, description, content, created_by)
		VALUES ($1, $2, '', $3, $4)
		RETURNING id
	`, workspaceID, name, content, testUserID).Scan(&skillID); err != nil {
		t.Fatalf("create skill %s: %v", name, err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_skill WHERE skill_id = $1`, skillID)
		testPool.Exec(context.Background(), `DELETE FROM skill WHERE id = $1`, skillID)
	})
	if _, err := testPool.Exec(ctx, `INSERT INTO agent_skill (agent_id, skill_id) VALUES ($1, $2)`, agentID, skillID); err != nil {
		t.Fatalf("assign skill %s: %v", name, err)
	}
}

func jsonContainsServer(raw json.RawMessage, name string) bool {
	var doc struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	_, ok := doc.McpServers[name]
	return ok
}
