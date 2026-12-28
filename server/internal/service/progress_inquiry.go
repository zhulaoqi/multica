package service

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/workspaceaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// InquiryKind is what a free-text message is asking for before any work is
// created. Progress answers in place. Clarify asks one question. None means
// the sentence is still a request to dispatch.
type InquiryKind int

const (
	InquiryNone InquiryKind = iota
	InquiryProgress
	InquiryClarify
)

const (
	progressInquiryScanLimit = 80
	progressInquiryPageLimit = 20
	progressClarifyCopy      = "这是要查进度，还是要派一件新活？查进度可以直接说「进度怎么样了」，或点名项目。"
	progressMissingCopy      = "没有找到你能查看的这个项目。"
	progressNoDispatchCopy   = "你目前没有进行中的派活。要看某个项目，可以说「看下项目名下面的工作情况」。"
	progressEmptyProjectCopy = "这个项目里目前没有你能看见的进行中事项。"
)

var progressPhrases = []string{
	"进度", "进展", "咋样", "怎么样", "怎样了", "到哪了", "到哪儿了", "工作情况", "我的任务",
}

var clarifyPhrases = []string{"看下", "看看", "查一下", "查查", "看一下"}

// ClassifyProgressInquiry decides whether a sentence is asking for progress,
// is too vague to act on, or is still a request to create work.
func ClassifyProgressInquiry(text string) InquiryKind {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return InquiryNone
	}
	for _, phrase := range progressPhrases {
		if strings.Contains(trimmed, phrase) {
			return InquiryProgress
		}
	}
	if isBareLookup(trimmed) {
		return InquiryClarify
	}
	return InquiryNone
}

func isBareLookup(text string) bool {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("?？。.!！,，", r) {
			return -1
		}
		return r
	}, text)
	for _, phrase := range clarifyPhrases {
		if cleaned == phrase {
			return true
		}
	}
	return false
}

// ProgressInquiry answers progress questions with the asker's own access.
// It never creates work.
type ProgressInquiry struct {
	Queries *db.Queries
	DB      workspaceaccess.RowQuerier
	Chat    *OrgDispatchService
}

// AnswerProgress returns the chat reply for a progress or clarify sentence.
func (p *ProgressInquiry) AnswerProgress(ctx context.Context, userID pgtype.UUID, text string) (string, error) {
	switch ClassifyProgressInquiry(text) {
	case InquiryClarify:
		return progressClarifyCopy, nil
	case InquiryProgress:
		return p.answerProgress(ctx, userID, text)
	default:
		return "", nil
	}
}

func (p *ProgressInquiry) answerProgress(ctx context.Context, userID pgtype.UUID, text string) (string, error) {
	workspaces, err := p.Queries.ListWorkspaces(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("list asker workspaces: %w", err)
	}
	if matched, mentioned := matchMentionedWorkspace(workspaces, text); mentioned {
		if matched.ID.Valid {
			return p.projectProgress(ctx, userID, matched)
		}
		return progressMissingCopy, nil
	}
	return p.ownDispatchProgress(ctx, userID)
}

func (p *ProgressInquiry) ownDispatchProgress(ctx context.Context, userID pgtype.UUID) (string, error) {
	if p.Chat == nil {
		return progressNoDispatchCopy, nil
	}
	dispatches, err := p.Chat.ListChatDispatches(ctx, userID, 10)
	if err != nil {
		return "", err
	}
	if len(dispatches) == 0 {
		return progressNoDispatchCopy, nil
	}
	var b strings.Builder
	b.WriteString("你进行中的派活：")
	for i, dispatch := range dispatches {
		fmt.Fprintf(&b, "\n%d. %s — %s（%s）", i+1, dispatch.Identifier, dispatch.Title, inquiryDispatchState(dispatch))
	}
	return b.String(), nil
}

func inquiryDispatchState(dispatch ChatDispatch) string {
	switch {
	case dispatch.StatusCategory == "unstarted":
		return "待开始"
	case dispatch.LeaderState == "failed":
		return "队长执行失败"
	case dispatch.StatusCategory == "started":
		return "进行中"
	default:
		return dispatch.Status
	}
}

func (p *ProgressInquiry) projectProgress(ctx context.Context, userID pgtype.UUID, workspace db.Workspace) (string, error) {
	access, err := workspaceaccess.Resolve(ctx, p.Queries, workspace.ID, userID, false)
	if err != nil {
		return progressMissingCopy, nil
	}
	if !access.Allowed() {
		return progressMissingCopy, nil
	}
	scope, err := workspaceaccess.ResolveIssueScope(ctx, p.Queries, access)
	if err != nil {
		return "", fmt.Errorf("resolve issue visibility: %w", err)
	}
	rows, err := p.Queries.ListIssuesForProgress(ctx, db.ListIssuesForProgressParams{
		WorkspaceID: workspace.ID,
		Limit:       progressInquiryScanLimit,
	})
	if err != nil {
		return "", fmt.Errorf("list project issues: %w", err)
	}
	ids := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	visible, err := scope.VisibleIDs(ctx, p.DB, ids)
	if err != nil {
		return "", fmt.Errorf("filter visible issues: %w", err)
	}

	lines := make([]string, 0, progressInquiryPageLimit)
	for _, row := range rows {
		if !visible[row.ID] {
			continue
		}
		category := issuestatus.Category(ctx, p.Queries, workspace.ID, row.Status)
		if category == issuestatus.CategoryDone || category == issuestatus.CategoryClosed {
			continue
		}
		lines = append(lines, fmt.Sprintf("%d. %s — %s（%s）",
			len(lines)+1,
			IssueIdentifier(workspace.IssuePrefix, row.Number),
			row.Title,
			inquiryIssueState(category, row.Status),
		))
		if len(lines) == progressInquiryPageLimit {
			break
		}
	}
	if len(lines) == 0 {
		return workspace.Name + "：" + progressEmptyProjectCopy, nil
	}
	return workspace.Name + " 进行中的事项：\n" + strings.Join(lines, "\n"), nil
}

func inquiryIssueState(category, status string) string {
	switch category {
	case issuestatus.CategoryUnstarted:
		return "待开始"
	case issuestatus.CategoryStarted:
		return "进行中"
	default:
		return status
	}
}

// matchMentionedWorkspace finds a workspace the asker can open whose name or
// slug appears in the sentence. mentioned is true when the sentence names a
// project-like token even if that project is not visible.
func matchMentionedWorkspace(workspaces []db.Workspace, text string) (db.Workspace, bool) {
	lower := strings.ToLower(text)
	var best db.Workspace
	bestLen := 0
	for _, ws := range workspaces {
		for _, token := range []string{ws.Slug, ws.Name} {
			token = strings.TrimSpace(token)
			if token == "" {
				continue
			}
			if strings.Contains(lower, strings.ToLower(token)) && len([]rune(token)) > bestLen {
				best = ws
				bestLen = len([]rune(token))
			}
		}
	}
	if bestLen > 0 {
		return best, true
	}
	if token := mentionedProjectToken(text); token != "" {
		return db.Workspace{}, true
	}
	return db.Workspace{}, false
}

func mentionedProjectToken(text string) string {
	for _, marker := range []string{"下面", "项目"} {
		if i := strings.Index(text, marker); i > 0 {
			prefix := strings.TrimSpace(text[:i])
			prefix = strings.TrimPrefix(prefix, "看下")
			prefix = strings.TrimPrefix(prefix, "看看")
			prefix = strings.TrimSpace(prefix)
			if prefix != "" && !strings.Contains(prefix, " ") {
				return prefix
			}
		}
	}
	return ""
}
