package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// Task DAG edges. The row (issue_id, depends_on_issue_id) means "issue_id
// waits for depends_on_issue_id". 'related' is informational; 'blocks' and
// 'blocked_by' both gate — the legacy type values predate this table being
// used and are kept so existing rows stay valid.
const (
	DependencyTypeBlockedBy = "blocked_by"
	DependencyTypeBlocks    = "blocks"
	DependencyTypeRelated   = "related"

	// dependencySatisfiedFingerprint is the condition_state of a dependency
	// rule while every gating prerequisite is satisfied. A constant, not a
	// per-edge list: adding a prerequisite to an already-unblocked issue must
	// not look like a fresh unblock.
	dependencySatisfiedFingerprint = "deps:satisfied"
)

var (
	ErrDependencyCycle    = errors.New("dependency would create a cycle")
	ErrDependencySelf     = errors.New("an issue cannot depend on itself")
	ErrDependencyType     = errors.New("dependency type must be blocked_by, blocks or related")
	ErrDependencyNotFound = errors.New("dependency not found")
)

type DependencyService struct {
	Queries   *db.Queries
	TxStarter TxStarter
}

func NewDependencyService(queries *db.Queries, txStarter TxStarter) *DependencyService {
	return &DependencyService{Queries: queries, TxStarter: txStarter}
}

// AddDependencyResult says whether the edge was created or already existed.
type AddDependencyResult struct {
	Edge    db.IssueDependency
	Created bool
}

