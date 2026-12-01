package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// Human-in-the-loop attention requests. A running agent asks one human a
// structured question (optionally with choices); the answer or its timeout
// wakes the agent with an "at" wakeup. The inbox item is the human-facing
// copy; attention_request is the durable state and the source of truth for
// the answer/timeout race.

const (
	AttentionStatusOpen      = "open"
	AttentionStatusAnswered  = "answered"
	AttentionStatusTimedOut  = "timed_out"
	AttentionStatusCancelled = "cancelled"

	AttentionInboxType     = "agent_attention"
	AttentionInboxSeverity = "action_required"

	AttentionQuestionMaxRunes = 2000
	AttentionAnswerMaxRunes   = 4000
	AttentionOptionMaxRunes   = 200
	AttentionOptionsMax       = 10

	AttentionTimeoutDefault = 24 * time.Hour
	AttentionTimeoutMin     = time.Minute
	AttentionTimeoutMax     = 7 * 24 * time.Hour
)

var (
	ErrAttentionNotFound        = errors.New("attention request not found")
	ErrAttentionForbidden       = errors.New("not allowed to act on this attention request")
	ErrAttentionNotOpen         = errors.New("attention request is not open")
	ErrAttentionExpired         = errors.New("attention request has expired")
	ErrAttentionInvalidQuestion = errors.New("invalid attention question")
	ErrAttentionInvalidOptions  = errors.New("invalid attention options")
	ErrAttentionInvalidAnswer   = errors.New("invalid attention answer")
	ErrAttentionInvalidTimeout  = errors.New("invalid attention timeout")
	ErrAttentionRecipient       = errors.New("invalid attention recipient")
	ErrAttentionNoRecipient     = errors.New("no eligible recipient for this attention request")
)

type AttentionService struct {
	Queries   *db.Queries
	TxStarter TxStarter
}

func NewAttentionService(queries *db.Queries, txStarter TxStarter) *AttentionService {
	return &AttentionService{Queries: queries, TxStarter: txStarter}
}

type AttentionAskInput struct {
	WorkspaceID     pgtype.UUID
	Issue           db.Issue
	Agent           db.Agent
	TaskID          pgtype.UUID
	Question        string
	Options         []string
	Timeout         time.Duration
	RecipientID     pgtype.UUID
	EscalateTo      pgtype.UUID
	ClientRequestID string
}

type AttentionAskResult struct {
	Request     db.AttentionRequest
	InboxItemID pgtype.UUID
	Created     bool
}

// Ask records the request and the recipient's inbox card. A repeated ask with
// the same client request id returns the original request instead of asking
// the person twice.
func (s *AttentionService) Ask(ctx context.Context, in AttentionAskInput) (AttentionAskResult, error) {
	question, err := normalizeAttentionQuestion(in.Question)
	if err != nil {
		return AttentionAskResult{}, err
	}
	options, err := normalizeAttentionOptions(in.Options)
	if err != nil {
		return AttentionAskResult{}, err
	}
	timeout := in.Timeout
	if timeout == 0 {
		timeout = AttentionTimeoutDefault
	}
	if timeout < AttentionTimeoutMin || timeout > AttentionTimeoutMax {
		return AttentionAskResult{}, ErrAttentionInvalidTimeout
	}
	clientRequestID := strings.TrimSpace(in.ClientRequestID)
	if utf8.RuneCountInString(clientRequestID) > 200 {
		return AttentionAskResult{}, ErrAttentionInvalidOptions
	}

	if clientRequestID != "" {
		existing, err := s.Queries.GetAttentionRequestByClientID(ctx, db.GetAttentionRequestByClientIDParams{
			WorkspaceID:     in.WorkspaceID,
			AgentID:         in.Agent.ID,
			ClientRequestID: pgtype.Text{String: clientRequestID, Valid: true},
		})
		if err == nil {
			return s.deduplicatedAsk(ctx, existing), nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return AttentionAskResult{}, err
		}
	}

	recipient, err := s.resolveAttentionRecipient(ctx, in.Issue, in.Agent, in.RecipientID)
	if err != nil {
		return AttentionAskResult{}, err
	}
	if in.EscalateTo.Valid {
		if err := s.requireAttentionMember(ctx, in.WorkspaceID, in.EscalateTo); err != nil {
			return AttentionAskResult{}, err
		}
	}

	optionsJSON, err := json.Marshal(options)
	if err != nil {
		return AttentionAskResult{}, fmt.Errorf("encode attention options: %w", err)
	}
	requestID := dbid.NewV7()
	now := time.Now().UTC()
	expiresAt := now.Add(timeout)

	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return AttentionAskResult{}, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	request, err := q.CreateAttentionRequest(ctx, db.CreateAttentionRequestParams{
		ID:              requestID,
		WorkspaceID:     in.WorkspaceID,
		IssueID:         in.Issue.ID,
		TaskID:          in.TaskID,
		AgentID:         in.Agent.ID,
		RecipientID:     recipient,
		Question:        question,
		Options:         optionsJSON,
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, Valid: true},
		EscalateTo:      in.EscalateTo,
		ClientRequestID: pgtype.Text{String: clientRequestID, Valid: clientRequestID != ""},
	})
	if err != nil {
		if clientRequestID != "" && isAttentionClientConflict(err) {
			_ = tx.Rollback(ctx)
			existing, getErr := s.Queries.GetAttentionRequestByClientID(ctx, db.GetAttentionRequestByClientIDParams{
				WorkspaceID:     in.WorkspaceID,
				AgentID:         in.Agent.ID,
				ClientRequestID: pgtype.Text{String: clientRequestID, Valid: true},
			})
			if getErr != nil {
				return AttentionAskResult{}, getErr
			}
			return s.deduplicatedAsk(ctx, existing), nil
		}
		return AttentionAskResult{}, fmt.Errorf("create attention request: %w", err)
	}

	item, err := createAttentionInboxItem(ctx, q, request, in.Agent, in.Issue, AttentionStatusOpen, pgtype.UUID{})
	if err != nil {
		return AttentionAskResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AttentionAskResult{}, err
	}
	return AttentionAskResult{Request: request, InboxItemID: item.ID, Created: true}, nil
}

