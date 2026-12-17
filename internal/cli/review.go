package cli

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/localreview"
)

// ErrBreaking lets main set a failing exit status without polluting JSON output.
var ErrBreaking = localreview.ErrBreaking

func newReviewCmd() *cobra.Command {
	var base, head, format, findingID, expectedReview string
	var serverURL, apiKey, environment string
	var limit, offset int
	var callers, routes, failWire, freeze bool
	cmd := &cobra.Command{
		Use:     "review [directory]",
		Short:   "Check changed contracts against a local Git revision without a server",
		Example: "  tessera review --format brief\n  tessera review --base origin/main --head HEAD --format markdown\n  tessera review --base origin/main --freeze --format brief\n  tessera review --head HEAD --routes\n  tessera review --base origin/main --callers --format json\n  tessera review --base origin/main --server https://tessera.internal --format brief",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			serverCfg, err := buildOptionalServerConfig(cmd, serverURL, apiKey, environment)
			if err != nil {
				return err
			}
			if freeze {
				if cmd.Flags().Changed("routes") && !routes ||
					cmd.Flags().Changed("callers") && !callers ||
					cmd.Flags().Changed("fail-on-wire") && !failWire {
					return errors.New("--freeze requires route, caller and Go JSON checks. Remove the conflicting false flag")
				}
				routes, callers = true, true
			}
			if cmd.Flags().Changed("expected-review") && (format != "brief" || strings.TrimSpace(expectedReview) == "") {
				return errors.New("--expected-review requires --format brief and the previous review_id")
			}
			switch format {
			case "brief":
				if limit < 1 || limit > 20 || offset < 0 {
					return errors.New("brief requires --limit 1..20 and a nonnegative --offset")
				}
				if !cmd.Flags().Changed("callers") {
					callers = true
				}
				if !cmd.Flags().Changed("routes") {
					routes = callers
				}
				if routes && !callers {
					return errors.New("--routes requires --callers in brief output")
				}
			case "markdown":
				if cmd.Flags().Changed("finding") || cmd.Flags().Changed("offset") {
					return errors.New("--finding and --offset require --format brief")
				}
				if !cmd.Flags().Changed("limit") {
					limit = 10
				}
				if limit < 1 || limit > 20 {
					return errors.New("markdown requires --limit 1..20")
				}
				if !cmd.Flags().Changed("callers") {
					callers = true
				}
				if !cmd.Flags().Changed("routes") {
					routes = callers
				}
				if routes && !callers {
					return errors.New("--routes requires --callers in markdown output")
				}
			case "table", "json":
				if cmd.Flags().Changed("finding") || cmd.Flags().Changed("limit") || cmd.Flags().Changed("offset") {
					return errors.New("--finding, --limit and --offset require --format brief")
				}
			default:
				return errors.New("--format must be table, json, brief or markdown")
			}
			dir := "."
			if len(args) > 0 {
				dir = args[0]
			}
			if cmd.Flags().Changed("base") && strings.TrimSpace(base) == "" {
				return errors.New("--base requires a local Git revision")
			}
			if cmd.Flags().Changed("head") && strings.TrimSpace(head) == "" {
				return errors.New("--head requires a local Git revision")
			}
			if head != "" && !cmd.Flags().Changed("base") {
				base = head + "^1"
			}
			report, err := localreview.Review(cmd.Context(), dir, localreview.Options{
				Base:    base,
				Head:    head,
				Callers: callers,
				Routes:  routes,
				Freeze:  freeze,
				Server:  serverCfg,
			})
			if err != nil {
				return err
			}
			switch format {
			case "brief":
				brief, err := report.Brief(localreview.BriefPage{Limit: limit, Offset: offset, ID: findingID, ExpectedReview: expectedReview}, failWire)
				if err != nil {
					return err
				}
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(brief); err != nil {
					return err
				}
			case "markdown":
				brief, err := report.Brief(localreview.BriefPage{Limit: limit}, failWire)
				if err != nil {
					return err
				}
				if _, err := io.WriteString(cmd.OutOrStdout(), brief.Markdown()); err != nil {
					return err
				}
			case "json":
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(report); err != nil {
					return err
				}
			default:
				printReport(cmd.OutOrStdout(), report)
			}
			return report.GateError(failWire)
		},
	}
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Compare a local Git revision instead of the tracked working tree, without checking it out")
	cmd.Flags().BoolVar(&freeze, "freeze", false, "Enforce a compatibility freeze. Also block Go JSON findings, missing HTTP registrations, removed or newly optional Go response keys, literal JSON type changes and incomplete checks (includes --fail-on-wire, --routes and --callers)")
	cmd.Flags().BoolVar(&failWire, "fail-on-wire", false, "Fail on Go JSON field advisories or incomplete Go JSON comparison")
	cmd.Flags().BoolVar(&callers, "callers", false, "Scan base callers of breaking operations and link Go JSON decodes to HTTP calls")
	cmd.Flags().BoolVar(&routes, "routes", false, "Also check for missing HTTP registrations, removed or newly optional Go response keys and literal JSON type changes in tracked source (advisory, includes --callers)")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table|json|brief|markdown). Brief and markdown include callers and routes")
	cmd.Flags().StringVar(&expectedReview, "expected-review", "", "Reject a changed brief when paging with the previous review_id")
	cmd.Flags().StringVar(&findingID, "finding", "", "Show one brief finding by ID and page through evidence or partial hints")
	cmd.Flags().IntVar(&limit, "limit", 5, "Findings per brief or markdown report (default 10 for markdown), or items per finding with --finding (1..20)")
	cmd.Flags().IntVar(&offset, "offset", 0, "Skip ranked findings, or items within --finding")
	addOptionalServerFlags(cmd, &serverURL, &apiKey, &environment)
	return cmd
}
