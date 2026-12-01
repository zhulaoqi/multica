package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// Structured squad delegation. A leader delegates one child issue to one
// squad worker with an explicit goal/acceptance contract; the worker claims a
// run (which injects the brief), submits, and the leader accepts or rejects.
// The row in squad_delegation is the source of truth — these commands only
// drive the state machine.

var squadDelegationCmd = &cobra.Command{
	Use:   "delegation",
	Short: "Work with structured squad delegations",
}

// ── Delegate ────────────────────────────────────────────────────────────────

var squadDelegateCmd = &cobra.Command{
	Use:   "delegate <parent-issue>",
	Short: "Delegate a child issue to a squad worker",
	Long: `Create a structured delegation from the issue you are leading to one squad
worker agent. The child issue must be a sub-issue of the parent.

The worker receives the goal/acceptance contract when it claims its run, and
reports back with ` + "`multica squad delegation submit`" + ` instead of an @mention.
Accepting the submission moves the child issue to done automatically; the
parent issue is left for human acceptance.

Idempotent: repeat the same call with the same --client-request-id (or the
same child/worker/goal/acceptance) and you get the existing delegation back.`,
	Args: exactArgs(1),
	RunE: runSquadDelegate,
}

func runSquadDelegate(cmd *cobra.Command, args []string) error {
	childRef, _ := cmd.Flags().GetString("child")
	to, _ := cmd.Flags().GetString("to")
	goal, _ := cmd.Flags().GetString("goal")
	acceptance, _ := cmd.Flags().GetString("acceptance")
	input, _ := cmd.Flags().GetString("input")
	boundary, _ := cmd.Flags().GetString("boundary")
	clientRequestID, _ := cmd.Flags().GetString("client-request-id")

	if strings.TrimSpace(childRef) == "" {
		return fmt.Errorf("--child is required (child issue id or key)")
	}
	if strings.TrimSpace(to) == "" {
		return fmt.Errorf("--to is required (worker agent name or ID)")
	}
	if strings.TrimSpace(goal) == "" {
		return fmt.Errorf("--goal is required")
	}
	if strings.TrimSpace(acceptance) == "" {
		return fmt.Errorf("--acceptance is required")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	parentRef, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve parent issue: %w", err)
	}
	childResolved, err := resolveIssueRef(ctx, client, childRef)
	if err != nil {
		return fmt.Errorf("resolve child issue: %w", err)
	}
	workerID, err := resolveAgent(ctx, client, to)
	if err != nil {
		return fmt.Errorf("resolve worker agent: %w", err)
	}

	body := map[string]any{
		"child_issue_id":  childResolved.ID,
		"worker_agent_id": workerID,
		"goal":            strings.TrimSpace(goal),
		"acceptance":      strings.TrimSpace(acceptance),
	}
	if v := strings.TrimSpace(input); v != "" {
		body["input"] = v
	}
	if v := strings.TrimSpace(boundary); v != "" {
		body["boundary"] = v
	}
	if v := strings.TrimSpace(clientRequestID); v != "" {
		body["client_request_id"] = v
	}

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/issues/"+parentRef.ID+"/delegations", body, &result); err != nil {
		return fmt.Errorf("delegate: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	del := nestedMap(result, "delegation")
	dedup := boolVal(result, "deduplicated")
	action := "Delegation created"
	if dedup {
		action = "Delegation already existed"
	}
	fmt.Fprintf(os.Stderr, "%s: %s (child %s, worker %s, revision %s)\n",
		action, strVal(del, "id"), childResolved.Display, to, strVal(del, "revision"))
	return nil
}

// ── List ────────────────────────────────────────────────────────────────────

var squadDelegationListCmd = &cobra.Command{
	Use:   "list",
	Short: "List delegations of a parent issue",
	Args:  cobra.NoArgs,
	RunE:  runSquadDelegationList,
}

func runSquadDelegationList(cmd *cobra.Command, _ []string) error {
	issueRef, _ := cmd.Flags().GetString("issue")
	status, _ := cmd.Flags().GetString("status")
	if strings.TrimSpace(issueRef) == "" {
		return fmt.Errorf("--issue is required (parent issue id or key)")
	}
	switch status {
	case "", "assigned", "acked", "submitted", "accepted", "cancelled":
	default:
		return fmt.Errorf("invalid --status %q; valid values: assigned, acked, submitted, accepted, cancelled", status)
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	parentRef, err := resolveIssueRef(ctx, client, issueRef)
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}

	path := "/api/issues/" + parentRef.ID + "/delegations"
	if status != "" {
		path += "?status=" + status
	}
	var result map[string]any
	if err := client.GetJSON(ctx, path, &result); err != nil {
		return fmt.Errorf("list delegations: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	delegations, _ := result["delegations"].([]any)
	if len(delegations) == 0 {
		fmt.Fprintln(os.Stderr, "No delegations found.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tREV\tWORKER\tCHILD\tSUBMISSION")
	for _, item := range delegations {
		del, _ := item.(map[string]any)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			strVal(del, "id"), strVal(del, "status"), strVal(del, "revision"),
			strVal(del, "worker_agent_id"), strVal(del, "child_issue_id"),
			strVal(del, "current_submission_id"))
	}
	return w.Flush()
}

// ── Show ────────────────────────────────────────────────────────────────────

var squadDelegationShowCmd = &cobra.Command{
	Use:   "show <delegation-id>",
	Short: "Show one delegation with its submission",
	Args:  exactArgs(1),
	RunE:  runSquadDelegationShow,
}

func runSquadDelegationShow(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var result map[string]any
	if err := client.GetJSON(ctx, "/api/delegations/"+args[0], &result); err != nil {
		return fmt.Errorf("get delegation: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	del := nestedMap(result, "delegation")
	child := nestedMap(result, "child_issue")
	fmt.Printf("ID:           %s\n", strVal(del, "id"))
	fmt.Printf("Status:       %s (revision %s)\n", strVal(del, "status"), strVal(del, "revision"))
	fmt.Printf("Child issue:  %s %s\n", strVal(child, "identifier"), strVal(child, "title"))
	fmt.Printf("Worker:       %s\n", strVal(del, "worker_agent_id"))
	fmt.Printf("Goal:         %s\n", strVal(del, "goal"))
	fmt.Printf("Acceptance:   %s\n", strVal(del, "acceptance"))
	if v := strVal(del, "boundary"); v != "" {
		fmt.Printf("Boundary:     %s\n", v)
	}
	if sub := nestedMap(result, "submission"); len(sub) > 0 {
		fmt.Printf("Submission:   %s (%s)\n", strVal(sub, "id"), strVal(sub, "status"))
		fmt.Printf("Summary:      %s\n", strVal(sub, "summary"))
	}
	if rej := nestedMap(result, "last_rejection"); len(rej) > 0 {
		fmt.Printf("Last reject:  revision %s — %s\n", strVal(rej, "revision"), strVal(rej, "decision_note"))
	}
	return nil
}

// ── Submit ──────────────────────────────────────────────────────────────────

var squadDelegationSubmitCmd = &cobra.Command{
	Use:   "submit <delegation-id>",
	Short: "Submit work for leader acceptance",
	Long: `Submit the result of a delegated child issue for the leader's acceptance.

Run this from the worker's own run (the task id travels automatically). The
leader is woken with your summary; accepting closes the child issue, rejecting
sends a new revision back with the reason.

Idempotent per revision: repeating the same call with the same
--client-request-id returns the existing submission.`,
	Args: exactArgs(1),
	RunE: runSquadDelegationSubmit,
}

func runSquadDelegationSubmit(cmd *cobra.Command, args []string) error {
	summary, _ := cmd.Flags().GetString("summary")
	if strings.TrimSpace(summary) == "" {
		return fmt.Errorf("--summary is required (what changed and how you verified it)")
	}
	commentID, _ := cmd.Flags().GetString("comment")
	clientRequestID, _ := cmd.Flags().GetString("client-request-id")

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	body := map[string]any{"summary": strings.TrimSpace(summary)}
	if v := strings.TrimSpace(commentID); v != "" {
		body["comment_id"] = v
	}
	if v := strings.TrimSpace(clientRequestID); v != "" {
		body["client_request_id"] = v
	}

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/delegations/"+args[0]+"/submit", body, &result); err != nil {
		return fmt.Errorf("submit delegation: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	sub := nestedMap(result, "submission")
	fmt.Fprintf(os.Stderr, "Submitted delegation %s: revision %s (submission %s)\n",
		args[0], strVal(sub, "revision"), strVal(sub, "id"))
	return nil
}

// ── Accept ──────────────────────────────────────────────────────────────────

var squadDelegationAcceptCmd = &cobra.Command{
	Use:   "accept <delegation-id>",
	Short: "Accept a submission and close the child issue",
	Args:  exactArgs(1),
	RunE:  runSquadDelegationAccept,
}

func runSquadDelegationAccept(cmd *cobra.Command, args []string) error {
	submissionID, _ := cmd.Flags().GetString("submission")
	if strings.TrimSpace(submissionID) == "" {
		return fmt.Errorf("--submission is required (use `delegation show` to find the current submission id)")
	}
	note, _ := cmd.Flags().GetString("note")

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	body := map[string]any{"submission_id": strings.TrimSpace(submissionID)}
	if v := strings.TrimSpace(note); v != "" {
		body["note"] = v
	}

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/delegations/"+args[0]+"/accept", body, &result); err != nil {
		return fmt.Errorf("accept delegation: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	child := nestedMap(result, "child_issue")
	fmt.Fprintf(os.Stderr, "Delegation %s accepted; child %s is %s.\n",
		args[0], strVal(child, "identifier"), strVal(child, "status"))
	return nil
}

// ── Reject ──────────────────────────────────────────────────────────────────

var squadDelegationRejectCmd = &cobra.Command{
	Use:   "reject <delegation-id>",
	Short: "Reject a submission and send a new revision to the worker",
	Args:  exactArgs(1),
	RunE:  runSquadDelegationReject,
}

func runSquadDelegationReject(cmd *cobra.Command, args []string) error {
	submissionID, _ := cmd.Flags().GetString("submission")
	reason, _ := cmd.Flags().GetString("reason")
	if strings.TrimSpace(submissionID) == "" {
		return fmt.Errorf("--submission is required (use `delegation show` to find the current submission id)")
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("--reason is required (the worker sees it in the next brief)")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	body := map[string]any{
		"submission_id": strings.TrimSpace(submissionID),
		"reason":        strings.TrimSpace(reason),
	}

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/delegations/"+args[0]+"/reject", body, &result); err != nil {
		return fmt.Errorf("reject delegation: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	del := nestedMap(result, "delegation")
	fmt.Fprintf(os.Stderr, "Delegation %s rejected; worker re-queued at revision %s.\n",
		args[0], strVal(del, "revision"))
	return nil
}

// ── Cancel ──────────────────────────────────────────────────────────────────

var squadDelegationCancelCmd = &cobra.Command{
	Use:   "cancel <delegation-id>",
	Short: "Cancel an active delegation",
	Args:  exactArgs(1),
	RunE:  runSquadDelegationCancel,
}

func runSquadDelegationCancel(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/delegations/"+args[0]+"/cancel", map[string]any{}, &result); err != nil {
		return fmt.Errorf("cancel delegation: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	fmt.Fprintf(os.Stderr, "Delegation %s cancelled.\n", args[0])
	return nil
}

// ── Helpers ─────────────────────────────────────────────────────────────────

func boolVal(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}

// ── Init ────────────────────────────────────────────────────────────────────

func init() {
	squadDelegateCmd.Flags().String("child", "", "Child issue id or key (required, must be a sub-issue of the parent)")
	squadDelegateCmd.Flags().String("to", "", "Worker agent name or ID (required, must be a squad agent)")
	squadDelegateCmd.Flags().String("goal", "", "What the worker must achieve (required)")
	squadDelegateCmd.Flags().String("acceptance", "", "How the leader will judge the result (required)")
	squadDelegateCmd.Flags().String("input", "", "Extra context: files, constraints, references")
	squadDelegateCmd.Flags().String("boundary", "", "What the worker must not do")
	squadDelegateCmd.Flags().String("client-request-id", "", "Idempotency key for retries")
	squadDelegateCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationListCmd.Flags().String("issue", "", "Parent issue id or key (required)")
	squadDelegationListCmd.Flags().String("status", "", "Filter: assigned, acked, submitted, accepted, cancelled")
	squadDelegationListCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationShowCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationSubmitCmd.Flags().String("summary", "", "What changed and how you verified it (required)")
	squadDelegationSubmitCmd.Flags().String("comment", "", "Comment id on the child issue to link")
	squadDelegationSubmitCmd.Flags().String("client-request-id", "", "Idempotency key for retries")
	squadDelegationSubmitCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationAcceptCmd.Flags().String("submission", "", "Submission id to accept (required)")
	squadDelegationAcceptCmd.Flags().String("note", "", "Optional note recorded with the decision")
	squadDelegationAcceptCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationRejectCmd.Flags().String("submission", "", "Submission id to reject (required)")
	squadDelegationRejectCmd.Flags().String("reason", "", "Why it was rejected; shown to the worker (required)")
	squadDelegationRejectCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationCancelCmd.Flags().String("output", "table", "Output format: table or json")

	squadDelegationCmd.AddCommand(squadDelegationListCmd)
	squadDelegationCmd.AddCommand(squadDelegationShowCmd)
	squadDelegationCmd.AddCommand(squadDelegationSubmitCmd)
	squadDelegationCmd.AddCommand(squadDelegationAcceptCmd)
	squadDelegationCmd.AddCommand(squadDelegationRejectCmd)
	squadDelegationCmd.AddCommand(squadDelegationCancelCmd)

	squadCmd.AddCommand(squadDelegateCmd)
	squadCmd.AddCommand(squadDelegationCmd)
}
