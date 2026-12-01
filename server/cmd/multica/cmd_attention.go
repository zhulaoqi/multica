package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// Human-in-the-loop attention requests. A running agent asks a human a
// structured question; the answer (or its timeout) wakes the agent with a new
// run carrying the decision.

var attentionCmd = &cobra.Command{
	Use:   "attention",
	Short: "Ask a human for a decision and check the answers",
}

var attentionAskCmd = &cobra.Command{
	Use:   "ask",
	Short: "Ask a human to decide something",
	Long: `Ask the recipient (default: issue creator, squad owner, then a workspace
manager) a structured question. The request lands in their inbox; their answer
wakes you with a new run that carries the decision. If nobody answers before the
timeout, you are woken to decide for yourself instead.

Requires a running task: use it from inside an agent run.`,
	Args: cobra.NoArgs,
	RunE: runAttentionAsk,
}

var attentionListCmd = &cobra.Command{
	Use:   "list",
	Short: "List attention requests",
	Args:  cobra.NoArgs,
	RunE:  runAttentionList,
}

var attentionShowCmd = &cobra.Command{
	Use:   "show <id>",
	Short: "Show one attention request",
	Args:  exactArgs(1),
	RunE:  runAttentionShow,
}

func runAttentionAsk(cmd *cobra.Command, _ []string) error {
	question, _ := cmd.Flags().GetString("question")
	if strings.TrimSpace(question) == "" {
		return fmt.Errorf("--question is required")
	}
	options, _ := cmd.Flags().GetStringArray("option")

	body := map[string]any{"question": question, "options": options}

	if rawTimeout, _ := cmd.Flags().GetString("timeout"); rawTimeout != "" {
		d, err := time.ParseDuration(rawTimeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("--timeout must be a positive duration like 30m or 24h")
		}
		body["timeout_seconds"] = int64(d / time.Second)
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	if rawIssue, _ := cmd.Flags().GetString("issue"); rawIssue != "" {
		issueRef, err := resolveIssueRef(ctx, client, rawIssue)
		if err != nil {
			return fmt.Errorf("resolve issue: %w", err)
		}
		body["issue_id"] = issueRef.ID
	}
	for flag, key := range map[string]string{"to": "recipient_id", "escalate-to": "escalate_to"} {
		raw, _ := cmd.Flags().GetString(flag)
		if raw == "" {
			continue
		}
		userID, err := resolveAttentionMemberRef(ctx, client, raw)
		if err != nil {
			return fmt.Errorf("resolve --%s: %w", flag, err)
		}
		body[key] = userID
	}
	if clientRequestID, _ := cmd.Flags().GetString("client-request-id"); clientRequestID != "" {
		body["client_request_id"] = clientRequestID
	}

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/attention", body, &result); err != nil {
		return fmt.Errorf("ask attention: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	attention, _ := result["attention"].(map[string]any)
	if created, _ := result["created"].(bool); !created {
		fmt.Fprintln(os.Stderr, "Attention request already exists (client request id reused).")
	}
	fmt.Printf("Attention %s\n", strVal(attention, "id"))
	fmt.Printf("  status:   %s\n", strVal(attention, "status"))
	fmt.Printf("  recipient: %s\n", strVal(attention, "recipient_id"))
	fmt.Printf("  expires:  %s\n", strVal(attention, "expires_at"))
	if itemID := strVal(result, "inbox_item_id"); itemID != "" {
		fmt.Printf("  inbox:    %s\n", itemID)
	}
	fmt.Fprintln(os.Stderr, "\nThe request is open in the recipient's inbox; you will be woken with the answer.")
	return nil
}

func runAttentionList(cmd *cobra.Command, _ []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	query := url.Values{}
	if rawIssue, _ := cmd.Flags().GetString("issue"); rawIssue != "" {
		issueRef, err := resolveIssueRef(ctx, client, rawIssue)
		if err != nil {
			return fmt.Errorf("resolve issue: %w", err)
		}
		query.Set("issue_id", issueRef.ID)
	}
	if status, _ := cmd.Flags().GetString("status"); status != "" {
		switch status {
		case "open", "answered", "timed_out", "cancelled":
			query.Set("status", status)
		default:
			return fmt.Errorf("--status must be open, answered, timed_out or cancelled")
		}
	}
	path := "/api/attention"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var result map[string]any
	if err := client.GetJSON(ctx, path, &result); err != nil {
		return fmt.Errorf("list attention requests: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	rows, _ := result["attention_requests"].([]any)
	if len(rows) == 0 {
		fmt.Fprintln(os.Stderr, "No attention requests.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tEXPIRES\tCREATED\tQUESTION")
	for _, item := range rows {
		row, _ := item.(map[string]any)
		question := strVal(row, "question")
		if len([]rune(question)) > 60 {
			question = string([]rune(question)[:57]) + "..."
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			strVal(row, "id"), strVal(row, "status"), strVal(row, "expires_at"),
			strVal(row, "created_at"), question)
	}
	return w.Flush()
}

func runAttentionShow(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var result map[string]any
	if err := client.GetJSON(ctx, "/api/attention/"+url.PathEscape(args[0]), &result); err != nil {
		return fmt.Errorf("show attention request: %w", err)
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	attention, _ := result["attention"].(map[string]any)
	if len(attention) == 0 {
		return fmt.Errorf("attention request missing from response")
	}
	fmt.Printf("Attention %s\n", strVal(attention, "id"))
	fmt.Printf("  status:     %s\n", strVal(attention, "status"))
	fmt.Printf("  issue:      %s\n", strVal(attention, "issue_id"))
	fmt.Printf("  agent:      %s\n", strVal(attention, "agent_id"))
	fmt.Printf("  recipient:  %s\n", strVal(attention, "recipient_id"))
	fmt.Printf("  expires:    %s\n", strVal(attention, "expires_at"))
	fmt.Printf("  question:   %s\n", strVal(attention, "question"))
	if options, ok := attention["options"].([]any); ok && len(options) > 0 {
		parts := make([]string, 0, len(options))
		for _, option := range options {
			parts = append(parts, fmt.Sprint(option))
		}
		fmt.Printf("  options:    %s\n", strings.Join(parts, " | "))
	}
	if answer := strVal(attention, "answer"); answer != "" {
		fmt.Printf("  answer:     %s (by %s at %s)\n", answer, strVal(attention, "answered_by"), strVal(attention, "answered_at"))
	}
	return nil
}

// resolveAttentionMemberRef accepts a user UUID or finds a workspace member by
// email/name through the workspace member list.
func resolveAttentionMemberRef(ctx context.Context, client *cli.APIClient, ref string) (string, error) {
	if uuidRegexp.MatchString(ref) {
		return ref, nil
	}
	if client.WorkspaceID == "" {
		return "", fmt.Errorf("workspace ID is required to resolve members; use --workspace-id or set MULTICA_WORKSPACE_ID")
	}
	var members []map[string]any
	if err := client.GetJSON(ctx, "/api/workspaces/"+url.PathEscape(client.WorkspaceID)+"/members", &members); err != nil {
		return "", fmt.Errorf("fetch members: %w", err)
	}
	needle := strings.ToLower(strings.TrimSpace(ref))
	var matches []map[string]any
	for _, member := range members {
		email := strings.ToLower(strVal(member, "email"))
		name := strings.ToLower(strVal(member, "name"))
		if email == needle || (name != "" && strings.Contains(name, needle)) {
			matches = append(matches, member)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no member found matching %q", ref)
	case 1:
		return strVal(matches[0], "user_id"), nil
	default:
		parts := make([]string, 0, len(matches))
		for _, match := range matches {
			parts = append(parts, fmt.Sprintf("%s <%s>", strVal(match, "name"), strVal(match, "email")))
		}
		return "", fmt.Errorf("member %q is ambiguous: %s", ref, strings.Join(parts, ", "))
	}
}

func init() {
	attentionAskCmd.Flags().String("question", "", "Question to ask (required)")
	attentionAskCmd.Flags().StringArray("option", nil, "Answer option; repeat for multiple (max 10)")
	attentionAskCmd.Flags().String("timeout", "", "How long to wait before deciding for yourself, e.g. 30m or 24h (default 24h)")
	attentionAskCmd.Flags().String("to", "", "Recipient member (user id, email or name)")
	attentionAskCmd.Flags().String("escalate-to", "", "Member to notify if the request times out")
	attentionAskCmd.Flags().String("issue", "", "Issue to attach the request to (defaults to the task's issue)")
	attentionAskCmd.Flags().String("client-request-id", "", "Idempotency key; a retry returns the original request")
	attentionAskCmd.Flags().String("output", "table", "Output format: table or json")

	attentionListCmd.Flags().String("issue", "", "Filter by issue")
	attentionListCmd.Flags().String("status", "", "Filter by status: open, answered, timed_out or cancelled")
	attentionListCmd.Flags().String("output", "table", "Output format: table or json")

	attentionShowCmd.Flags().String("output", "table", "Output format: table or json")

	attentionCmd.AddCommand(attentionAskCmd)
	attentionCmd.AddCommand(attentionListCmd)
	attentionCmd.AddCommand(attentionShowCmd)

	rootCmd.AddCommand(attentionCmd)
}
