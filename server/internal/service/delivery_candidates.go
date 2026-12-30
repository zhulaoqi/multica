package service

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (s *DeliveryService) SquadCandidates(ctx context.Context, squad db.Squad) ([]DeliveryCandidate, int, int, error) {
	members, err := s.Queries.ListSquadMembers(ctx, squad.ID)
	if err != nil {
		return nil, 0, 0, err
	}
	var out []DeliveryCandidate
	seen := map[string]struct{}{}
	add := func(id pgtype.UUID) {
		if !id.Valid {
			return
		}
		key := util.UUIDToString(id)
		if _, ok := seen[key]; ok {
			return
		}
		agent, err := s.Queries.GetAgent(ctx, id)
		if err != nil || agent.ArchivedAt.Valid {
			return
		}
		seen[key] = struct{}{}
		out = append(out, DeliveryCandidate{ID: key, Name: agent.Name})
	}
	add(squad.LeaderID)
	for _, member := range members {
		if member.MemberType == "agent" {
			add(member.MemberID)
		}
	}
	wip := int(squad.WipLimit)
	maxChildren := int(squad.MaxChildren)
	return out, wip, maxChildren, nil
}

func (s *DeliveryService) AgentCandidate(ctx context.Context, agentID pgtype.UUID) ([]DeliveryCandidate, error) {
	agent, err := s.Queries.GetAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	return []DeliveryCandidate{{ID: util.UUIDToString(agent.ID), Name: agent.Name}}, nil
}
