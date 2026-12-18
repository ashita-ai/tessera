package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/usage"
)

// Open only on the first tool call. Keep failures out of the JSON-RPC stream
// and avoid repeatedly waiting for a locked file on every tool invocation.
func usageObserver(cmd *cobra.Command, enabled bool) (usage.Observer, func()) {
	if !enabled {
		return nil, func() {}
	}
	var store *usage.Store
	stopped := false
	observe := func(call usage.Call) string {
		if stopped {
			return ""
		}
		var err error
		var id string
		if store == nil {
			store, err = usage.Open(cmd.Context(), true)
		}
		if err == nil {
			id, err = store.Record(cmd.Context(), call)
		}
		if err != nil {
			stopped = true
			fmt.Fprintln(cmd.ErrOrStderr(), "Tessera could not record local usage. Recording disabled for this session. Check tessera usage and the permissions on the tessera-usage directory.")
		}
		return id
	}
	return observe, func() {
		if store != nil {
			store.Close()
		}
	}
}

func openRecorded(cmd *cobra.Command) (*usage.Store, error) {
	store, err := usage.Open(cmd.Context(), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return store, err
}

func newUsageCmd() *cobra.Command {
	var format string
	var days, recent int
	cmd := &cobra.Command{
		Use: "usage", Args: cobra.NoArgs,
		Short: "Show local MCP measurements and explicit ratings",
		Long:  "Show recorded stdio calls on this device. Opt in with tessera mcp --record-usage. Client names are self-reported. Returned results can still be wrong. Only explicit ratings contribute to feedback.",
		Example: `  tessera usage --days 7 --recent 5
  tessera usage rate CALL_ID missed
  tessera usage --format json
  tessera usage --format html > usage.html`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if format == "html" && recent != 0 {
				return errors.New("the HTML report is aggregate only. Use table or json with --recent")
			}
			store, err := openRecorded(cmd)
			if err != nil {
				return err
			}
			if store != nil {
				defer store.Close()
			}
			report, err := store.Report(cmd.Context(), days, recent)
			if err != nil {
				return err
			}
			switch format {
			case "html":
				return writeUsageHTML(cmd.OutOrStdout(), report)
			case "json":
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			case "table":
				return printUsage(cmd.OutOrStdout(), report)
			default:
				return errors.New("expected --format table, json or html")
			}
		},
	}
	cmd.Flags().IntVar(&days, "days", 7, "UTC days including today (1–30)")
	cmd.Flags().IntVar(&recent, "recent", 0, "Include the latest calls and their rating IDs (0–100)")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json or aggregate html)")
	rate := &cobra.Command{
		Use: "rate CALL_ID useful|incorrect|missed|unclear|clear", Args: cobra.ExactArgs(2),
		Short: "Set, replace or clear one local rating by call ID",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openRecorded(cmd)
			if err != nil {
				return err
			}
			if store == nil {
				return usage.ErrUnknown
			}
			defer store.Close()
			return store.Rate(cmd.Context(), args[0], args[1])
		},
	}
	var confirm bool
	clear := &cobra.Command{
		Use: "clear --yes", Args: cobra.NoArgs,
		Short: "Delete all recorded calls and ratings for this local user",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm {
				return errors.New("use --yes to delete all local usage and ratings")
			}
			store, err := openRecorded(cmd)
			if err != nil || store == nil {
				return err
			}
			defer store.Close()
			return store.Clear(cmd.Context())
		},
	}
	clear.Flags().BoolVar(&confirm, "yes", false, "Confirm deletion")
	cmd.AddCommand(rate, clear)
	return cmd
}

func counts(m map[string]int) string {
	if len(m) == 0 {
		return "—"
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, " ")
}

func printUsage(out io.Writer, r usage.Report) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "Recorded stdio calls from %s through %s UTC (up to %d retained)\n", r.From, r.Through, r.Limit)
	if r.Total.Calls == 0 {
		fmt.Fprintln(w, "No calls recorded in this window. Opt in with tessera mcp --record-usage.")
		return w.Flush()
	}
	fmt.Fprintf(w, "%d calls, %d errors, %d later pages, %d text bytes. %d rated (%s).\n", r.Total.Calls, r.Total.Errors, r.Total.LaterPages, r.Total.TextBytes, r.Total.Rated, counts(r.Total.Ratings))
	fmt.Fprintln(w, "\nTool\tCalls\tP95 ms\tP95 bytes\tOutcomes\tGate\tRatings")
	for _, name := range slices.Sorted(maps.Keys(r.ByTool)) {
		s := r.ByTool[name]
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s\t%s\t%s\n", name, s.Calls, s.P95MS, s.P95Bytes, counts(s.Outcomes), counts(s.Gates), counts(s.Ratings))
	}
	fmt.Fprintln(w, "\nClient (reported)\tCalls\tErrors\tRatings")
	for _, name := range slices.Sorted(maps.Keys(r.ByClient)) {
		s := r.ByClient[name]
		fmt.Fprintf(w, "%s\t%d\t%d\t%s\n", name, s.Calls, s.Errors, counts(s.Ratings))
	}
	if len(r.Recent) > 0 {
		fmt.Fprintln(w, "\nCall ID\tUTC day\tClient\tTool\tOutcome\tBytes\tRating")
		for _, e := range r.Recent {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n", e.ID, e.Day, e.Client, e.Tool, e.Outcome, e.TextBytes, e.Rating)
		}
		fmt.Fprintln(w, "\nRate a call with tessera usage rate CALL_ID useful|incorrect|missed|unclear|clear")
	}
	return w.Flush()
}
