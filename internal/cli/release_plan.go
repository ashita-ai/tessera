package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/domain"
)

type releasePlan struct {
	Scope        string        `json:"scope"`
	PolicySHA256 string        `json:"policy_sha256"`
	Service      string        `json:"service_id"`
	Environment  string        `json:"environment"`
	Status       string        `json:"status"`
	Reports      int           `json:"reports"`
	Required     int           `json:"required_cases"`
	Matched      int           `json:"matched_cases"`
	Missing      int           `json:"missing_cases"`
	Duplicate    int           `json:"duplicate_cases"`
	Cases        []plannedCase `json:"cases"`
	Next         int           `json:"next_offset,omitempty"`
}

type plannedCase struct {
	Report   int    `json:"report"`
	Consumer string `json:"consumer_id"`
	Class    string `json:"class"`
	Name     string `json:"name"`
	Status   string `json:"status"`
}

func releasePlanCmd(format *string) *cobra.Command {
	var pins buildPins
	var producer, digest string
	var reports []string
	var offset, limit int
	cmd := &cobra.Command{
		Use: "plan POLICY", Short: "List required JUnit cases or find missing cases in local consumer reports", Args: cobra.ExactArgs(1),
		Long: "Expand the test cases in a deployment policy using the planned revisions and outputs. With --report, show only missing or duplicate cases. This offline diagnostic cannot authorize deployment.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if offset < 0 || limit < 1 || limit > 50 {
				return fmt.Errorf("use --offset >= 0 and --limit between 1 and 50")
			}
			if cmd.Flags().Changed("commit") && !domain.FullGitCommit(producer) {
				return fmt.Errorf("use a full lowercase producer Git hash with --commit")
			}
			p, sha, err := readDeploymentPolicy(args[0])
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("policy-sha256") && digest != sha {
				return &commandError{Code: "POLICY_CHANGED", Message: "Deployment policy bytes differ from the approved digest"}
			}
			if len(p.Checks) == 0 {
				return fmt.Errorf("deployment policy has no JUnit checks to plan")
			}
			pins.checks = p.Checks
			plan, err := planCases(pins, producer, reports, offset, limit)
			if err != nil {
				return err
			}
			plan.PolicySHA256, plan.Service, plan.Environment = sha, p.Service, p.Environment
			plan.Scope = "Offline JUnit comparison only. Signatures, approvals, live inventory and release conditions are unchecked."
			if *format == "json" {
				if err := writeJSON(cmd.OutOrStdout(), plan); err != nil {
					return err
				}
			} else {
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "%s in %q · %s · %d required cases across %d reports\n", p.Service, p.Environment, plan.Status, plan.Required, plan.Reports)
				if len(reports) > 0 {
					fmt.Fprintf(out, "%d matched · %d missing · %d duplicated\n", plan.Matched, plan.Missing, plan.Duplicate)
				}
				for _, row := range plan.Cases {
					fmt.Fprintf(out, "  Report %d  %s  %s  %q\n", row.Report, row.Consumer, row.Status, row.Class+"#"+row.Name)
				}
				if plan.Next > 0 {
					fmt.Fprintf(out, "Next page  --offset %d\n", plan.Next)
				}
				fmt.Fprintln(out, plan.Scope)
			}
			if plan.Status == "incomplete" {
				return &commandError{Code: "JUNIT_INCOMPLETE", Message: "Required JUnit cases are missing or repeated"}
			}
			return nil
		},
	}
	pins.flags(cmd)
	cmd.Flags().StringVar(&producer, "commit", "", "Planned producer commit for {producer}")
	cmd.Flags().StringVar(&digest, "policy-sha256", "", "Check the independently reviewed policy digest")
	cmd.Flags().StringArrayVar(&reports, "report", nil, "Compare local JUnit XML in policy order (one per check)")
	cmd.Flags().IntVar(&offset, "offset", 0, "Skip this many cases in the result")
	cmd.Flags().IntVar(&limit, "limit", 8, "Show up to this many cases (1–50)")
	return cmd
}

func planCases(pins buildPins, producer string, reports []string, offset, limit int) (*releasePlan, error) {
	// Each policy check has its own selector scope, even before any files exist.
	slots := reports
	if len(slots) == 0 {
		slots = make([]string, len(pins.checks))
	}
	checks, tests, err := pins.expandChecks(nil, slots, nil, nil, producer)
	if err != nil {
		return nil, err
	}
	plan := &releasePlan{Status: "planned", Reports: len(checks), Cases: []plannedCase{}}
	if len(reports) > 0 {
		plan.Status = "reports_match"
	}
	visible := 0
	for i, check := range checks {
		want := wantedJUnit(tests[i])
		if len(reports) > 0 {
			f, err := os.Open(reports[i])
			if err != nil {
				return nil, fmt.Errorf("cannot open report %d", i+1)
			}
			err = countJUnit(f, want)
			f.Close()
			if err != nil {
				return nil, fmt.Errorf("report %d: %w", i+1, err)
			}
		}
		plan.Required += len(want)
		for _, tc := range tests[i] {
			status := "required"
			if len(reports) > 0 {
				switch want[tc] {
				case 1:
					plan.Matched++
					continue
				case 0:
					plan.Missing++
					status = "missing"
				default:
					plan.Duplicate++
					status = "duplicate"
				}
				plan.Status = "incomplete"
			}
			visible++
			if visible <= offset {
				continue
			}
			if len(plan.Cases) == limit {
				plan.Next = offset + limit
				continue
			}
			plan.Cases = append(plan.Cases, plannedCase{Report: i + 1, Consumer: check.ConsumerID, Class: tc.class, Name: tc.name, Status: status})
		}
	}
	return plan, nil
}
