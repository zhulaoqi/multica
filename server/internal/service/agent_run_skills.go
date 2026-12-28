package service

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/skillbundle"
)

// mergeRunSkills combines organization skills with the skills bound on the
// running agent. The running agent's skill wins when both sides use the same
// name, so a project can override an inherited skill without renaming it.
func mergeRunSkills(source, local []db.Skill) []db.Skill {
	byName := make(map[string]db.Skill, len(source)+len(local))
	for _, skill := range source {
		byName[skill.Name] = skill
	}
	for _, skill := range local {
		byName[skill.Name] = skill
	}
	out := make([]db.Skill, 0, len(byName))
	for _, skill := range byName {
		out = append(out, skill)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LoadRunSkills returns the skills a claimed task should run with. A project
// projection also receives the skills bound to its organization source. The
// HTTP skill list stays workspace-local; only the runtime path inherits.
func (s *TaskService) LoadRunSkills(ctx context.Context, agentID pgtype.UUID) ([]AgentSkillData, error) {
	skills, err := s.listRunSkills(ctx, agentID)
	if err != nil {
		return nil, err
	}
	if len(skills) == 0 {
		return nil, nil
	}
	return s.skillsWithFiles(ctx, skills)
}

func (s *TaskService) listRunSkills(ctx context.Context, agentID pgtype.UUID) ([]db.Skill, error) {
	local, err := s.Queries.ListAgentSkills(ctx, agentID)
	if err != nil {
		return nil, fmt.Errorf("list agent skills: %w", err)
	}
	sourceID, err := s.sourceAgentID(ctx, agentID)
	if err != nil {
		return nil, err
	}
	if !sourceID.Valid {
		return local, nil
	}
	source, err := s.Queries.ListAgentSkills(ctx, sourceID)
	if err != nil {
		return nil, fmt.Errorf("list source agent skills: %w", err)
	}
	return mergeRunSkills(source, local), nil
}

func (s *TaskService) sourceAgentID(ctx context.Context, agentID pgtype.UUID) (pgtype.UUID, error) {
	agent, err := s.Queries.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, nil
		}
		return pgtype.UUID{}, fmt.Errorf("load agent for skill inheritance: %w", err)
	}
	if !agent.SourceAgentID.Valid {
		return pgtype.UUID{}, nil
	}
	if _, err := s.Queries.GetAgent(ctx, agent.SourceAgentID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, nil
		}
		return pgtype.UUID{}, fmt.Errorf("load source agent for skill inheritance: %w", err)
	}
	return agent.SourceAgentID, nil
}

// LoadRunSkillBundles is LoadAgentSkillBundles for a claimed run, including
// skills inherited from a projection's organization source.
func (s *TaskService) LoadRunSkillBundles(ctx context.Context, agentID pgtype.UUID, agentSystemKey string, legacyRedirects bool) ([]AgentSkillData, []AgentSkillRefData, error) {
	skills, err := s.LoadRunSkills(ctx, agentID)
	if err != nil {
		return nil, nil, err
	}
	skills = append(skills, s.BuiltinSkills(agentSystemKey, legacyRedirects)...)
	bundles, refs := BuildAgentSkillBundles(skills)
	return bundles, refs, nil
}

// LoadRequestedRunSkillBundles resolves skill refs for a claimed run. A
// projection may be asked for a skill that is bound only on its source.
func (s *TaskService) LoadRequestedRunSkillBundles(ctx context.Context, agentID pgtype.UUID, refs []AgentSkillBundleRef) (map[string]AgentSkillData, error) {
	resolved, err := s.LoadRequestedAgentSkillBundles(ctx, agentID, refs)
	if err != nil {
		return nil, err
	}
	sourceID, err := s.sourceAgentID(ctx, agentID)
	if err != nil {
		return nil, err
	}
	if !sourceID.Valid {
		return resolved, nil
	}

	missing := make([]AgentSkillBundleRef, 0)
	for _, ref := range refs {
		if ref.Source != skillbundle.SourceWorkspace {
			continue
		}
		if _, ok := resolved[AgentSkillBundleKey(ref.Source, ref.ID)]; ok {
			continue
		}
		missing = append(missing, ref)
	}
	if len(missing) == 0 {
		return resolved, nil
	}
	inherited, err := s.LoadRequestedAgentSkillBundles(ctx, sourceID, missing)
	if err != nil {
		return nil, err
	}
	for key, bundle := range inherited {
		resolved[key] = bundle
	}
	return resolved, nil
}
