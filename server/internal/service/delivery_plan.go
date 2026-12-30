package service

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

var ErrDeliveryPlanInvalid = errors.New("delivery plan invalid")

// DeliveryPlan is the short plan produced before a new request starts.
type DeliveryPlan struct {
	Split  bool               `json:"split"`
	Reason string             `json:"reason"`
	Items  []DeliveryPlanItem `json:"items"`
}

// DeliveryPlanItem is one executable piece of a delivery plan.
type DeliveryPlanItem struct {
	Title       string `json:"title"`
	Goal        string `json:"goal"`
	Acceptance  string `json:"acceptance"`
	AssigneeID  string `json:"assignee_id"`
	Stage       int    `json:"stage"`
	CodeScope   string `json:"code_scope"`
	OutOfScope  string `json:"out_of_scope"`
}

// DeliveryCandidate is one agent the planner may assign.
type DeliveryCandidate struct {
	ID   string
	Name string
}

const deliveryPlanSystemPrompt = `你在为一条开发需求写执行计划。只返回 JSON：
{"split":false,"reason":"...","items":[{"title":"...","goal":"...","acceptance":"...","assignee_id":"...","stage":1,"code_scope":"...","out_of_scope":"..."}]}
规则：
- 只有每一块都能单独验收，并且代码范围互不重叠或必须换负责人时，才把 split 设为 true。
- 按用户能看见的行为拆，不要按前端、后端、接口拆。
- 不能单独验收、会改同一批文件且负责人相同、或步骤必须前后相接时，split 必须为 false，items 只留一条。
- assignee_id 必须来自给定名单。
- stage 从 1 开始。同一阶段可以并行，后一阶段等前一阶段完成。
- 每条都必须有 title、goal、acceptance、assignee_id、code_scope、out_of_scope。
- 不要输出名单以外的负责人。`

// ParseDeliveryPlan validates a planner reply against the allowed assignees.
func ParseDeliveryPlan(raw string, allowed map[string]struct{}) (DeliveryPlan, error) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = strings.TrimSpace(raw)
	var plan DeliveryPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return DeliveryPlan{}, ErrDeliveryPlanInvalid
	}
	plan.Reason = strings.TrimSpace(plan.Reason)
	if len(plan.Items) == 0 {
		return DeliveryPlan{}, ErrDeliveryPlanInvalid
	}
	for i := range plan.Items {
		item := &plan.Items[i]
		item.Title = strings.TrimSpace(item.Title)
		item.Goal = strings.TrimSpace(item.Goal)
		item.Acceptance = strings.TrimSpace(item.Acceptance)
		item.AssigneeID = strings.TrimSpace(item.AssigneeID)
		item.CodeScope = strings.TrimSpace(item.CodeScope)
		item.OutOfScope = strings.TrimSpace(item.OutOfScope)
		if item.Stage <= 0 {
			item.Stage = 1
		}
		if item.Title == "" || item.Goal == "" || item.Acceptance == "" || item.AssigneeID == "" || item.CodeScope == "" || item.OutOfScope == "" {
			return DeliveryPlan{}, ErrDeliveryPlanInvalid
		}
		if _, ok := allowed[item.AssigneeID]; !ok {
			return DeliveryPlan{}, ErrDeliveryPlanInvalid
		}
	}
	if !plan.Split {
		plan.Items = plan.Items[:1]
		plan.Items[0].Stage = 1
		return plan, nil
	}
	if len(plan.Items) < 2 {
		plan.Split = false
		return plan, nil
	}
	if currentStageScopesOverlap(plan.Items) {
		return DeliveryPlan{}, ErrDeliveryPlanInvalid
	}
	return plan, nil
}

func currentStageScopesOverlap(items []DeliveryPlanItem) bool {
	stage := items[0].Stage
	for _, item := range items {
		if item.Stage < stage {
			stage = item.Stage
		}
	}
	var scopes []string
	for _, item := range items {
		if item.Stage != stage {
			continue
		}
		scopes = append(scopes, normalizeScope(item.CodeScope))
	}
	for i := 0; i < len(scopes); i++ {
		for j := i + 1; j < len(scopes); j++ {
			if scopesOverlap(scopes[i], scopes[j]) {
				return true
			}
		}
	}
	return false
}

func normalizeScope(scope string) string {
	scope = strings.ToLower(strings.TrimSpace(scope))
	scope = strings.ReplaceAll(scope, "\\", "/")
	return strings.Trim(scope, "/")
}

func scopesOverlap(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func deliveryPlanPrompt(title, description string, candidates []DeliveryCandidate) string {
	var b strings.Builder
	b.WriteString("可指派的智能体：\n")
	for _, candidate := range candidates {
		b.WriteString(candidate.ID)
		b.WriteString("\t")
		b.WriteString(candidate.Name)
		b.WriteByte('\n')
	}
	b.WriteString("\n标题：\n")
	b.WriteString(title)
	b.WriteString("\n描述：\n")
	b.WriteString(description)
	return b.String()
}

func childDescription(item DeliveryPlanItem) string {
	var b strings.Builder
	b.WriteString("目标：")
	b.WriteString(item.Goal)
	b.WriteString("\n验收：")
	b.WriteString(item.Acceptance)
	b.WriteString("\n代码范围：")
	b.WriteString(item.CodeScope)
	b.WriteString("\n不做：")
	b.WriteString(item.OutOfScope)
	b.WriteString("\n使用独立分支完成，不要改其他子任务的代码范围。")
	return b.String()
}

func mentionsIssueToken(text, token string) bool {
	text = strings.ToLower(text)
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "" {
		return false
	}
	return strings.Contains(text, token)
}

func digestEvidencePresent(source, claim string) bool {
	claim = compactEvidence(claim)
	if claim == "" {
		return true
	}
	source = compactEvidence(source)
	if strings.Contains(source, claim) {
		return true
	}
	// A digest line may shorten the source. Require a distinctive fragment
	// rather than accepting an unrelated paraphrase with no shared text.
	runes := []rune(claim)
	if len(runes) < 8 {
		return strings.Contains(source, claim)
	}
	fragment := string(runes[:8])
	return strings.Contains(source, fragment)
}

func compactEvidence(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
