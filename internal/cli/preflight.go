package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/localreview"
)

// The command and MCP share one report and the same repository-wide gate.
// A narrow query must never hide the failure of an unrelated operation.
func newPreflightCmd() *cobra.Command {
	var dir, base, head, format string
	var req localreview.PreflightRequest
	cmd := &cobra.Command{
		Use:   "preflight [file[:line] ...]",
		Short: "Trace source locations or review local changes",
		Long:  "Print the local agent preflight as JSON or concise text. Use up to eight project-relative locations. Multiple locations share the source scan and repository gate. With no file, review tracked changes or inspect recent history in a clean checkout. Replay a history entry with --head. A failed repository gate exits nonzero even when the requested line is unaffected. Check status for unresolved locations.",
		Example: `  tessera preflight
  tessera preflight -f text services/storefront/client.ts:4
  tessera preflight -f text services/storefront/client.ts:4 services/catalog/main.py:8
  tessera preflight --local ./shop --head HEAD --freeze
  tessera preflight --expected-base "$(git rev-parse HEAD)"`,
		Args: cobra.MaximumNArgs(localreview.MaxPreflightLocations),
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
			for _, arg := range args {
				file, line, hasLine := strings.Cut(arg, ":")
				loc := localreview.SourceLocation{File: strings.TrimPrefix(file, "./")}
				if loc.File == "" {
					return errors.New("provide a project-relative file or omit the location")
				}
				if hasLine {
					n, err := strconv.ParseInt(line, 10, 32)
					if err != nil || n <= 0 {
						return errors.New("use file:line with a positive line number")
					}
					loc.Line = int(n)
				}
				if len(args) == 1 {
					req.File, req.Line = loc.File, loc.Line
				} else {
					req.Locations = append(req.Locations, loc)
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
				if report.GateReason != "" {
					return fmt.Errorf("%w: %s", ErrBreaking, report.GateReason)
				}
				return ErrBreaking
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
	cmd.Flags().IntVar(&req.Limit, "limit", 5, "Maximum results per location or review (1..10)")
	return cmd
}
