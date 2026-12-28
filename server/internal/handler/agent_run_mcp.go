package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// mcpConfigForRun is the MCP document a claimed task receives. A projection
// inherits the organization source's servers at claim time; the project row
// stays empty so project admins cannot read those credentials. A server bound
// on the projection wins when both sides use the same name.
func (h *Handler) mcpConfigForRun(ctx context.Context, agent db.Agent) (json.RawMessage, error) {
	local, err := h.resolveStoredAgentMcp(ctx, agent)
	if err != nil {
		return passthroughAgentMcpConfig(json.RawMessage(agent.McpConfig)), err
	}
	if !agent.SourceAgentID.Valid {
		return local, nil
	}
	source, err := h.Queries.GetAgent(ctx, agent.SourceAgentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return local, nil
		}
		return local, fmt.Errorf("load source agent mcp: %w", err)
	}
	inherited, err := h.resolveStoredAgentMcp(ctx, source)
	if err != nil {
		return local, err
	}
	merged, err := mergeMCPOverlay(inherited, local)
	if err != nil {
		return inherited, err
	}
	return merged, nil
}

func (h *Handler) resolveStoredAgentMcp(ctx context.Context, agent db.Agent) (json.RawMessage, error) {
	var mcpConfig json.RawMessage
	if agent.McpConfig != nil {
		mcpConfig = json.RawMessage(agent.McpConfig)
	}
	bound, err := h.Queries.ListEnabledAgentMcpServers(ctx, agent.ID)
	if err != nil {
		return passthroughAgentMcpConfig(mcpConfig), fmt.Errorf("list agent mcp servers: %w", err)
	}
	if len(bound) == 0 {
		return passthroughAgentMcpConfig(mcpConfig), nil
	}
	bindings := make([]WorkspaceMcpBinding, 0, len(bound))
	for _, server := range bound {
		bindings = append(bindings, WorkspaceMcpBinding{Name: server.Name, Config: json.RawMessage(server.Config)})
	}
	resolved, err := ResolveAgentMcpConfig(bindings, mcpConfig)
	if err != nil {
		return passthroughAgentMcpConfig(mcpConfig), err
	}
	return resolved, nil
}

func logRunMcpFallback(taskID, agentID string, err error) {
	slog.Warn("daemon claim: resolve run mcp failed; using agent mcp_config",
		"task_id", taskID, "agent_id", agentID, "error", err)
}