func (s *AttentionService) deduplicatedAsk(ctx context.Context, request db.AttentionRequest) AttentionAskResult {
	result := AttentionAskResult{Request: request}
	if item, err := s.Queries.GetAttentionInboxItem(ctx, db.GetAttentionInboxItemParams{
		WorkspaceID: request.WorkspaceID,
		RecipientID: request.RecipientID,
		AttentionID: util.UUIDToString(request.ID),
	}); err == nil {
		result.InboxItemID = item.ID
	}
	return result
}

func isAttentionClientConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_attention_client"
}

// resolveAttentionRecipient picks who gets the card: the explicit target, the
// issue creator, the squad creator, or a workspace manager — the first one
// who is a member and may invoke the asking agent. Returning an empty id is a
// hard error; a request nobody can answer would sit open until it timed out.
func (s *AttentionService) resolveAttentionRecipient(ctx context.Context, issue db.Issue, agent db.Agent, explicit pgtype.UUID) (pgtype.UUID, error) {
	if explicit.Valid {
		if err := s.requireAttentionMember(ctx, issue.WorkspaceID, explicit); err != nil {
			return pgtype.UUID{}, err
		}
		allowed, err := memberMayInvokeAgent(ctx, s.Queries, agent, explicit, issue.WorkspaceID)
		if err != nil {
			return pgtype.UUID{}, err
		}
		if !allowed {
			return pgtype.UUID{}, ErrAttentionRecipient
		}
		return explicit, nil
	}

	candidates := make([]pgtype.UUID, 0, 4)
	if issue.CreatorType == "member" && issue.CreatorID.Valid {
		candidates = append(candidates, issue.CreatorID)
	}
	if issue.AssigneeType.String == "squad" && issue.AssigneeID.Valid {
		if squad, err := s.Queries.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{
			ID:          issue.AssigneeID,
			WorkspaceID: issue.WorkspaceID,
		}); err == nil && squad.CreatorID.Valid {
			candidates = append(candidates, squad.CreatorID)
		}
	}
	if managers, err := s.Queries.ListWorkspaceManagerUserIDs(ctx, issue.WorkspaceID); err == nil {
		candidates = append(candidates, managers...)
	}

	for _, candidate := range candidates {
		if !candidate.Valid {
			continue
		}
		if _, err := s.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
			UserID:      candidate,
			WorkspaceID: issue.WorkspaceID,
		}); err != nil {
			continue
		}
		allowed, err := memberMayInvokeAgent(ctx, s.Queries, agent, candidate, issue.WorkspaceID)
		if err != nil {
			return pgtype.UUID{}, err
		}
		if allowed {
			return candidate, nil
		}
	}
	return pgtype.UUID{}, ErrAttentionNoRecipient
}