// Add inserts one edge. The advisory lock serializes graph writes per
// workspace so two concurrent adds cannot each pass the recursive cycle check
// and together close a loop.
func (s *DependencyService) Add(ctx context.Context, workspaceID, issueID, dependsOnID pgtype.UUID, edgeType string) (AddDependencyResult, error) {
	edgeType = strings.TrimSpace(edgeType)
	if edgeType == "" {
		edgeType = DependencyTypeBlockedBy
	}
	switch edgeType {
	case DependencyTypeBlockedBy, DependencyTypeBlocks, DependencyTypeRelated:
	default:
		return AddDependencyResult{}, ErrDependencyType
	}
	if sameUUID(issueID, dependsOnID) {
		return AddDependencyResult{}, ErrDependencySelf
	}

	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return AddDependencyResult{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1::text))", util.UUIDToString(workspaceID)); err != nil {
		return AddDependencyResult{}, err
	}
	q := s.Queries.WithTx(tx)

	// Adding A -> B is a cycle when B already reaches A through depends_on
	// edges.
	cycle, err := q.DependencyPathExists(ctx, db.DependencyPathExistsParams{
		FromIssueID: dependsOnID,
		ToIssueID:   issueID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		return AddDependencyResult{}, err
	}
	if cycle {
		return AddDependencyResult{}, ErrDependencyCycle
	}

	edge, err := q.AddIssueDependency(ctx, db.AddIssueDependencyParams{
		ID:               dbid.NewV7(),
		WorkspaceID:      workspaceID,
		IssueID:          issueID,
		DependsOnIssueID: dependsOnID,
		Type:             edgeType,
	})
	created := true
	if errors.Is(err, pgx.ErrNoRows) {
		created = false
		edge, err = q.GetIssueDependency(ctx, db.GetIssueDependencyParams{
			WorkspaceID:      workspaceID,
			IssueID:          issueID,
			DependsOnIssueID: dependsOnID,
		})
		if err == nil && edge.Type != edgeType {
			// The edge already existed under a different type. Keep the
			// caller's intent: a gating add on a 'related' edge must start
			// gating (and vice versa). The cycle check above already ran
			// against the gating graph, so the promotion is safe.
			edge, err = q.UpdateIssueDependencyType(ctx, db.UpdateIssueDependencyTypeParams{
				Type:             edgeType,
				WorkspaceID:      workspaceID,
				IssueID:          issueID,
				DependsOnIssueID: dependsOnID,
			})
		}
	}
	if err != nil {
		return AddDependencyResult{}, err
	}
	// Always reconcile: arms the rule for a new gating edge, re-baselines a
	// disarmed one, and disarms it when the last gating edge just became
	// 'related' or was removed.
	if _, _, err = EnsureDependencyRule(ctx, q, workspaceID, issueID); err != nil {
		return AddDependencyResult{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return AddDependencyResult{}, err
	}
	return AddDependencyResult{Edge: edge, Created: created}, nil
}

// Remove deletes one edge and disarms the issue's dependency rule when no
// gating prerequisites remain, so an orphaned rule does not poll forever.
func (s *DependencyService) Remove(ctx context.Context, workspaceID, issueID, dependsOnID pgtype.UUID) error {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)
	removed, err := q.RemoveIssueDependency(ctx, db.RemoveIssueDependencyParams{
		WorkspaceID:      workspaceID,
		IssueID:          issueID,
		DependsOnIssueID: dependsOnID,
	})
	if err != nil {
		return err
	}
	if removed == 0 {
		return ErrDependencyNotFound
	}
	if _, _, err = EnsureDependencyRule(ctx, q, workspaceID, issueID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// List returns every edge of the issue with the prerequisite's display state.
func (s *DependencyService) List(ctx context.Context, workspaceID, issueID pgtype.UUID) ([]db.ListIssueDependenciesRow, error) {
	return s.Queries.ListIssueDependencies(ctx, db.ListIssueDependenciesParams{
		WorkspaceID: workspaceID,
		IssueID:     issueID,
	})
}

// Blocked reports whether any gating prerequisite is still unsatisfied.
func DependenciesBlocked(ctx context.Context, q *db.Queries, workspaceID, issueID pgtype.UUID) (bool, error) {
	n, err := q.CountUnsatisfiedDependencies(ctx, db.CountUnsatisfiedDependenciesParams{
		WorkspaceID: workspaceID,
		IssueID:     issueID,
	})
	return n > 0, err
}

// DependencySatisfied reads one prerequisite's gate state.
func DependencySatisfied(status, category string, delegationAccepted bool) bool {
	return status == "done" || status == "cancelled" ||
		category == "done" || category == "closed" ||
		delegationAccepted
}

// DependencyGateFacts evaluates every gating prerequisite of the issue. met is
// false when the issue has no gating prerequisites: a rule with nothing to
// wait for must never announce that waiting is over.
func DependencyGateFacts(ctx context.Context, q *db.Queries, workspaceID, issueID pgtype.UUID) (bool, map[string]any, error) {
	rows, err := q.ListDependenciesForGate(ctx, db.ListDependenciesForGateParams{
		WorkspaceID: workspaceID,
		IssueID:     issueID,
	})
	if err != nil {
		return false, nil, err
	}
	met := len(rows) > 0
	satisfied := make([]string, 0, len(rows))
	waiting := make([]map[string]any, 0)
	for _, row := range rows {
		if DependencySatisfied(row.Status, row.Category, row.DelegationAccepted) {
			satisfied = append(satisfied, row.Identifier)
			continue
		}
		met = false
		waiting = append(waiting, map[string]any{
			"issue_id":   util.UUIDToString(row.IssueID),
			"identifier": row.Identifier,
			"status":     row.Status,
		})
	}
	observed := map[string]any{
		"total":        len(rows),
		"satisfied":    len(satisfied),
		"satisfied_by": satisfied,
		"waiting":      waiting,
	}
	return met, observed, nil
}

// EnsureDependencyRule returns the issue's dependencies_done rule, creating
// and arming it when the issue has gating prerequisites and none exists, and
// disarming it when no gating prerequisites remain (next_fire_at NULL keeps
// it out of the scheduler).
//
// Baseline: prerequisites already satisfied at creation write the satisfied
// fingerprint into condition_state, so turning the rule on does not wake
// anyone for a gate that was already open.
func EnsureDependencyRule(ctx context.Context, q *db.Queries, workspaceID, issueID pgtype.UUID) (db.IssueWakeup, bool, error) {
	gating, err := q.CountGatingDependencies(ctx, db.CountGatingDependenciesParams{
		WorkspaceID: workspaceID,
		IssueID:     issueID,
	})
	if err != nil {
		return db.IssueWakeup{}, false, err
	}
	rule, err := q.GetSystemWakeup(ctx, db.GetSystemWakeupParams{
		IssueID:    issueID,
		SystemRule: systemRuleText(SystemRuleDependenciesDone),
	})
	if err == nil {
		if gating == 0 {
			return disarmDependencyRule(ctx, q, rule)
		}
		if !rule.NextFireAt.Valid {
			// Disarming cleared condition_state. Re-arming without a baseline
			// would let a gate that is already open look like a fresh unblock
			// on the first poll — write the satisfied fingerprint now if the
			// prerequisites meet it.
			state := rule.ConditionState
			if state == "" {
				met, _, factsErr := DependencyGateFacts(ctx, q, workspaceID, issueID)
				if factsErr != nil {
					return rule, false, factsErr
				}
				if met {
					state = dependencySatisfiedFingerprint
				}
			}
			next := pgtype.Timestamptz{Time: time.Now().Add(conditionPollInterval), Valid: true}
			if err = q.SetWakeupConditionState(ctx, db.SetWakeupConditionStateParams{
				ID: rule.ID, ConditionState: state, NextFireAt: next,
			}); err != nil {
				return rule, false, err
			}
			rule.ConditionState = state
			rule.NextFireAt = next
		}
		return rule, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return rule, false, err
	}
	if gating == 0 {
		return db.IssueWakeup{}, false, nil
	}
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return db.IssueWakeup{}, false, err
	}
	enabled, _ := SystemWakeupDefault(ws.Settings)
	met, _, err := DependencyGateFacts(ctx, q, workspaceID, issueID)
	if err != nil {
		return db.IssueWakeup{}, false, err
	}
	state := ""
	if met {
		state = dependencySatisfiedFingerprint
	}
	rule, err = q.CreateSystemWakeup(ctx, db.CreateSystemWakeupParams{
		ID:              dbid.NewV7(),
		WorkspaceID:     workspaceID,
		IssueID:         issueID,
		EventTypes:      []string{"issue.status_changed"},
		Condition:       dependencyDoneCondition,
		ConditionState:  state,
		Enabled:         enabled,
		SystemRule:      systemRuleText(SystemRuleDependenciesDone),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		rule, err = q.GetSystemWakeup(ctx, db.GetSystemWakeupParams{
			IssueID:    issueID,
			SystemRule: systemRuleText(SystemRuleDependenciesDone),
		})
		if err != nil {
			return rule, false, err
		}
		return rule, false, nil
	}
	if err != nil {
		return rule, false, err
	}
	// CreateSystemWakeup leaves next_fire_at NULL (child_done is event-driven).
	// The dependency rule is poll-driven, so arm it now.
	next := pgtype.Timestamptz{Time: time.Now().Add(conditionPollInterval), Valid: true}
	if err = q.SetWakeupConditionState(ctx, db.SetWakeupConditionStateParams{
		ID: rule.ID, ConditionState: state, NextFireAt: next,
	}); err != nil {
		return rule, false, err
	}
	rule.NextFireAt = next
	return rule, true, nil
}

// disarmDependencyRule stops a rule whose issue has no gating prerequisites
// left. State is cleared so a later prerequisite starts from a clean baseline.
func disarmDependencyRule(ctx context.Context, q *db.Queries, rule db.IssueWakeup) (db.IssueWakeup, bool, error) {
	if !rule.NextFireAt.Valid && rule.ConditionState == "" {
		return rule, false, nil
	}
	if err := q.SetWakeupConditionState(ctx, db.SetWakeupConditionStateParams{ID: rule.ID}); err != nil {
		return rule, false, err
	}
	rule.ConditionState = ""
	rule.NextFireAt = pgtype.Timestamptz{}
	return rule, false, nil
}
