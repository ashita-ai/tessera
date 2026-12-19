package cli

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func newWatchCmd() *cobra.Command {
	var base, head, filename string
	var send, baselineRules bool
	cmd := &cobra.Command{
		Use:     "watch [directory]",
		Short:   "Preview operation changes for a Git comparison, optionally notifying Slack",
		Example: "  tessera watch\n  tessera watch --base origin/main --head HEAD --baseline-rules\n  tessera watch --base HEAD^ --head HEAD --notify",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			if cmd.Flags().Changed("base") && strings.TrimSpace(base) == "" {
				return errors.New("--base requires a local Git revision")
			}
			if cmd.Flags().Changed("head") && strings.TrimSpace(head) == "" {
				return errors.New("--head requires a local Git revision")
			}
			if send && (head == "" || !cmd.Flags().Changed("base")) {
				return errors.New("--notify requires explicit --base and --head commits and reads rules from the base")
			}
			if head != "" && !cmd.Flags().Changed("base") {
				base = head + "^1"
			}
			ctx := cmd.Context()
			from, to, err := localreview.ResolvePair(ctx, dir, base, head)
			if err != nil {
				return err
			}
			var configCommit string
			if send || baselineRules {
				configCommit = from
			}
			rules, err := localreview.ReadWatchFile(ctx, dir, filename, configCommit)
			if err != nil {
				return err
			}
			preview, err := localreview.PreviewWatches(ctx, dir, from, to, rules)
			if err != nil {
				return err
			}
			for _, result := range preview.Results {
				if result.Status == "incomplete" {
					err = errors.New("could not verify all watched operations. No notifications sent")
					break
				}
			}
			if send && err == nil {
				err = localreview.SendSlackAlerts(ctx, preview.Notifications)
			}
			if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(preview); writeErr != nil {
				return writeErr
			}
			return err
		},
	}
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Compare this commit instead of tracked working files")
	cmd.Flags().StringVar(&filename, "file", localreview.WatchFilename, "Project-relative JSON watch file")
	cmd.Flags().BoolVar(&baselineRules, "baseline-rules", false, "Preview using the watch file from the baseline commit")
	cmd.Flags().BoolVar(&send, "notify", false, "Send matching Slack alerts using trusted baseline rules and TESSERA_SLACK_<DESTINATION> secrets")
	return cmd
}
