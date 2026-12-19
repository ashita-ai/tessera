package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func newRepairCmd() *cobra.Command {
	var dir, base, head, format, since string
	var snapshot bool
	var req localreview.RepairRequest
	cmd := &cobra.Command{
		Use: "repair", Short: "Prioritize fixes and compare remaining findings after editing",
		Long: "Review tracked changes. Show a short read-only plan with rollout advice, possible readers and suggested tests. A failing repository gate still exits nonzero. Save JSON with --snapshot to compare the next attempt against the same base.",
		Example: `  tessera repair -f text
  tessera repair --freeze --snapshot > before.json
  tessera repair --freeze --since before.json -f text`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f := cmd.Flags()
			if format != "text" && format != "json" {
				return errors.New("--format must be json or text")
			}
			if format == "text" && snapshot {
				return errors.New("--snapshot requires JSON output")
			}
			if req.Limit < 1 || req.Limit > 10 {
				return errors.New("--limit must be between 1 and 10")
			}
			for _, flag := range []string{"expected-base", "expected-review", "finding", "since"} {
				if f.Changed(flag) && f.Lookup(flag).Value.String() == "" {
					return fmt.Errorf("--%s requires a value", flag)
				}
			}
			var previous *localreview.RepairSnapshot
			if since != "" {
				var err error
				previous, err = readRepairSnapshot(since)
				if err != nil {
					return err
				}
			}
			project, err := localreview.NewProject(cmd.Context(), dir, base, head, f.Changed("base"), f.Changed("head"))
			if err != nil {
				return err
			}
			plan, err := project.Plan(cmd.Context(), req, previous)
			if err != nil {
				return err
			}
			if snapshot && plan.Snapshot == nil {
				return errors.New("too many findings to snapshot. Narrow the Git comparison")
			}
			if !snapshot {
				plan.Snapshot = nil
			}
			w := cmd.OutOrStdout()
			if format == "text" {
				err = writeRepairText(w, plan)
			} else {
				err = json.NewEncoder(w).Encode(plan)
			}
			if err != nil {
				return err
			}
			if plan.Gate == "fail" {
				if plan.GateReason != "" {
					return fmt.Errorf("%w: %s", ErrBreaking, plan.GateReason)
				}
				return ErrBreaking
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&dir, "local", ".", "Project directory")
	f.StringVar(&base, "base", "HEAD", "Git baseline (defaults to first parent with --head)")
	f.StringVar(&head, "head", "", "Review a local commit instead of tracked working files")
	f.StringVar(&req.ExpectedBase, "expected-base", "", "Require this full baseline SHA")
	f.StringVar(&req.ExpectedReview, "expected-review", "", "Require this review ID")
	f.StringVar(&req.FindingID, "finding", "", "Show one current finding by ID")
	f.BoolVar(&req.Tests, "tests", false, "Find tracked HTTP tests and possible base enum decoders without running them")
	f.BoolVar(&req.Freeze, "freeze", false, "Apply the compatibility freeze gate")
	f.IntVar(&req.Limit, "limit", 3, "Maximum tasks to show (1..10)")
	f.StringVarP(&format, "format", "f", "json", "Output format (json or text)")
	f.BoolVar(&snapshot, "snapshot", false, "Include a checkpoint covering every finding")
	f.StringVar(&since, "since", "", "Compare with a prior repair --snapshot JSON file")
	return cmd
}

func readRepairSnapshot(path string) (*localreview.RepairSnapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open the previous repair report")
	}
	defer f.Close()
	const maxSize = 4 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	var envelope struct {
		Snapshot *localreview.RepairSnapshot `json:"snapshot"`
	}
	if err != nil || len(data) > maxSize || json.Unmarshal(data, &envelope) != nil || envelope.Snapshot == nil {
		return nil, errors.New("expected JSON from tessera repair --snapshot (maximum 4 MiB)")
	}
	return envelope.Snapshot, nil
}

func writeRepairText(w io.Writer, p localreview.RepairReport) error {
	head := p.Head
	if head == "" {
		head = "working tree"
	}
	fmt.Fprintf(w, "%s  ·  gate %s  ·  %d findings\n%s → %s\n", p.Status, p.Gate, p.Total, p.Base, head)
	if p.GateReason != "" {
		fmt.Fprintln(w, p.GateReason)
	}
	if d := p.Delta; d != nil {
		fmt.Fprintf(w, "Resolved %d  ·  Remaining %d  ·  Introduced %d  ·  Unverified %d\n", d.Resolved, d.Remaining, d.Introduced, d.Unverified)
	}
	for _, task := range p.Tasks {
		fmt.Fprintf(w, "\n%s  %s  %s\n%s\n", task.Rule, task.ID, task.State, task.Summary)
		if op := task.OperationKey(); op != "" {
			fmt.Fprintln(w, "  Operation ", op)
		}
		for _, op := range task.Examples {
			fmt.Fprintln(w, "  Example operation ", op)
		}
		if task.Path != "" {
			fmt.Fprintln(w, "  Source ", task.Path)
		}
		if task.Related > 0 {
			fmt.Fprintf(w, "  Same sibling file blocks %d other contracts in this revision.\n", task.Related)
		}
		if task.Reader != nil {
			fmt.Fprintln(w, "  Possible read ", task.Consumer, task.Reader.Location)
		} else if task.Caller != "" {
			fmt.Fprintln(w, "  Caller ", task.Consumer, task.Caller)
		}
		if task.Order != "" {
			fmt.Fprintln(w, "  Rollout ", task.Order)
		}
		fmt.Fprintln(w, "  Check ", task.Test)
		for _, d := range task.Decoders {
			fmt.Fprintf(w, "  Possible base decoder  %s:%d  %s.%s at line %d uses %s at line %d\n", d.File, d.ModelLine, d.Model, d.Field, d.FieldLine, d.Enum, d.EnumLine)
		}
		if task.MoreDecoders > 0 {
			fmt.Fprintf(w, "  %d other base decoder candidates.\n", task.MoreDecoders)
		}
		for _, c := range task.Candidates {
			fmt.Fprintf(w, "  Possible test  %s:%d  (%s)", c.File, c.Line, c.Basis)
			if c.Role != "" {
				fmt.Fprint(w, "  ", c.Role)
			}
			if c.AssertedStatus != 0 {
				fmt.Fprintf(w, "  expects HTTP %d", c.AssertedStatus)
			}
			if c.AssertionLine != 0 {
				fmt.Fprintf(w, "  assertion mentions changed value at line %d", c.AssertionLine)
			}
			if len(c.Args) > 0 {
				fmt.Fprintf(w, "  cwd %q  argv %q", c.Dir, c.Args)
			}
			fmt.Fprintln(w)
			if f := c.Fixture; f != nil {
				fmt.Fprintf(w, "    Fixture  %s:%d  base path at line %d\n", f.File, f.ClientLine, f.PrefixLine)
			}
		}
	}
	if d := p.Decoders; d != nil {
		fmt.Fprintf(w, "Base files screened %d, skipped %d. %s\n", d.Screened, d.Skipped, d.Scope)
	}
	if s := p.Search; s != nil {
		fmt.Fprintf(w, "Test files scanned %d, skipped %d. %s\n", s.Scanned, s.Skipped, s.Scope)
		if s.Fixtures+s.SkippedFixtures > 0 {
			fmt.Fprintf(w, "Pytest fixture files scanned %d, skipped %d.\n", s.Fixtures, s.SkippedFixtures)
		}
	}
	if p.Next != "" {
		fmt.Fprintln(w, p.Next)
	}
	_, err := fmt.Fprintln(w, p.Scope)
	return err
}
