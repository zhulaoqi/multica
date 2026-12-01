package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/lark"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestMentionBotAgentIDFollowsTheSource(t *testing.T) {
	own := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	source := pgtype.UUID{Bytes: [16]byte{2}, Valid: true}
	if got := mentionBotAgentID(db.Agent{ID: own}); got != own {
		t.Fatalf("own bot = %v, want the agent itself", got)
	}
	if got := mentionBotAgentID(db.Agent{ID: own, SourceAgentID: source}); got != source {
		t.Fatalf("projection bot = %v, want the source agent", got)
	}
}

func TestTruncateFeishuBodyKeepsAShortDigest(t *testing.T) {
	if got := truncateFeishuBody("今天的摘要"); got != "今天的摘要" {
		t.Fatalf("short body changed: %q", got)
	}
	long := strings.Repeat("闻", feishuInboxBodyLimit+3)
	got := truncateFeishuBody(long)
	if !strings.HasSuffix(got, "…") || len([]rune(got)) > feishuInboxBodyLimit+3 {
		t.Fatalf("long body was not capped: runes=%d", len([]rune(got)))
	}
}

func TestResolveMentionBotWithoutABindingFallsThrough(t *testing.T) {
	_, ok := resolveMentionBot(context.Background(), nil, nil, map[string]any{
		"type": "mentioned", "recipient_type": "member", "body": "摘要",
	})
	if ok {
		t.Fatal("a mention with no database should keep the 易研 card")
	}
}

func TestResolveFeishuInboxSkipsNonMembersAndIntakeCards(t *testing.T) {
	_, ok := resolveFeishuInboxTarget(context.Background(), nil, nil, "app", "secret", map[string]any{
		"recipient_type": "agent",
		"type":           "new_comment",
	})
	if ok {
		t.Fatal("agents do not receive Feishu inbox messages")
	}
	_, ok = resolveFeishuInboxTarget(context.Background(), nil, nil, "app", "secret", map[string]any{
		"recipient_type": "member",
		"type":           "intake_blocker",
		"recipient_id":   "00000000-0000-0000-0000-000000000001",
		"workspace_id":   "00000000-0000-0000-0000-000000000002",
	})
	if ok {
		t.Fatal("intake blocker already has its own Feishu card")
	}
}

