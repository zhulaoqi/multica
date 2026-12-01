package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// Structured squad delegation state machine:
//
//	assigned --claim--> acked --submit--> submitted --accept--> accepted
//	   ^                   |                 |
//	   +------ reject -----+-----------------+   (revision++, fenced_at bumped)
//	   +------ cancel ------------------------>  cancelled
//
// The delegation row is the durable source of truth. Worker runs and leader
// wakeups are derived work: they carry the brief and the revision fence, but
// never decide the state on their own.

var (
	ErrDelegationNotFound      = errors.New("delegation not found")
	ErrDelegationConflict      = errors.New("delegation state changed")
	ErrDelegationSubmitted     = errors.New("delegation already has an open submission")
	ErrDelegationTaskMismatch  = errors.New("task does not belong to this delegation")
	ErrDelegationTaskFenced    = errors.New("task predates the current delegation revision")
	ErrDelegationChildClosed   = errors.New("delegated issue was cancelled")
	ErrDelegationChildChanged  = errors.New("delegated issue changed concurrently")
	ErrDelegationClientIDTaken = errors.New("client_request_id already used by a decided submission")
	// ErrDelegationRetired means the dedupe key resolves to a delegation that
	// already reached a terminal state. Returning it as a normal dedupe hit
	// would tell the leader work is in flight when it is over.
	ErrDelegationRetired = errors.New("matching delegation already accepted or cancelled")
)

type DelegationService struct {
	Queries   *db.Queries
	TxStarter TxStarter
}

func NewDelegationService(queries *db.Queries, txStarter TxStarter) *DelegationService {
	return &DelegationService{Queries: queries, TxStarter: txStarter}
}

// IsActiveDelegationConflict reports the partial-unique violation that means
// the child issue already has an active delegation. The dedupe key alone only
// covers the same leader retrying the same content; two different keys can
// still target one child.
func IsActiveDelegationConflict(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return pgErr.ConstraintName == "uq_active_delegation_child"
}

// DelegationDedupeKey prefers the caller-supplied request id. Without one, the
// content hash makes an identical retry (same child, worker, goal, acceptance)
// collapse onto the existing row instead of creating a second delegation.
func DelegationDedupeKey(clientRequestID string, childIssueID, workerAgentID pgtype.UUID, goal, acceptance string) string {
	if id := strings.TrimSpace(clientRequestID); id != "" {
		return "client:" + id
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		util.UUIDToString(childIssueID),
		util.UUIDToString(workerAgentID),
		goal,
		acceptance,
	}, "\x00")))
	return "hash:" + hex.EncodeToString(sum[:])
}

type CreateDelegationInput struct {
	WorkspaceID   pgtype.UUID
	SquadID       pgtype.UUID
	ParentIssueID pgtype.UUID
	ChildIssueID  pgtype.UUID
	LeaderAgentID pgtype.UUID
	WorkerAgentID pgtype.UUID
	LeaderTaskID  pgtype.UUID
	Goal          string
	Input         string
	Acceptance    string
	Boundary      string
	ClientRequestID string
}

// Create inserts the delegation, collapsing a same-key retry onto the existing
// row. deduplicated reports which of the two happened.
func (s *DelegationService) Create(ctx context.Context, in CreateDelegationInput) (db.SquadDelegation, bool, error) {
	dedupe := DelegationDedupeKey(in.ClientRequestID, in.ChildIssueID, in.WorkerAgentID, in.Goal, in.Acceptance)
	row, err := s.Queries.CreateSquadDelegation(ctx, db.CreateSquadDelegationParams{
		ID:            dbid.NewV7(),
		WorkspaceID:   in.WorkspaceID,
		SquadID:       in.SquadID,
		ParentIssueID: in.ParentIssueID,
		ChildIssueID:  in.ChildIssueID,
		LeaderAgentID: in.LeaderAgentID,
		WorkerAgentID: in.WorkerAgentID,
		LeaderTaskID:  in.LeaderTaskID,
		Goal:          in.Goal,
		Input:         in.Input,
		Acceptance:    in.Acceptance,
		Boundary:      in.Boundary,
		DedupeKey:     dedupe,
	})
	if err == nil {
		return row, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, false, err
	}
	existing, getErr := s.Queries.GetSquadDelegationByDedupe(ctx, db.GetSquadDelegationByDedupeParams{
		WorkspaceID: in.WorkspaceID,
		SquadID:     in.SquadID,
		DedupeKey:   dedupe,
	})
	if getErr != nil {
		return db.SquadDelegation{}, false, fmt.Errorf("load deduplicated delegation: %w", getErr)
	}
	// A retry of the same key while work is in flight is a true dedupe; a key
	// that resolves to a finished delegation is a stale retry the leader must
	// distinguish with a fresh client_request_id.
	if existing.Status == "accepted" || existing.Status == "cancelled" {
		return db.SquadDelegation{}, false, ErrDelegationRetired
	}
	return existing, true, nil
}

