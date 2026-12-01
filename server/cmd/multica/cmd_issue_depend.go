package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// Issue dependency (task DAG) commands. An edge "A depends on B" holds A's
// agent runs at claim time until B is done, cancelled, or its delegation is
// accepted. "related" edges are informational and never gate.

var issueDependCmd = &cobra.Command{
	Use:   "depend",
	Short: "Manage issue dependencies (task DAG edges)",
}

var issueDependAddCmd = &cobra.Command{
	Use:   "add <issue> <depends-on>",
	Short: "Make an issue wait for another issue",
	Long: `Make <issue> wait for <depends-on>. While the prerequisite is open, tasks for
<issue> stay queued and are not claimed; once it closes (or its squad delegation
is accepted), the assignee is woken and the queued work proceeds.

Use --type related for a link that does not gate.`,
	Args: exactArgs(2),
	RunE: runIssueDependAdd,
}

func runIssueDependAdd(cmd *cobra.Command, args []string) error {
	edgeType, _ := cmd.Flags().GetString("type")
	switch edgeType {
	case "", "blocked_by", "blocks", "related":
	default:
		return fmt.Errorf("--type must be blocked_by, blocks or related")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	issueRef, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	dependsRef, err := resolveIssueRef(ctx, client, args[1])
	if err != nil {
		return fmt.Errorf("resolve depends-on issue: %w", err)
	}

	body := map[string]any{"depends_on_issue_id": dependsRef.ID}
	if edgeType != "" {
		body["type"] = edgeType
	}
	var result map[string]any
	if err := client.PostJSON(ctx, "/api/issues/"+issueRef.ID+"/dependencies", body, &result); err != nil {
		return fmt.Errorf("add dependency: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	if created, _ := result["created"].(bool); created {
		fmt.Fprintf(os.Stderr, "%s now waits for %s.\n", issueRef.Display, dependsRef.Display)
	} else {
		// The edge may have been promoted (related -> gating) or demoted; the
		// response carries the type that is now in effect.
		edgeType := ""
		if dep, ok := result["dependency"].(map[string]any); ok {
			edgeType, _ = dep["type"].(string)
		}
		if edgeType == "" {
			fmt.Fprintf(os.Stderr, "Dependency already exists: %s waits for %s.\n", issueRef.Display, dependsRef.Display)
		} else {
			fmt.Fprintf(os.Stderr, "Dependency already exists: %s waits for %s (type %s).\n",
				issueRef.Display, dependsRef.Display, edgeType)
		}
	}
	return nil
}

var issueDependRemoveCmd = &cobra.Command{
	Use:   "remove <issue> <depends-on>",
	Short: "Remove a dependency edge",
	Args:  exactArgs(2),
	RunE:  runIssueDependRemove,
}

func runIssueDependRemove(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	issueRef, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	dependsRef, err := resolveIssueRef(ctx, client, args[1])
	if err != nil {
		return fmt.Errorf("resolve depends-on issue: %w", err)
	}

	path := "/api/issues/" + issueRef.ID + "/dependencies/" + url.PathEscape(dependsRef.ID)
	if err := client.DeleteJSON(ctx, path); err != nil {
		return fmt.Errorf("remove dependency: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, map[string]any{
			"issue_id":            issueRef.ID,
			"depends_on_issue_id": dependsRef.ID,
			"removed":             true,
		})
	}
	fmt.Fprintf(os.Stderr, "%s no longer waits for %s.\n", issueRef.Display, dependsRef.Display)
	return nil
}

var issueDependListCmd = &cobra.Command{
	Use:   "list <issue>",
	Short: "List an issue's dependencies",
	Args:  exactArgs(1),
	RunE:  runIssueDependList,
}

func runIssueDependList(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	issueRef, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	var result map[string]any
	if err := client.GetJSON(ctx, "/api/issues/"+issueRef.ID+"/dependencies", &result); err != nil {
		return fmt.Errorf("list dependencies: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}

	deps, _ := result["dependencies"].([]any)
	if len(deps) == 0 {
		fmt.Fprintln(os.Stderr, "No dependencies.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "IDENTIFIER\tTYPE\tGATING\tSATISFIED\tSTATUS\tTITLE")
	for _, item := range deps {
		dep, _ := item.(map[string]any)
		satisfied := strVal(dep, "satisfied")
		if via := strVal(dep, "satisfied_via"); via != "" {
			satisfied = "yes (" + strings.TrimSpace(via) + ")"
		}
		if satisfied == "false" {
			satisfied = "no"
		} else if satisfied == "true" {
			satisfied = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			strVal(dep, "identifier"), strVal(dep, "type"), strVal(dep, "gating"),
			satisfied, strVal(dep, "status"), strVal(dep, "title"))
	}
	return w.Flush()
}

func init() {
	issueDependAddCmd.Flags().String("type", "blocked_by", "Edge type: blocked_by, blocks or related (related does not gate)")
	issueDependAddCmd.Flags().String("output", "table", "Output format: table or json")

	issueDependRemoveCmd.Flags().String("output", "table", "Output format: table or json")

	issueDependListCmd.Flags().String("output", "table", "Output format: table or json")

	issueDependCmd.AddCommand(issueDependAddCmd)
	issueDependCmd.AddCommand(issueDependRemoveCmd)
	issueDependCmd.AddCommand(issueDependListCmd)

	issueCmd.AddCommand(issueDependCmd)
}