func TestFeishuInboxCardUsesChineseLabel(t *testing.T) {
	t.Setenv("MULTICA_APP_URL", "https://app.example.com")
	card, err := feishuInboxCard(context.Background(), nil, map[string]any{
		"type":     "mentioned",
		"title":    "看一下这个任务",
		"body":     "这里需要你确认",
		"severity": "action_required",
	}, lark.OrgDispatchWorker{}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"有人提到你", "看一下这个任务", "这里需要你确认", "https://app.example.com/inbox"} {
		if !strings.Contains(card, want) {
			t.Fatalf("card missing %q:\n%s", want, card)
		}
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(card), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["header"]; ok {
		t.Fatalf("inbox reply should use the headerless private-chat card style:\n%s", card)
	}
	body, _ := doc["body"].(map[string]any)
	elements, _ := body["elements"].([]any)
	if len(elements) != 2 {
		t.Fatalf("body elements = %d, want markdown plus open button", len(elements))
	}
	markdown, _ := elements[0].(map[string]any)
	if markdown["tag"] != "markdown" || !strings.HasPrefix(markdown["content"].(string), "**有人提到你**\n\n") {
		t.Fatalf("first element should preserve the notification label in markdown: %#v", markdown)
	}
}

func TestFeishuInboxCardMarksYiyanFallbackInGreyItalic(t *testing.T) {
	t.Setenv("MULTICA_APP_URL", "https://app.example.com")
	item := map[string]any{
		"type":  "mentioned",
		"title": "每日新闻摘要",
		"body":  "今天的摘要",
	}
	card, err := feishuInboxCard(context.Background(), nil, item, lark.OrgDispatchWorker{}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"今天的摘要",
		"<font color='grey'>",
		"您尚未绑定本人主要智能体对应的飞书机器人",
		"由易研代为发送",
		"占用易研的发送资源",
	} {
		if !strings.Contains(card, want) {
			t.Fatalf("fallback card missing %q:\n%s", want, card)
		}
	}
	if !strings.Contains(card, "*<font color='grey'>提示：") {
		t.Fatalf("fallback notice should be grey italic markdown:\n%s", card)
	}
	plain, err := feishuInboxCard(context.Background(), nil, item, lark.OrgDispatchWorker{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "由易研代为发送") {
		t.Fatalf("a card from the recipient's own bot must not carry the fallback notice:\n%s", plain)
	}
}

func TestFeishuInboxCardStatesTheNewStatusAndAssignee(t *testing.T) {
	t.Setenv("MULTICA_APP_URL", "https://app.example.com")
	status, err := feishuInboxCard(context.Background(), nil, map[string]any{
		"type":     "status_changed",
		"title":    "我想换项目",
		"issue_id": "00000000-0000-0000-0000-000000000009",
		"details": map[string]string{
			"from": "todo",
			"to":   "in_progress",
		},
	}, lark.OrgDispatchWorker{}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"状态已更新", "我想换项目", "待处理 → 处理中", "打开任务"} {
		if !strings.Contains(status, want) {
			t.Fatalf("status card missing %q:\n%s", want, status)
		}
	}
	if strings.Contains(status, "状态变了") {
		t.Fatalf("status card still uses the old title:\n%s", status)
	}

	assignee, err := feishuInboxCard(context.Background(), nil, map[string]any{
		"type":     "assignee_changed",
		"title":    "我想换项目",
		"issue_id": "00000000-0000-0000-0000-000000000009",
		"details": map[string]any{
			"prev_assignee_type": "member",
			"prev_assignee_id":   "00000000-0000-0000-0000-000000000001",
			"new_assignee_type":  "agent",
			"new_assignee_id":    "00000000-0000-0000-0000-000000000002",
		},
	}, lark.OrgDispatchWorker{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(assignee, "负责人已更新") || strings.Contains(assignee, "负责人变了") {
		t.Fatalf("assignee title = %s", assignee)
	}
	for _, id := range []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"} {
		if strings.Contains(assignee, id) {
			t.Fatalf("assignee card printed a raw id:\n%s", assignee)
		}
	}
}

// A process card says who is doing the work, above the change it reports.
func TestFeishuInboxCardNamesWhoIsDoingTheWork(t *testing.T) {
	t.Setenv("MULTICA_APP_URL", "https://app.example.com")
	item := map[string]any{
		"type":     "status_changed",
		"title":    "搞一个皇后算法",
		"issue_id": "00000000-0000-0000-0000-000000000009",
		"details":  map[string]string{"from": "todo", "to": "in_review"},
	}
	worker := lark.NewOrgDispatchWorker(service.DispatchHandoff{Kind: service.DispatchHandoffProject, Name: "AIHUB"}, true, "hzg的cursor")
	card, err := feishuInboxCard(context.Background(), nil, item, worker, false)
	if err != nil {
		t.Fatal(err)
	}
	order := []string{"搞一个皇后算法", "交给</font>　项目 AIHUB", "智能体</font>　hzg的cursor", "待处理 → 待验收"}
	last := -1
	for _, want := range order {
		at := strings.Index(card, want)
		if at <= last {
			t.Fatalf("card is missing %q or has it out of order:\n%s", want, card)
		}
		last = at
	}

	plain, err := feishuInboxCard(context.Background(), nil, item, lark.OrgDispatchWorker{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "交给") || strings.Contains(plain, "智能体") {
		t.Fatalf("an issue nobody dispatched shows empty who-is-doing lines:\n%s", plain)
	}
}
