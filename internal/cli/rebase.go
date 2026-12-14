package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func (opt *changeSetOptions) rebaseCmd() *cobra.Command {
	var token, filename, actor string
	cmd := &cobra.Command{
		Use:   "rebase <id>",
		Short: "Preview a stale proposal on the latest contracts, or replace it with a checked review",
		Long:  "Preview a three-way merge without publishing or resetting approvals. For overlapping OpenAPI edits, supply a JSON file with choices keyed by interface, each containing active_contract_id and a paths object mapping JSON pointers to active or proposed. Preview again with those choices. Only --apply with the returned token replaces the review.",
		Example: `  tessera changeset rebase <id>
  tessera changeset rebase <id> --choices choices.json --format json
  tessera changeset rebase <id> --choices choices.json --apply <rebase_token>`,
		Args: changeSetIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			path := "/" + url.PathEscape(id) + "/rebase"
			body := map[string]any{}
			if cmd.Flags().Changed("choices") {
				choices, err := loadRebaseChoices(filename)
				if err != nil {
					return err
				}
				body["choices"] = choices
			}
			out := cmd.OutOrStdout()
			if cmd.Flags().Changed("apply") {
				if strings.TrimSpace(token) == "" {
					return fmt.Errorf("--apply requires the token from a ready rebase preview")
				}
				body["rebase_token"] = token
				body["actor"] = actor
				var result coordinator.Review
				if err := opt.request(cmd, path, body, &result); err != nil || opt.format == "json" {
					return err
				}
				fmt.Fprintf(out, "Replaced %s with pending review %s. No approvals transferred.\nInspect it with tessera changeset show %s%s\n", id, result.ChangeSet.ID, hintID(result.ChangeSet.ID, "CHANGESET_ID"), serverHint(cmd))
				return nil
			}
			var plan coordinator.RebasePreview
			if err := opt.request(cmd, path+"/preview", body, &plan); err != nil || opt.format == "json" {
				return err
			}
			if plan.Status == "" {
				return fmt.Errorf("server returned no rebase preview")
			}
			printRebase(out, id, plan, filename, serverHint(cmd))
			return nil
		},
	}
	cmd.Flags().StringVar(&filename, "choices", "", "Read overlap decisions from a JSON file")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor recorded on the replacement review")
	cmd.Flags().StringVar(&token, "apply", "", "Replace the review with this preview token, using the same choices")
	return cmd
}

func loadRebaseChoices(filename string) (coordinator.RebaseChoices, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var choices coordinator.RebaseChoices
	if err := dec.Decode(&choices); err != nil {
		return nil, fmt.Errorf("read choices: %w", err)
	}
	if len(choices) == 0 || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("expected one nonempty choices object")
	}
	return choices, nil
}

func printRebase(w io.Writer, id string, plan coordinator.RebasePreview, filename, server string) {
	fmt.Fprintf(w, "[%s] %s\n", plan.Status, plan.Summary)
	value := func(s *string) string {
		if s == nil {
			return "(absent)"
		}
		return strings.ReplaceAll(*s, "\n", "\n            ")
	}
	for _, conflict := range plan.Conflicts {
		fmt.Fprintf(w, "  %s  %s\n", conflict.InterfaceName, conflict.Message)
		if len(conflict.Overlaps) == 0 {
			continue
		}
		fmt.Fprintf(w, "  active_contract_id  %s\n", conflict.ActiveContractID)
		for _, overlap := range conflict.Overlaps {
			fmt.Fprintf(w, "    %s\n      base      %s\n      active    %s\n      proposed  %s\n", overlap.Path, value(overlap.Base), value(overlap.Active), value(overlap.Proposed))
		}
		fmt.Fprintln(w, "  Choose active or proposed at each path and preview again with --choices FILE. See --help for the JSON format.")
	}
	if plan.Check != nil {
		fmt.Fprintln(w, plan.Check.Summary)
		for _, ch := range plan.Check.Changes {
			fmt.Fprintf(w, "  %s  %s → %s  %s\n", ch.InterfaceName, ch.CurrentVersion, ch.ProposedVersion, ch.Diff.Summary)
			for _, change := range ch.Diff.Changes {
				fmt.Fprintf(w, "    [%s] %s\n", change.Severity, change.Message)
			}
		}
		for _, svc := range plan.Check.AffectedServices {
			fmt.Fprintf(w, "  %s  %s\n", svc.ServiceName, svc.Reason)
		}
		fmt.Fprintln(w, "Use --format json to inspect the full merged specifications in check.changes.")
	}
	if plan.Token != "" {
		extra := ""
		if filename != "" {
			extra = " --choices '" + strings.ReplaceAll(filename, "'", "'\\''") + "'"
		}
		fmt.Fprintf(w, "To replace the review, run tessera changeset rebase %s%s --apply %s%s\n", hintID(id, "CHANGESET_ID"), extra, hintID(plan.Token, "REBASE_TOKEN"), server)
	}
}