func (s *AttentionService) requireAttentionMember(ctx context.Context, workspaceID, userID pgtype.UUID) error {
	if !userID.Valid {
		return ErrAttentionRecipient
	}
	if _, err := s.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID:      userID,
		WorkspaceID: workspaceID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAttentionRecipient
		}
		return err
	}
	return nil
}

func (s *AttentionService) Get(ctx context.Context, workspaceID, id pgtype.UUID) (db.AttentionRequest, error) {
	request, err := s.Queries.GetAttentionRequest(ctx, db.GetAttentionRequestParams{ID: id, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AttentionRequest{}, ErrAttentionNotFound
	}
	return request, err
}

type AttentionListParams struct {
	WorkspaceID pgtype.UUID
	IssueID     pgtype.UUID
	Status      string
	AgentID     pgtype.UUID
	RecipientID pgtype.UUID
}

func (s *AttentionService) List(ctx context.Context, in AttentionListParams) ([]db.AttentionRequest, error) {
	status := pgtype.Text{}
	if in.Status != "" {
		status = pgtype.Text{String: in.Status, Valid: true}
	}
	return s.Queries.ListAttentionRequests(ctx, db.ListAttentionRequestsParams{
		WorkspaceID: in.WorkspaceID,
		IssueID:     in.IssueID,
		Status:      status,
		AgentID:     in.AgentID,
		RecipientID: in.RecipientID,
	})
}

type AttentionAnswerInput struct {
	WorkspaceID pgtype.UUID
	ID          pgtype.UUID
	AnsweredBy  pgtype.UUID
	Answer      string
}

// Answer settles an open request and wakes the asking agent with the decision.
// The row lock makes an answer racing the timeout sweep (or another answer)
// resolve to exactly one terminal state.
func (s *AttentionService) Answer(ctx context.Context, in AttentionAnswerInput) (db.AttentionRequest, db.IssueWakeup, error) {
	answer := strings.TrimSpace(in.Answer)
	if n := utf8.RuneCountInString(answer); n < 1 || n > AttentionAnswerMaxRunes {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionInvalidAnswer
	}

	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return db.AttentionRequest{}, db.IssueWakeup{}, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	request, err := q.LockAttentionRequest(ctx, db.LockAttentionRequestParams{ID: in.ID, WorkspaceID: in.WorkspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionNotFound
	}
	if err != nil {
		return db.AttentionRequest{}, db.IssueWakeup{}, err
	}
	if request.Status != AttentionStatusOpen {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionNotOpen
	}
	// The request belongs to one person. Any other member with issue access can
	// see it through the API, but only the recipient's decision is an answer.
	if !sameUUID(in.AnsweredBy, request.RecipientID) {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionForbidden
	}
	if !request.ExpiresAt.Time.After(time.Now()) {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionExpired
	}
	options := decodeAttentionOptions(request.Options)
	if len(options) > 0 && !containsString(options, answer) {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionInvalidAnswer
	}

	updated, err := q.AnswerAttentionRequest(ctx, db.AnswerAttentionRequestParams{
		Answer:      pgtype.Text{String: answer, Valid: true},
		AnsweredBy:  in.AnsweredBy,
		ID:          in.ID,
		WorkspaceID: in.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AttentionRequest{}, db.IssueWakeup{}, ErrAttentionNotOpen
	}
	if err != nil {
		return db.AttentionRequest{}, db.IssueWakeup{}, err
	}
	if _, err := q.MarkAttentionInboxRead(ctx, db.MarkAttentionInboxReadParams{
		WorkspaceID: request.WorkspaceID,
		RecipientID: request.RecipientID,
		AttentionID: util.UUIDToString(request.ID),
	}); err != nil {
		return db.AttentionRequest{}, db.IssueWakeup{}, err
	}

	wakeup, err := createAttentionWakeup(ctx, q, updated, attentionAnswerInstruction(updated, answer))
	if err != nil {
		return db.AttentionRequest{}, db.IssueWakeup{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return db.AttentionRequest{}, db.IssueWakeup{}, err
	}
	return updated, wakeup, nil
}

// Cancel lets the asking agent withdraw a request it no longer needs. Only the
// agent that asked can cancel; a human settles it by answering instead.
func (s *AttentionService) Cancel(ctx context.Context, workspaceID, id, agentID pgtype.UUID) (db.AttentionRequest, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return db.AttentionRequest{}, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	request, err := q.LockAttentionRequest(ctx, db.LockAttentionRequestParams{ID: id, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AttentionRequest{}, ErrAttentionNotFound
	}
	if err != nil {
		return db.AttentionRequest{}, err
	}
	if request.AgentID != agentID {
		return db.AttentionRequest{}, ErrAttentionForbidden
	}
	if request.Status != AttentionStatusOpen {
		return db.AttentionRequest{}, ErrAttentionNotOpen
	}
	updated, err := q.CancelAttentionRequest(ctx, db.CancelAttentionRequestParams{ID: id, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AttentionRequest{}, ErrAttentionNotOpen
	}
	if err != nil {
		return db.AttentionRequest{}, err
	}
	if _, err := q.MarkAttentionInboxRead(ctx, db.MarkAttentionInboxReadParams{
		WorkspaceID: request.WorkspaceID,
		RecipientID: request.RecipientID,
		AttentionID: util.UUIDToString(request.ID),
	}); err != nil {
		return db.AttentionRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return db.AttentionRequest{}, err
	}
	return updated, nil
}

// TimeoutExpired settles open requests past their deadline and wakes the
// asking agent to decide for itself. Runs from the scheduler. Every request is
// settled in its own transaction: a poisoned row (an escalation target that
// left the workspace, a deleted agent or issue) must not roll back its batch
// mates or stay permanently at the head of the sweep.
func (s *AttentionService) TimeoutExpired(ctx context.Context, limit int32) (int, error) {
	if limit <= 0 {
		limit = 50
	}
	expired, err := s.Queries.ListExpiredOpenAttentionRequests(ctx, limit)
	if err != nil {
		return 0, err
	}
	settled := 0
	var failures []error
	for _, candidate := range expired {
		done, err := s.settleExpired(ctx, candidate)
		if err != nil {
			failures = append(failures, fmt.Errorf("attention request %s: %w", util.UUIDToString(candidate.ID), err))
			continue
		}
		if done {
			settled++
		}
	}
	if len(failures) > 0 {
		return settled, errors.Join(failures...)
	}
	return settled, nil
}

// settleExpired settles one request. The status-guarded update is the claim:
// an answer or cancel that lands first makes it affect zero rows and that side
// owns the outcome. The timeout and the asking agent's wakeup commit together;
// escalation delivery happens afterwards and is best-effort, because the
// request is already terminal and retrying it would never deliver the card
// anyway. A failed escalation is still reported so the scheduler logs it.
func (s *AttentionService) settleExpired(ctx context.Context, candidate db.AttentionRequest) (bool, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	request, err := q.TimeoutAttentionRequest(ctx, db.TimeoutAttentionRequestParams{
		ID:          candidate.ID,
		WorkspaceID: candidate.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Answered or cancelled while we looked at it — that side owns it.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := q.MarkAttentionInboxRead(ctx, db.MarkAttentionInboxReadParams{
		WorkspaceID: request.WorkspaceID,
		RecipientID: request.RecipientID,
		AttentionID: util.UUIDToString(request.ID),
	}); err != nil {
		return false, err
	}
	if _, err := createAttentionWakeup(ctx, q, request, attentionTimeoutInstruction(request)); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	if !request.EscalateTo.Valid {
		return true, nil
	}
	agent, err := s.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{
		ID:          request.AgentID,
		WorkspaceID: request.WorkspaceID,
	})
	if err != nil {
		return true, fmt.Errorf("escalation: %w", err)
	}
	issue, err := s.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
		ID:          request.IssueID,
		WorkspaceID: request.WorkspaceID,
	})
	if err != nil {
		return true, fmt.Errorf("escalation: %w", err)
	}
	if _, err := createAttentionInboxItem(ctx, s.Queries, request, agent, issue, AttentionStatusTimedOut, request.RecipientID); err != nil {
		return true, fmt.Errorf("escalation: %w", err)
	}
	return true, nil
}

// createAttentionInboxItem writes the human-facing card. Details stay all
// strings: the inbox renders them without a per-type schema, and options are
// carried as an encoded JSON string on purpose.
func createAttentionInboxItem(ctx context.Context, q *db.Queries, request db.AttentionRequest, agent db.Agent, issue db.Issue, status string, escalatedFrom pgtype.UUID) (db.InboxItem, error) {
	details := map[string]string{
		"attention_id": util.UUIDToString(request.ID),
		"issue_id":     util.UUIDToString(request.IssueID),
		"question":     request.Question,
		"options":      string(request.Options),
		"agent_id":     util.UUIDToString(request.AgentID),
		"agent_name":   agent.Name,
		"expires_at":   request.ExpiresAt.Time.UTC().Format(time.RFC3339),
		"status":       status,
	}
	if escalatedFrom.Valid {
		details["escalated_from"] = util.UUIDToString(escalatedFrom)
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return db.InboxItem{}, fmt.Errorf("encode attention inbox details: %w", err)
	}
	recipient := request.RecipientID
	if status == AttentionStatusTimedOut && request.EscalateTo.Valid {
		recipient = request.EscalateTo
	}
	// Deliberately issue-less: the inbox renders one row per issue (newest
	// notification wins), so an issue-linked card could be masked by a later
	// comment before anyone answered it. The card owns its row and links back
	// to the issue through details.issue_id.
	item, inserted, err := inbox.CreateIfEligible(ctx, q, db.CreateInboxItemParams{
		WorkspaceID:   request.WorkspaceID,
		RecipientType: "member",
		RecipientID:   recipient,
		Type:          AttentionInboxType,
		Severity:      AttentionInboxSeverity,
		IssueID:       pgtype.UUID{},
		Title:         issue.Title,
		Body:          pgtype.Text{String: request.Question, Valid: true},
		ActorType:     pgtype.Text{String: "agent", Valid: true},
		ActorID:       request.AgentID,
		Details:       encoded,
		ID:            dbid.NewV7(),
	})
	if err != nil {
		return db.InboxItem{}, err
	}
	if !inserted {
		return db.InboxItem{}, ErrAttentionRecipient
	}
	return item, nil
}

// createAttentionWakeup schedules the asking agent's next run. It is an "at"
// wakeup created by the recipient, which is the member whose invocation
// permission the wakeup dispatcher re-checks before firing.
func createAttentionWakeup(ctx context.Context, q *db.Queries, request db.AttentionRequest, instruction string) (db.IssueWakeup, error) {
	return q.CreateIssueWakeup(ctx, db.CreateIssueWakeupParams{
		ID:           dbid.NewV7(),
		WorkspaceID:  request.WorkspaceID,
		IssueID:      request.IssueID,
		AgentID:      request.AgentID,
		CreatedBy:    request.RecipientID,
		SourceTaskID: request.TaskID,
		Instruction:  instruction,
		Kind:         "at",
		Mode:         "once",
		EventTypes:   []string{},
		Timezone:     "UTC",
		NextFireAt:   pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
	})
}

func attentionAnswerInstruction(request db.AttentionRequest, answer string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "A human answered your attention request %s.\n\n", util.UUIDToString(request.ID))
	fmt.Fprintf(&b, "Question: %s\n", request.Question)
	if options := decodeAttentionOptions(request.Options); len(options) > 0 {
		fmt.Fprintf(&b, "Options: %s\n", strings.Join(options, " | "))
	}
	fmt.Fprintf(&b, "\nAnswer: %s\n\n", answer)
	b.WriteString("Continue the task using this decision. If you still need input, ask again with `multica attention ask`.")
	return b.String()
}

func attentionTimeoutInstruction(request db.AttentionRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Your attention request %s timed out without an answer.\n\n", util.UUIDToString(request.ID))
	fmt.Fprintf(&b, "Question: %s\n", request.Question)
	if options := decodeAttentionOptions(request.Options); len(options) > 0 {
		fmt.Fprintf(&b, "Options: %s\n", strings.Join(options, " | "))
	}
	b.WriteString("\nProceed with your best judgement, or report the work as blocked. Do not wait for an answer.")
	return b.String()
}

func normalizeAttentionQuestion(question string) (string, error) {
	trimmed := strings.TrimSpace(question)
	if n := utf8.RuneCountInString(trimmed); n < 1 || n > AttentionQuestionMaxRunes {
		return "", ErrAttentionInvalidQuestion
	}
	return trimmed, nil
}

func normalizeAttentionOptions(options []string) ([]string, error) {
	if len(options) > AttentionOptionsMax {
		return nil, ErrAttentionInvalidOptions
	}
	out := make([]string, 0, len(options))
	seen := make(map[string]struct{}, len(options))
	for _, option := range options {
		trimmed := strings.TrimSpace(option)
		if trimmed == "" || utf8.RuneCountInString(trimmed) > AttentionOptionMaxRunes {
			return nil, ErrAttentionInvalidOptions
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

func decodeAttentionOptions(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var options []string
	if err := json.Unmarshal(raw, &options); err != nil {
		return nil
	}
	return options
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