func (s *DelegationService) Get(ctx context.Context, workspaceID, id pgtype.UUID) (db.SquadDelegation, error) {
	row, err := s.Queries.GetSquadDelegation(ctx, db.GetSquadDelegationParams{ID: id, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, ErrDelegationNotFound
	}
	return row, err
}

func (s *DelegationService) GetByDedupe(ctx context.Context, in CreateDelegationInput) (db.SquadDelegation, error) {
	dedupe := DelegationDedupeKey(in.ClientRequestID, in.ChildIssueID, in.WorkerAgentID, in.Goal, in.Acceptance)
	row, err := s.Queries.GetSquadDelegationByDedupe(ctx, db.GetSquadDelegationByDedupeParams{
		WorkspaceID: in.WorkspaceID,
		SquadID:     in.SquadID,
		DedupeKey:   dedupe,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, ErrDelegationNotFound
	}
	return row, err
}

func (s *DelegationService) List(ctx context.Context, workspaceID, parentIssueID pgtype.UUID, status string) ([]db.SquadDelegation, error) {
	return s.Queries.ListSquadDelegationsByParent(ctx, db.ListSquadDelegationsByParentParams{
		WorkspaceID:   workspaceID,
		ParentIssueID: parentIssueID,
		Status:        pgtype.Text{String: status, Valid: status != ""},
	})
}

func (s *DelegationService) ActiveForChild(ctx context.Context, workspaceID, childIssueID pgtype.UUID) (db.SquadDelegation, error) {
	row, err := s.Queries.GetActiveSquadDelegationForChild(ctx, db.GetActiveSquadDelegationForChildParams{
		WorkspaceID:  workspaceID,
		ChildIssueID: childIssueID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, ErrDelegationNotFound
	}
	return row, err
}

// ActiveForClaim resolves the brief a claiming worker should receive. Only the
// assigned/acked states qualify: once the work is submitted or decided there is
// nothing left to instruct.
func (s *DelegationService) ActiveForClaim(ctx context.Context, workspaceID, childIssueID, workerAgentID pgtype.UUID) (db.SquadDelegation, error) {
	row, err := s.Queries.GetSquadDelegationForClaim(ctx, db.GetSquadDelegationForClaimParams{
		WorkspaceID:  workspaceID,
		ChildIssueID: childIssueID,
		WorkerAgentID: workerAgentID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, ErrDelegationNotFound
	}
	return row, err
}

// AckClaim marks assigned -> acked. Already-acked and already-advanced rows are
// a no-op: the claim path must never fail because of bookkeeping.
func (s *DelegationService) AckClaim(ctx context.Context, workspaceID, id pgtype.UUID) error {
	_, err := s.Queries.AckSquadDelegation(ctx, db.AckSquadDelegationParams{ID: id, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// LatestRejection returns the most recent rejected submission so a re-queued
// worker brief can carry the leader's reason.
func (s *DelegationService) LatestRejection(ctx context.Context, delegationID pgtype.UUID) (db.SquadDelegationSubmission, bool, error) {
	row, err := s.Queries.GetLatestRejectedSquadDelegationSubmission(ctx, delegationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegationSubmission{}, false, nil
	}
	if err != nil {
		return db.SquadDelegationSubmission{}, false, err
	}
	return row, true, nil
}

type SubmitDelegationResult struct {
	Delegation db.SquadDelegation
	Submission db.SquadDelegationSubmission
	// Replayed means the submission already existed (same client request id or
	// a concurrent identical attempt); callers skip side effects.
	Replayed bool
}

type SubmitDelegationInput struct {
	WorkspaceID     pgtype.UUID
	DelegationID    pgtype.UUID
	TaskID          pgtype.UUID
	Summary         string
	CommentID       pgtype.UUID
	ClientRequestID string
}

// Submit records the worker's result, fenced by the task's creation time. A
// task enqueued before the latest reject/fence bump cannot submit.
func (s *DelegationService) Submit(ctx context.Context, in SubmitDelegationInput) (SubmitDelegationResult, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return SubmitDelegationResult{}, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	del, err := q.GetSquadDelegationForUpdate(ctx, db.GetSquadDelegationForUpdateParams{
		ID:          in.DelegationID,
		WorkspaceID: in.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SubmitDelegationResult{}, ErrDelegationNotFound
	}
	if err != nil {
		return SubmitDelegationResult{}, err
	}
	if del.Status == "cancelled" || del.Status == "accepted" {
		return SubmitDelegationResult{}, ErrDelegationConflict
	}

	task, err := q.GetAgentTask(ctx, in.TaskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SubmitDelegationResult{}, ErrDelegationTaskMismatch
	}
	if err != nil {
		return SubmitDelegationResult{}, err
	}
	if !sameUUID(task.AgentID, del.WorkerAgentID) || !sameUUID(task.IssueID, del.ChildIssueID) {
		return SubmitDelegationResult{}, ErrDelegationTaskMismatch
	}
	if task.CreatedAt.Valid && del.FencedAt.Valid && task.CreatedAt.Time.Before(del.FencedAt.Time) {
		return SubmitDelegationResult{}, ErrDelegationTaskFenced
	}

	if id := strings.TrimSpace(in.ClientRequestID); id != "" {
		existing, getErr := q.GetSquadDelegationSubmissionByClient(ctx, db.GetSquadDelegationSubmissionByClientParams{
			DelegationID:    del.ID,
			ClientRequestID: pgtype.Text{String: id, Valid: true},
		})
		switch {
		case getErr == nil:
			if existing.Status != "submitted" && existing.Status != "accepted" {
				return SubmitDelegationResult{}, ErrDelegationClientIDTaken
			}
			if err := tx.Commit(ctx); err != nil {
				return SubmitDelegationResult{}, err
			}
			return SubmitDelegationResult{Delegation: del, Submission: existing, Replayed: true}, nil
		case !errors.Is(getErr, pgx.ErrNoRows):
			return SubmitDelegationResult{}, getErr
		}
	}

	if del.Status == "submitted" {
		return SubmitDelegationResult{}, ErrDelegationSubmitted
	}

	sub, err := q.CreateSquadDelegationSubmission(ctx, db.CreateSquadDelegationSubmissionParams{
		ID:                dbid.NewV7(),
		DelegationID:      del.ID,
		WorkspaceID:       del.WorkspaceID,
		Revision:          del.Revision,
		Summary:           in.Summary,
		CommentID:         in.CommentID,
		SubmittedByTaskID: in.TaskID,
		WorkerAgentID:     del.WorkerAgentID,
		ClientRequestID:   pgtype.Text{String: strings.TrimSpace(in.ClientRequestID), Valid: strings.TrimSpace(in.ClientRequestID) != ""},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SubmitDelegationResult{}, ErrDelegationSubmitted
	}
	if err != nil {
		return SubmitDelegationResult{}, err
	}

	updated, err := q.SetSquadDelegationSubmitted(ctx, db.SetSquadDelegationSubmittedParams{
		ID:                  del.ID,
		WorkspaceID:         del.WorkspaceID,
		Revision:            del.Revision,
		CurrentSubmissionID: sub.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SubmitDelegationResult{}, ErrDelegationConflict
	}
	if err != nil {
		return SubmitDelegationResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return SubmitDelegationResult{}, err
	}
	return SubmitDelegationResult{Delegation: updated, Submission: sub}, nil
}

type AcceptDelegationInput struct {
	WorkspaceID    pgtype.UUID
	DelegationID   pgtype.UUID
	SubmissionID   pgtype.UUID
	DeciderTaskID  pgtype.UUID
	Note           string
}

type AcceptDelegationResult struct {
	Delegation       db.SquadDelegation
	Submission       db.SquadDelegationSubmission
	ChildIssue       db.Issue
	// PrevStatus is the child's status before the accept wrote done; empty when
	// the child was already closed and no write happened.
	PrevStatus       string
	ClosedChild      bool
	CancelledWakeups []db.AgentTaskQueue
	// Replayed means the delegation was already accepted with this submission.
	Replayed bool
}

// Accept moves the delegation to its terminal accepted state and closes the
// delegated child issue. The parent issue is deliberately left alone: a human
// still accepts the parent through its own in_review flow.
func (s *DelegationService) Accept(ctx context.Context, in AcceptDelegationInput) (AcceptDelegationResult, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return AcceptDelegationResult{}, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	del, err := q.GetSquadDelegationForUpdate(ctx, db.GetSquadDelegationForUpdateParams{
		ID:          in.DelegationID,
		WorkspaceID: in.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return AcceptDelegationResult{}, ErrDelegationNotFound
	}
	if err != nil {
		return AcceptDelegationResult{}, err
	}

	if del.Status == "accepted" {
		sub, subErr := q.GetSquadDelegationSubmission(ctx, db.GetSquadDelegationSubmissionParams{
			ID:           in.SubmissionID,
			DelegationID: del.ID,
		})
		if subErr != nil || !sameUUID(sub.ID, del.CurrentSubmissionID) || sub.Status != "accepted" {
			return AcceptDelegationResult{}, ErrDelegationConflict
		}
		child, childErr := q.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
			ID:          del.ChildIssueID,
			WorkspaceID: del.WorkspaceID,
		})
		if childErr != nil {
			return AcceptDelegationResult{}, childErr
		}
		if err := tx.Commit(ctx); err != nil {
			return AcceptDelegationResult{}, err
		}
		return AcceptDelegationResult{Delegation: del, Submission: sub, ChildIssue: child, Replayed: true}, nil
	}

	if del.Status != "submitted" || !sameUUID(del.CurrentSubmissionID, in.SubmissionID) {
		return AcceptDelegationResult{}, ErrDelegationConflict
	}

	sub, err := q.GetSquadDelegationSubmissionForUpdate(ctx, db.GetSquadDelegationSubmissionForUpdateParams{
		ID:           in.SubmissionID,
		DelegationID: del.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) || sub.Status != "submitted" || sub.Revision != del.Revision {
		return AcceptDelegationResult{}, ErrDelegationConflict
	}
	if err != nil {
		return AcceptDelegationResult{}, err
	}

	updatedSub, err := q.MarkSquadDelegationSubmissionAccepted(ctx, db.MarkSquadDelegationSubmissionAcceptedParams{
		ID:              sub.ID,
		DelegationID:    del.ID,
		Revision:        sub.Revision,
		DecidedByTaskID: in.DeciderTaskID,
		DecisionNote:    in.Note,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return AcceptDelegationResult{}, ErrDelegationConflict
	}
	if err != nil {
		return AcceptDelegationResult{}, err
	}

	updatedDel, err := q.AcceptSquadDelegation(ctx, db.AcceptSquadDelegationParams{
		ID:          del.ID,
		WorkspaceID: del.WorkspaceID,
		Revision:    del.Revision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return AcceptDelegationResult{}, ErrDelegationConflict
	}
	if err != nil {
		return AcceptDelegationResult{}, err
	}

	child, err := q.LockIssueForDescriptionUpdate(ctx, db.LockIssueForDescriptionUpdateParams{
		ID:          del.ChildIssueID,
		WorkspaceID: del.WorkspaceID,
	})
	if err != nil {
		return AcceptDelegationResult{}, err
	}

	result := AcceptDelegationResult{
		Delegation: updatedDel,
		Submission: updatedSub,
		ChildIssue: child,
	}
	category := issuestatus.Category(ctx, q, del.WorkspaceID, child.Status)
	switch {
	case category == "done" || category == "closed":
		// Already closed by another writer; the accept still stands.
	case child.Status == "cancelled":
		return AcceptDelegationResult{}, ErrDelegationChildClosed
	default:
		closed, err := q.MoveDelegatedIssueToDone(ctx, db.MoveDelegatedIssueToDoneParams{
			ID:             child.ID,
			WorkspaceID:    child.WorkspaceID,
			ExpectedStatus: child.Status,
			ExpectedRevision: child.Revision,
			SourceTaskID:   in.DeciderTaskID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return AcceptDelegationResult{}, ErrDelegationChildChanged
		}
		if err != nil {
			return AcceptDelegationResult{}, err
		}
		cancelled, err := StopClosedIssueWakeups(ctx, q, closed)
		if err != nil {
			return AcceptDelegationResult{}, err
		}
		result.ChildIssue = closed
		result.PrevStatus = child.Status
		result.ClosedChild = true
		result.CancelledWakeups = cancelled
	}

	if err := tx.Commit(ctx); err != nil {
		return AcceptDelegationResult{}, err
	}
	return result, nil
}

type RejectDelegationInput struct {
	WorkspaceID  pgtype.UUID
	DelegationID pgtype.UUID
	SubmissionID pgtype.UUID
	DeciderTaskID pgtype.UUID
	Reason       string
}

type RejectDelegationResult struct {
	Delegation db.SquadDelegation
	Submission db.SquadDelegationSubmission
	Replayed   bool
}

// Reject returns the delegation to assigned with a new revision and fence. The
// handler re-queues the worker afterwards; the stale task cannot submit because
// its created_at predates the new fence.
func (s *DelegationService) Reject(ctx context.Context, in RejectDelegationInput) (RejectDelegationResult, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return RejectDelegationResult{}, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	del, err := q.GetSquadDelegationForUpdate(ctx, db.GetSquadDelegationForUpdateParams{
		ID:          in.DelegationID,
		WorkspaceID: in.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return RejectDelegationResult{}, ErrDelegationNotFound
	}
	if err != nil {
		return RejectDelegationResult{}, err
	}

	sub, err := q.GetSquadDelegationSubmissionForUpdate(ctx, db.GetSquadDelegationSubmissionForUpdateParams{
		ID:           in.SubmissionID,
		DelegationID: del.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return RejectDelegationResult{}, ErrDelegationNotFound
	}
	if err != nil {
		return RejectDelegationResult{}, err
	}

	// Replaying the same reject after it succeeded is harmless: the row is
	// rejected and the delegation already moved to the next revision. Once the
	// delegation is terminal the same shapes are a stale decision, not a retry
	// (accept does not bump the revision, so a later accepted revision N+1 would
	// otherwise look exactly like this replay).
	if sub.Status == "rejected" && del.Revision == sub.Revision+1 &&
		del.Status != "accepted" && del.Status != "cancelled" {
		if err := tx.Commit(ctx); err != nil {
			return RejectDelegationResult{}, err
		}
		return RejectDelegationResult{Delegation: del, Submission: sub, Replayed: true}, nil
	}

	if del.Status != "submitted" || !sameUUID(del.CurrentSubmissionID, sub.ID) ||
		sub.Status != "submitted" || sub.Revision != del.Revision {
		return RejectDelegationResult{}, ErrDelegationConflict
	}

	updatedSub, err := q.MarkSquadDelegationSubmissionRejected(ctx, db.MarkSquadDelegationSubmissionRejectedParams{
		ID:              sub.ID,
		DelegationID:    del.ID,
		Revision:        sub.Revision,
		DecidedByTaskID: in.DeciderTaskID,
		DecisionNote:    in.Reason,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return RejectDelegationResult{}, ErrDelegationConflict
	}
	if err != nil {
		return RejectDelegationResult{}, err
	}

	updatedDel, err := q.RejectSquadDelegation(ctx, db.RejectSquadDelegationParams{
		ID:          del.ID,
		WorkspaceID: del.WorkspaceID,
		Revision:    del.Revision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return RejectDelegationResult{}, ErrDelegationConflict
	}
	if err != nil {
		return RejectDelegationResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return RejectDelegationResult{}, err
	}
	return RejectDelegationResult{Delegation: updatedDel, Submission: updatedSub}, nil
}

// Cancel stops an active delegation. An open submission is superseded so the
// inbox and audit trail do not keep pointing at work that will never land.
func (s *DelegationService) Cancel(ctx context.Context, workspaceID, id pgtype.UUID) (db.SquadDelegation, bool, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return db.SquadDelegation{}, false, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	del, err := q.GetSquadDelegationForUpdate(ctx, db.GetSquadDelegationForUpdateParams{ID: id, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, false, ErrDelegationNotFound
	}
	if err != nil {
		return db.SquadDelegation{}, false, err
	}
	if del.Status == "cancelled" {
		if err := tx.Commit(ctx); err != nil {
			return db.SquadDelegation{}, false, err
		}
		return del, true, nil
	}
	if del.Status == "accepted" {
		return db.SquadDelegation{}, false, ErrDelegationConflict
	}
	if err := q.SupersedeOpenSquadDelegationSubmission(ctx, db.SupersedeOpenSquadDelegationSubmissionParams{
		DelegationID: del.ID,
		DecisionNote: "delegation cancelled",
	}); err != nil {
		return db.SquadDelegation{}, false, err
	}
	updated, err := q.CancelSquadDelegation(ctx, db.CancelSquadDelegationParams{ID: del.ID, WorkspaceID: del.WorkspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SquadDelegation{}, false, ErrDelegationConflict
	}
	if err != nil {
		return db.SquadDelegation{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return db.SquadDelegation{}, false, err
	}
	return updated, false, nil
}

// sameUUID compares ids including validity: two absent uuids never match a
// real one, which a plain string compare would silently allow ("" == "").
func sameUUID(a, b pgtype.UUID) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || util.UUIDToString(a) == util.UUIDToString(b)
}
