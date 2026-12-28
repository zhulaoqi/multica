package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"

	"errors"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// displayAgentSkills returns the skills a settings page should show. A
// projection reads its organization source and marks those rows inherited.
// A skill bound on the projection itself wins when both sides use the name.
func (h *Handler) displayAgentSkills(ctx context.Context, agent db.Agent) ([]AgentSkillSummary, error) {
	local, err := h.Queries.ListAgentSkillSummaries(ctx, agent.ID)
	if err != nil {
		return nil, err
	}
	out := make([]AgentSkillSummary, 0, len(local))
	seen := map[string]struct{}{}
	for _, skill := range local {
		out = append(out, AgentSkillSummary{
			ID:          uuidToString(skill.ID),
			Name:        skill.Name,
			Description: skill.Description,
			Enabled:     skill.Enabled,
		})
		seen[skill.Name] = struct{}{}
	}
	if !agent.SourceAgentID.Valid {
		return out, nil
	}
	source, err := h.Queries.ListAgentSkillSummaries(ctx, agent.SourceAgentID)
	if err != nil {
		return nil, err
	}
	for _, skill := range source {
		if _, exists := seen[skill.Name]; exists {
			continue
		}
		out = append(out, AgentSkillSummary{
			ID:          uuidToString(skill.ID),
			Name:        skill.Name,
			Description: skill.Description,
			Enabled:     skill.Enabled,
			Inherited:   true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (h *Handler) displayAgentSkillSummaries(ctx context.Context, agent db.Agent) ([]SkillSummaryResponse, error) {
	local, err := h.Queries.ListAgentSkillSummaries(ctx, agent.ID)
	if err != nil {
		return nil, err
	}
	resp := make([]SkillSummaryResponse, 0, len(local))
	seen := map[string]struct{}{}
	for _, skill := range local {
		item := skillSummaryToResponse(skill.ID, skill.WorkspaceID, skill.Name, skill.Description, skill.Config, skill.CreatedBy, skill.CreatedAt, skill.UpdatedAt)
		enabled := skill.Enabled
		item.Enabled = &enabled
		resp = append(resp, item)
		seen[skill.Name] = struct{}{}
	}
	if !agent.SourceAgentID.Valid {
		return resp, nil
	}
	source, err := h.Queries.ListAgentSkillSummaries(ctx, agent.SourceAgentID)
	if err != nil {
		return nil, err
	}
	for _, skill := range source {
		if _, exists := seen[skill.Name]; exists {
			continue
		}
		item := skillSummaryToResponse(skill.ID, skill.WorkspaceID, skill.Name, skill.Description, skill.Config, skill.CreatedBy, skill.CreatedAt, skill.UpdatedAt)
		enabled := skill.Enabled
		item.Enabled = &enabled
		item.Inherited = true
		resp = append(resp, item)
	}
	sort.Slice(resp, func(i, j int) bool { return resp[i].Name < resp[j].Name })
	return resp, nil
}

// GetAgentSkill returns one skill assigned to this agent. A projection may
// read a skill that is bound only on its organization source. The skill stays
// in the organization workspace; this read does not copy it.
func (h *Handler) GetAgentSkill(w http.ResponseWriter, r *http.Request) {
	agent, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	skillID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "skillId"), "skill id")
	if !ok {
		return
	}
	if !h.agentCanReadSkill(r.Context(), agent, skillID) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	skill, err := h.Queries.GetSkill(r.Context(), skillID)
	if err != nil {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	files, err := h.Queries.ListSkillFiles(r.Context(), skill.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list skill files")
		return
	}
	fileResps := make([]SkillFileResponse, len(files))
	for i, file := range files {
		fileResps[i] = skillFileToResponse(file)
	}
	writeJSON(w, http.StatusOK, SkillWithFilesResponse{
		SkillResponse: skillToResponse(skill),
		Files:         fileResps,
	})
}

func (h *Handler) agentCanReadSkill(ctx context.Context, agent db.Agent, skillID pgtype.UUID) bool {
	if h.agentHasSkill(ctx, agent.ID, skillID) {
		return true
	}
	return agent.SourceAgentID.Valid && h.agentHasSkill(ctx, agent.SourceAgentID, skillID)
}

func (h *Handler) agentHasSkill(ctx context.Context, agentID, skillID pgtype.UUID) bool {
	skills, err := h.Queries.ListAgentSkillSummaries(ctx, agentID)
	if err != nil {
		return false
	}
	for _, skill := range skills {
		if skill.ID == skillID {
			return true
		}
	}
	return false
}

func (h *Handler) displayAgentMcpServers(ctx context.Context, agent db.Agent) ([]WorkspaceMcpServerResponse, error) {
	local, err := h.agentMcpServerResponses(ctx, agent.ID, false)
	if err != nil {
		return nil, err
	}
	if !agent.SourceAgentID.Valid {
		return local, nil
	}
	source, err := h.Queries.GetAgent(ctx, agent.SourceAgentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return local, nil
		}
		return nil, err
	}
	inherited, err := h.agentMcpServerResponses(ctx, source.ID, true)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	for _, server := range local {
		seen[server.Name] = struct{}{}
	}
	for _, server := range inherited {
		if _, exists := seen[server.Name]; exists {
			continue
		}
		local = append(local, server)
		seen[server.Name] = struct{}{}
	}
	for _, server := range inlineMcpServerResponses(source) {
		if _, exists := seen[server.Name]; exists {
			continue
		}
		local = append(local, server)
		seen[server.Name] = struct{}{}
	}
	sort.Slice(local, func(i, j int) bool { return local[i].Name < local[j].Name })
	return local, nil
}

func (h *Handler) agentMcpServerResponses(ctx context.Context, agentID pgtype.UUID, inherited bool) ([]WorkspaceMcpServerResponse, error) {
	rows, err := h.Queries.ListAgentMcpServers(ctx, agentID)
	if err != nil {
		return nil, err
	}
	resp := make([]WorkspaceMcpServerResponse, 0, len(rows))
	for _, row := range rows {
		enabled := row.Enabled
		resp = append(resp, WorkspaceMcpServerResponse{
			ID:          uuidToString(row.ID),
			WorkspaceID: uuidToString(row.WorkspaceID),
			Name:        row.Name,
			Transport:   mcpTransportOf(row.Config),
			Enabled:     &enabled,
			Inherited:   inherited,
			CreatedAt:   timestampToString(row.CreatedAt),
			UpdatedAt:   timestampToString(row.UpdatedAt),
		})
	}
	return resp, nil
}

func inlineMcpServerResponses(agent db.Agent) []WorkspaceMcpServerResponse {
	if len(agent.McpConfig) == 0 {
		return nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(agent.McpConfig, &doc); err != nil {
		return nil
	}
	out := make([]WorkspaceMcpServerResponse, 0)
	seen := map[string]struct{}{}
	for _, container := range []string{"mcpServers", "mcp"} {
		raw, ok := doc[container]
		if !ok {
			continue
		}
		var servers map[string]json.RawMessage
		if err := json.Unmarshal(raw, &servers); err != nil {
			continue
		}
		for name, config := range servers {
			if _, exists := seen[name]; exists {
				continue
			}
			seen[name] = struct{}{}
			enabled := mcpEntryEnabled(config)
			out = append(out, WorkspaceMcpServerResponse{
				ID:          "inherited:" + name,
				WorkspaceID: uuidToString(agent.WorkspaceID),
				Name:        name,
				Transport:   mcpTransportOf(config),
				Enabled:     &enabled,
				Inherited:   true,
			})
		}
	}
	return out
}

func mcpEntryEnabled(config json.RawMessage) bool {
	var entry struct {
		Enabled  *bool `json:"enabled"`
		Disabled *bool `json:"disabled"`
	}
	if err := json.Unmarshal(config, &entry); err != nil {
		return true
	}
	if entry.Enabled != nil && !*entry.Enabled {
		return false
	}
	return entry.Disabled == nil || !*entry.Disabled
}
