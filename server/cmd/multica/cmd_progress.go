package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var progressCmd = &cobra.Command{
	Use:   "progress",
	Short: "Read issue progress in a workspace this agent belongs to",
	Long: `Read open issue progress for the person who started this agent run.

The lookup succeeds only when this agent belongs to the workspace and the
person asking can open it. The run's own workspace does not limit the read.
Writes stay inside the run's own workspace.

Requires a running task: use it from inside an agent run.`,
	Args: cobra.NoArgs,
	RunE: runProgress,
}

func init() {
	progressCmd.Flags().String("workspace", "", "Workspace name, slug, or id this agent belongs to")
	progressCmd.Flags().String("query", "", "Filter issues whose title contains this text")
	progressCmd.Flags().String("output", "table", "Output format: table or json")
	rootCmd.AddCommand(progressCmd)
}

func runProgress(cmd *cobra.Command, _ []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	query := url.Values{}
	if workspace, _ := cmd.Flags().GetString("workspace"); workspace != "" {
		query.Set("workspace", workspace)
	}
	if q, _ := cmd.Flags().GetString("query"); q != "" {
		query.Set("q", q)
	}
	path := "/api/agent/progress"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}

	var result map[string]any
	if err := client.GetJSON(ctx, path, &result); err != nil {
		return fmt.Errorf("read progress: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	return printProgressTable(result)
}

func printProgressTable(result map[string]any) error {
	if workspaces, ok := result["workspaces"].([]any); ok {
		if len(workspaces) == 0 {
			fmt.Fprintln(os.Stderr, "No workspaces.")
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "SLUG\tNAME\tID")
		for _, item := range workspaces {
			row, _ := item.(map[string]any)
			fmt.Fprintf(w, "%s\t%s\t%s\n", strVal(row, "slug"), strVal(row, "name"), strVal(row, "id"))
		}
		return w.Flush()
	}

	issues, _ := result["issues"].([]any)
	if len(issues) == 0 {
		fmt.Fprintln(os.Stderr, "No open issues.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tPRIORITY\tTITLE")
	for _, item := range issues {
		row, _ := item.(map[string]any)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
			strVal(row, "identifier"), strVal(row, "status"), strVal(row, "priority"), strVal(row, "title"))
	}
	return w.Flush()
}
