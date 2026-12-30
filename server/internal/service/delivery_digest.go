package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// DigestEntry is one sourced line in an issue digest.
type DigestEntry struct {
	Kind      string   `json:"kind"`
	Text      string   `json:"text"`
	SourceIDs []string `json:"source_ids"`
}

// RefreshDigest rebuilds the digest from the issue description and comments.
// A failed check stores needs_review so later runs read the original text.
func (s *DeliveryService) RefreshDigest(ctx context.Context, issue db.Issue) error {
	if s == nil || s.Queries == nil {
		return nil
	}
	comments, err := s.Queries.ListCommentsForIssue(ctx, db.ListCommentsForIssueParams{
		IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, Limit: 200,
	})
	if err != nil {
		return err
	}
	entries := buildDigestEntries(issue, comments)
	status := digestStatusReady
	if !digestEntriesValid(issue, comments, entries) {
		status = digestStatusReview
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	_, err = s.Queries.UpsertIssueDigest(ctx, db.UpsertIssueDigestParams{
		IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, Status: status, Body: raw,
	})
	return err
}

// DigestPrompt returns the digest block for a run, or empty when the digest
// is missing or waiting for review.
func (s *DeliveryService) DigestPrompt(ctx context.Context, issueID pgtype.UUID) string {
	if s == nil || s.Queries == nil {
		return ""
	}
	row, err := s.Queries.GetIssueDigest(ctx, issueID)
	if err != nil || row.Status != digestStatusReady {
		return ""
	}
	var entries []DigestEntry
	if err := json.Unmarshal(row.Body, &entries); err != nil || len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Digest]\n")
	for _, entry := range entries {
		b.WriteString("- ")
		b.WriteString(entry.Kind)
		b.WriteString(": ")
		b.WriteString(entry.Text)
		if len(entry.SourceIDs) > 0 {
			b.WriteString(" (")
			b.WriteString(strings.Join(entry.SourceIDs, ", "))
			b.WriteString(")")
		}
		b.WriteByte('\n')
	}
	b.WriteString("Use the source comment ids when you need the original wording.\n")
	return b.String()
}

func buildDigestEntries(issue db.Issue, comments []db.Comment) []DigestEntry {
	var entries []DigestEntry
	if goal := strings.TrimSpace(issue.Title); goal != "" {
		entries = append(entries, DigestEntry{Kind: "goal", Text: goal, SourceIDs: []string{util.UUIDToString(issue.ID)}})
	}
	if desc := strings.TrimSpace(textOrEmpty(issue.Description)); desc != "" {
		entries = append(entries, DigestEntry{Kind: "acceptance", Text: clipRunes(desc, 240), SourceIDs: []string{util.UUIDToString(issue.ID)}})
	}
	for _, comment := range comments {
		text := strings.TrimSpace(comment.Content)
		if text == "" {
			continue
		}
		kind := "decision"
		lower := strings.ToLower(text)
		if strings.Contains(lower, "验收") || strings.Contains(lower, "acceptance") {
			kind = "acceptance"
		} else if strings.Contains(text, "不做") || strings.Contains(lower, "out of scope") {
			kind = "out_of_scope"
		} else if strings.Contains(text, "？") || strings.Contains(text, "?") {
			kind = "open"
		}
		entries = append(entries, DigestEntry{
			Kind: kind, Text: clipRunes(text, 240), SourceIDs: []string{util.UUIDToString(comment.ID)},
		})
	}
	if len(entries) > 12 {
		entries = entries[len(entries)-12:]
	}
	return entries
}

func digestEntriesValid(issue db.Issue, comments []db.Comment, entries []DigestEntry) bool {
	sources := map[string]string{
		util.UUIDToString(issue.ID): issue.Title + "\n" + textOrEmpty(issue.Description),
	}
	for _, comment := range comments {
		sources[util.UUIDToString(comment.ID)] = comment.Content
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.Text) == "" || len(entry.SourceIDs) == 0 {
			return false
		}
		var source strings.Builder
		for _, id := range entry.SourceIDs {
			text, ok := sources[id]
			if !ok {
				return false
			}
			source.WriteString(text)
			source.WriteByte('\n')
		}
		if entry.Kind == "acceptance" || entry.Kind == "out_of_scope" || entry.Kind == "open" {
			if !digestEvidencePresent(source.String(), entry.Text) {
				return false
			}
		}
	}
	return true
}

func clipRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max])
}

// RouteParentFollowUp returns the child that should receive a parent follow-up.
// It returns the parent itself when the target is ambiguous.
func (s *DeliveryService) RouteParentFollowUp(ctx context.Context, parent db.Issue, content string) (db.Issue, error) {
	if s == nil || parent.ParentIssueID.Valid {
		return parent, nil
	}
	children, err := s.Queries.ListChildIssues(ctx, parent.ID)
	if err != nil {
		return parent, err
	}
	if len(children) == 0 {
		return parent, nil
	}
	var explicit []db.Issue
	for _, child := range children {
		if mentionsIssueToken(content, child.Title) || mentionsIssueToken(content, util.UUIDToString(child.ID)) {
			explicit = append(explicit, child)
		}
	}
	if len(explicit) == 1 {
		return explicit[0], nil
	}
	if len(explicit) > 1 {
		return parent, nil
	}
	var active []db.Issue
	for _, child := range children {
		if child.Status == "todo" || child.Status == "in_progress" || child.Status == "blocked" {
			active = append(active, child)
		}
	}
	if len(active) == 1 {
		return active[0], nil
	}
	return parent, nil
}

// DeliveryView is the API shape for plan failure and digest display.
type DeliveryView struct {
	Status        string        `json:"status"`
	FailureReason string        `json:"failure_reason"`
	DigestStatus  string        `json:"digest_status"`
	Digest        []DigestEntry `json:"digest"`
}

func (s *DeliveryService) View(ctx context.Context, issue db.Issue) (DeliveryView, error) {
	view := DeliveryView{Digest: []DigestEntry{}}
	if row, err := s.Queries.GetIssueDelivery(ctx, issue.ID); err == nil {
		view.Status = row.Status
		view.FailureReason = row.FailureReason
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return view, err
	}
	if row, err := s.Queries.GetIssueDigest(ctx, issue.ID); err == nil {
		view.DigestStatus = row.Status
		_ = json.Unmarshal(row.Body, &view.Digest)
		if view.Digest == nil {
			view.Digest = []DigestEntry{}
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return view, err
	}
	return view, nil
}
