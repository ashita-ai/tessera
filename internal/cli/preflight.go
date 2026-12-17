package cli

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/localreview"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// The command and MCP share one report and the same repository-wide gate.
// A narrow query must never hide the failure of an unrelated operation.
func newPreflightCmd() *cobra.Command {
	var dir, base, head, format string
	var req mcp.PreflightRequest
	cmd := &cobra.Command{
		Use:   "preflight [file[:line]]",
		Short: "Trace one source location or review local changes",
		Long:  "Print the local agent preflight as JSON or concise text. Use project-relative paths. With no file, review tracked changes or inspect recent history in a clean checkout. Replay a history entry with --head. A failed repository gate exits nonzero even when the requested line is unaffected. Check status for unresolved locations.",
		Example: `  tessera preflight
  tessera preflight -f text services/storefront/client.ts:4
  tessera preflight --local ./shop --head HEAD --freeze
  tessera preflight --expected-base "$(git rev-parse HEAD)"`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			if format != "json" && format != "text" {
				return errors.New("--format must be json or text")
			}
			if req.Limit < 1 || req.Limit > 10 {
				return errors.New("--limit must be between 1 and 10")
			}
			if flags.Changed("expected-base") && req.ExpectedBase == "" {
				return errors.New("--expected-base requires a full Git commit SHA")
			}
			if len(args) > 0 {
				file, line, hasLine := strings.Cut(args[0], ":")
				req.File = strings.TrimPrefix(file, "./")
				if req.File == "" {
					return errors.New("provide a project-relative file or omit the location")
				}
				if hasLine {
					n, err := strconv.ParseInt(line, 10, 32)
					if err != nil || n <= 0 {
						return errors.New("use file:line with a positive line number")
					}
					req.Line = int(n)
				}
			}
			project, err := localreview.NewProject(cmd.Context(), dir, base, head, flags.Changed("base"), flags.Changed("head"))
			if err != nil {
				return err
			}
			report, err := project.Check(cmd.Context(), req)
			if err != nil {
				return err
			}
			if format == "text" {
				err = writePreflightText(cmd.OutOrStdout(), report)
			} else {
				err = json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			if err != nil {
				return err
			}
			if report.Gate == "fail" {
				return errors.New(report.GateReason)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&format, "format", "f", "json", "Output format (json or text)")
	cmd.Flags().StringVar(&dir, "local", ".", "Local project directory")
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Compare a commit instead of tracked working files")
	cmd.Flags().StringVar(&req.ExpectedBase, "expected-base", "", "Require the comparison to use this full Git SHA as its base")
	cmd.Flags().BoolVar(&req.Freeze, "freeze", false, "Block source compatibility risks and incomplete comparisons")
	cmd.Flags().IntVar(&req.Limit, "limit", 5, "Maximum results to show (1..10)")
	return cmd
}
