package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/localreview"
)

func newReleaseCmd() *cobra.Command {
	root := &cobra.Command{Use: "release", Short: "Inspect recorded publication decisions and check deployment requirements"}
	var server, key, receipt, contract, review, format string
	var proposed bool
	root.PersistentFlags().StringVarP(&format, "format", "f", "table", "Output format (table|json)")
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error { return validateFormat(format) }
	show := &cobra.Command{
		Use: "show", Short: "Fetch a historical receipt by contract, ChangeSet or receipt ID", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if proposed && review == "" {
				return fmt.Errorf("--proposed requires --changeset")
			}
			var path string
			switch {
			case receipt != "":
				path = "/api/v1/releases/" + url.PathEscape(receipt)
			case contract != "":
				path = "/api/v1/contracts/" + url.PathEscape(contract) + "/release"
			case review != "":
				path = "/api/v1/changesets/" + url.PathEscape(review) + "/release"
				if proposed {
					path += "?phase=proposed"
				}
			default:
				return fmt.Errorf("specify one of --contract, --changeset or --receipt")
			}
			var raw json.RawMessage
			if err := serverJSON(cmd.Context(), http.MethodGet, server, key, path, nil, &raw); err != nil {
				return err
			}
			r, err := coordinator.DecodeReceipt(raw)
			if err != nil {
				return err
			}
			d := r.Document
			if (receipt != "" && r.ID != receipt) || (review != "" && (d.ChangeSetID != review || proposed != (d.Phase == "proposed"))) ||
				(contract != "" && (d.Phase != "published" || !slices.ContainsFunc(d.Interfaces, func(i coordinator.ReleaseInterface) bool { return i.ContractID == contract }))) {
				return fmt.Errorf("server returned a different release")
			}
			if format == "json" {
				return writeJSON(cmd.OutOrStdout(), r)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "[%s · %s] %s · %s\nReceipt %s\nSHA256  %s\n", d.Phase, d.Decision, d.Service, d.Environment, r.ID, r.SHA256)
			for _, i := range d.Interfaces {
				fmt.Fprintf(out, "  %s %s → %s  %s\n", i.Name, baselineLabel(i.BaselineVersion), i.Version, i.ContractID)
				if i.BaselineContractID != "" {
					fmt.Fprintf(out, "    Reviewed from contract %s\n", i.BaselineContractID)
				}
			}
			for _, o := range d.Obligations {
				status := "unanswered"
				if o.Response != "" {
					status = string(o.Response)
				}
				fmt.Fprintf(out, "  %s  %s  team %s  %d conditions\n", o.Consumer, status, o.OwnerTeamID, len(o.Requirements))
				for _, proof := range o.Attestations {
					fmt.Fprintf(out, "    Signed check · %s\n    Report SHA256  %s\n", proof.Statement.VerificationKey, proof.Statement.ReportSHA256)
					for _, pin := range proof.Statement.ProducerArtifacts {
						fmt.Fprintf(out, "    Tested producer artifact  %s\n", pin)
					}
					for _, sha := range proof.Statement.ConsumerCommits {
						fmt.Fprintf(out, "    Tested consumer commit  %s\n", sha)
					}
				}
			}
			if d.Phase == "proposed" {
				fmt.Fprintln(out, "Proposal snapshot only. Read the current ChangeSet for responses.")
			}
			if d.Decision == "overridden" {
				fmt.Fprintln(out, "Override recorded. Consult the audit event for the reason.")
			}
			printReleaseEvidence(out, &d.Evidence)
			return nil
		},
	}
	addServerFlags(show, &server, &key)
	show.Flags().StringVar(&contract, "contract", "", "Published contract ID")
	show.Flags().StringVar(&receipt, "receipt", "", "Receipt or audit event ID")
	show.Flags().StringVar(&review, "changeset", "", "ChangeSet ID (defaults to the publication)")
	show.Flags().BoolVar(&proposed, "proposed", false, "Show original proposal evidence")
	show.MarkFlagsMutuallyExclusive("receipt", "contract", "changeset")
	root.AddCommand(show, releasePolicyCmd(&format), releasePlanCmd(&format), newReleaseVerificationCmd(&format, false), newReleaseVerificationCmd(&format, true), newAttestCmd(), newVerifyCheckCmd(&format), newRolloutCmd(&format))
	return root
}

func addDeploymentFlags(cmd *cobra.Command, b *coordinator.DeploymentBaselines) {
	cmd.Flags().StringArrayVar(&b.ContractIDs, "from-contract", nil, "Currently deployed contract ID (repeat for each updated interface)")
	cmd.Flags().StringArrayVar(&b.InitialInterfaces, "initial-interface", nil, "Name of an interface expected to have no previous version (repeat for each new interface)")
}

func newReleaseVerificationCmd(format *string, live bool) *cobra.Command {
	var server, key, service, environment, rollout, policyFile, policyDigest string
	var policy coordinator.ReleasePolicy
	var file, head, archive string
	var callers callerPolicy
	var agreements []string
	var trustedKeys, reports, required, perBuild, specs []string
	var pins buildPins
	cmd := &cobra.Command{Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if live && cmd.Flags().Changed("max-breaking-trace-age") {
				if callers.traceAge <= 0 {
					return fmt.Errorf("--max-breaking-trace-age must be positive")
				}
				callers.traces = true
			}
			if live && (cmd.Flags().Changed("policy") || cmd.Flags().Changed("policy-sha256")) {
				if policyFile == "" || !validDigest(policyDigest) {
					return fmt.Errorf("provide --policy FILE and the independently reviewed --policy-sha256")
				}
				rules, digest, err := readDeploymentPolicy(policyFile)
				if err != nil {
					return err
				}
				if policyDigest != digest {
					return &commandError{Code: "POLICY_CHANGED", Message: "Deployment policy bytes differ from the approved digest"}
				}
				if (service != "" && service != rules.Service) || (environment != "" && environment != rules.Environment) {
					return fmt.Errorf("service or environment conflicts with the deployment policy")
				}
				service, environment = rules.Service, rules.Environment
				if err := rules.enforce(&policy, &callers, specs, head); err != nil {
					return err
				}
				agreements = append(agreements, rules.Agreements...)
				pins.checks = rules.Checks
			}
			if cmd.Flags().Changed("rollout-sha256") && strings.TrimSpace(rollout) == "" {
				return fmt.Errorf("--rollout-sha256 requires the independently retained review digest")
			}
			if !live && (cmd.Flags().Changed("rollout-file") || rollout != "") && (strings.TrimSpace(archive) == "" || rollout == "" || !policy.Deployment.Specified()) {
				return fmt.Errorf("provide --rollout-file, --rollout-sha256 and the deployment baselines together")
			}
			if cmd.Flags().Changed("head") {
				if len(specs) == 0 {
					return fmt.Errorf("--head requires a tracked --spec")
				}
				resolved, err := localreview.ResolveBase(cmd.Context(), ".", head)
				if err != nil {
					return err
				}
				policy.CommitSHA = resolved
			}
			if cmd.Flags().Changed("commit") && strings.TrimSpace(policy.CommitSHA) == "" {
				return fmt.Errorf("--commit cannot be empty")
			}
			var raw json.RawMessage
			if live {
				pins, err := parseAgreements(agreements)
				if err != nil {
					return err
				}
				callers.pins = pins
				if !commandID.MatchString(policy.ContractID) || policy.SHA256 == "" || strings.TrimSpace(service) == "" || strings.TrimSpace(environment) == "" {
					return fmt.Errorf("provide --contract, --sha256, --service and --environment")
				}
				if !policy.Deployment.Specified() {
					return fmt.Errorf("provide --from-contract for each updated interface and --initial-interface for each first publication")
				}
				path := "/api/v1/contracts/" + url.PathEscape(policy.ContractID) + "/release"
				if err := serverJSON(cmd.Context(), http.MethodGet, server, key, path, nil, &raw); err != nil {
					return err
				}
			} else {
				if file == "" || policy.SHA256 == "" || policy.ContractID == "" {
					return fmt.Errorf("provide --file, --sha256 and --contract")
				}
				b, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				raw = b
			}
			r, err := coordinator.DecodeReceipt(raw)
			if err != nil {
				return err
			}
			if r.SHA256 != policy.SHA256 || !slices.ContainsFunc(r.Document.Interfaces, func(v coordinator.ReleaseInterface) bool { return v.ContractID == policy.ContractID }) {
				return &commandError{Code: "RELEASE_REJECTED", Message: "publication does not match the expected receipt and contract"}
			}
			revision := ""
			if cmd.Flags().Changed("head") {
				revision = policy.CommitSHA
			}
			policy.Sources, err = releaseSourceDigests(cmd.Context(), r.Document, specs, revision, len(r.Document.Interfaces) != 1)
			if err != nil {
				return err
			}
			policy.TrustedChecks, err = pins.trustedChecks(trustedKeys, reports, required, perBuild, r.Document.CommitSHA)
			if err != nil {
				return err
			}
			if live && (service != r.Document.ServiceID || environment != r.Document.Environment) {
				return &commandError{Code: "RELEASE_REJECTED", Message: "publication does not match the expected service ID and environment"}
			}
			builds := pins.checked(r.Document.CommitSHA)
			builds.PolicySHA256 = policyDigest
			if live && rollout != "" {
				return checkLiveRollout(cmd, server, key, r, policy, rollout, *format, builds, callers)
			}
			if archive != "" {
				return verifySavedRollout(cmd, archive, r, policy, rollout, *format, builds)
			}
			if err := r.Verify(policy); err != nil {
				return &commandError{Code: "RELEASE_REJECTED", Message: err.Error()}
			}
			if live {
				return checkLiveRelease(cmd, server, key, policy, r, *format, builds, callers)
			}
			if *format == "json" {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"verified": true, "receipt": r.ReceiptRef, "contract_id": policy.ContractID, "decision": r.Document.Decision, "require_build_review": policy.RequireBuildReview, "deployment_baselines_checked": policy.Deployment.Specified(), "checked_consumer_commits": builds.Consumers, "checked_serving_commits": builds.Serving, "checked_producer_artifacts": builds.Artifacts, "checked_interfaces": slices.Sorted(maps.Keys(policy.Sources))})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Verified %s publication for %s against receipt %s.\n", r.Document.Decision, policy.ContractID, r.ID)
			printCheckedInputs(cmd, policy, builds)
			return nil
		},
	}

	if live {
		cmd.Use = "gate"
		cmd.Flags().StringVar(&policyFile, "policy", "", "Version 1 JSON deployment policy from an independent reviewer")
		cmd.Flags().StringVar(&policyDigest, "policy-sha256", "", "Independently pinned deployment policy SHA-256")
		cmd.Flags().StringArrayVar(&agreements, "require-agreement", nil, "Require standing terms from dependency inspect as DECLARATION_ID=SHA256, including unchanged operations (repeatable)")
		cmd.Flags().DurationVar(&callers.traceAge, "max-breaking-trace-age", 0, traceAgeHelp)
		cmd.Flags().BoolVar(&callers.traces, "require-breaking-traces", false, breakingTraceHelp)
		cmd.Flags().BoolVar(&callers.breaking, "require-breaking-callers", false, "Require specific active callers for every breaking operation and hold on unscoped breaks")
		cmd.Flags().BoolVar(&callers.conditions, "require-caller-conditions", false, "Require at least one specific active caller link and an applicable release condition on each such link")
		cmd.Flags().BoolVar(&callers.freeze, "freeze-callers", false, "Hold for new links on changed operations, more unconfirmed server spans or unavailable comparisons")
		cmd.Short = "Verify a pinned receipt and recheck the entire publication on the server"
		addServerFlags(cmd, &server, &key)
		cmd.Flags().StringVar(&service, "service", "", "Exact producer service ID (required)")
		cmd.Flags().StringVar(&environment, "environment", "", "Expected environment (required)")
	} else {
		cmd.Use = "verify"
		cmd.Short = "Check a saved JSON publication offline against a pinned digest and contract ID"
		cmd.Flags().StringVar(&file, "file", "", "Original JSON from tessera release show -f json")
		cmd.Flags().StringVar(&archive, "rollout-file", "", "Historical JSON from release rollout show --at-event")
	}
	cmd.Flags().StringVar(&rollout, "rollout-sha256", "", "Verify the direct rollout and its decisions against this independently retained review digest")
	cmd.Flags().StringVar(&policy.SHA256, "sha256", "", "Independently saved receipt checksum (required)")
	cmd.Flags().StringVar(&policy.ContractID, "contract", "", "Expected published contract ID (required)")
	addDeploymentFlags(cmd, &policy.Deployment)
	cmd.Flags().StringVar(&policy.CommitSHA, "commit", "", "Expected producer commit")
	cmd.Flags().StringVar(&head, "head", "", "Verify the commit and read --spec and protobuf imports from that Git revision")
	cmd.MarkFlagsMutuallyExclusive("head", "commit")
	cmd.Flags().StringArrayVar(&specs, "spec", nil, "Check exact submitted bytes. Use FILE for one interface or repeat NAME=FILE for every member of a multi-interface publication")
	cmd.Flags().StringArrayVar(&policy.Consumers, "consumer", nil, "Require this consumer service ID to have approved the publication (repeatable)")
	cmd.Flags().BoolVar(&policy.RequireBuildReview, "require-build-review", false, "Require --head or a full --commit and an independent authenticated consumer condition approved on each submitted interface")
	cmd.Flags().BoolVar(&policy.RequireBaseline, "require-baseline", false, "Require readable prior versions for every published interface")
	cmd.Flags().BoolVar(&policy.RequireAuthenticated, "require-authenticated", false, "Require recorded credentials for publication and approvals")
	cmd.Flags().BoolVar(&policy.RequireProducerConfirmation, "require-producer-confirmation", false, "Require authenticated consumer consent and a separate publication by the producer team")
	cmd.Flags().StringArrayVar(&trustedKeys, "trusted-key", nil, "Require a signed check by CONSUMER_ID=PUBLIC_KEY_FILE (repeatable)")
	pins.flags(cmd)
	cmd.Flags().StringArrayVar(&reports, "report", nil, "Check local report bytes against each --trusted-key in order")
	cmd.Flags().StringArrayVar(&perBuild, "junit-per-commit", nil, junitBuildHelp)
	cmd.Flags().StringArrayVar(&required, "junit-test", nil, junitHelp)
	return cmd
}

func printCheckedInputs(cmd *cobra.Command, policy coordinator.ReleasePolicy, builds checkedBuilds) {
	if policy.RequireBuildReview {
		fmt.Fprintf(cmd.OutOrStdout(), "  Verified consumer review of producer commit  %s\n", policy.CommitSHA)
	}
	for _, name := range slices.Sorted(maps.Keys(policy.Sources)) {
		fmt.Fprintf(cmd.OutOrStdout(), "  Verified source  %s  %s\n", name, policy.Sources[name])
	}
	printCheckedCommits(cmd, builds)
}

func printCheckedCommits(cmd *cobra.Command, builds checkedBuilds) {
	if builds.PolicySHA256 != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "  Deployment policy SHA-256  %s\n", builds.PolicySHA256)
	}
	for _, pin := range builds.Artifacts {
		fmt.Fprintf(cmd.OutOrStdout(), "  Verified producer artifact  %s\n", pin)
	}
	for _, pin := range builds.Serving {
		fmt.Fprintf(cmd.OutOrStdout(), "  Checked JUnit cases for serving commit  %s\n", pin)
	}
	for _, pin := range builds.Consumers {
		fmt.Fprintf(cmd.OutOrStdout(), "  Verified consumer commit  %s\n", pin)
	}
}

func checkLiveRelease(cmd *cobra.Command, server, key string, policy coordinator.ReleasePolicy, r *coordinator.ReleaseReceipt, format string, builds checkedBuilds, callers callerPolicy) error {
	id := policy.ContractID
	path := "/api/v1/contracts/" + url.PathEscape(id) + "/release-status" + callers.pins.query()
	var s coordinator.ReleaseStatus
	if err := serverJSON(cmd.Context(), http.MethodGet, server, key, path, nil, &s); err != nil {
		return err
	}
	d := r.Document
	if s.Receipt != r.ReceiptRef || s.ContractID != id || s.ServiceID != d.ServiceID || s.Environment != d.Environment || s.Decision != d.Decision || s.Interfaces != len(d.Interfaces) ||
		s.CheckedAt.IsZero() || s.Holds == nil || s.Current != (len(s.Holds) == 0) || s.Current && !s.Reassessed {
		return &commandError{Code: "RELEASE_STATUS_INVALID", Message: "server did not return a consistent status for the pinned publication"}
	}
	if s.Current {
		if err := callers.pins.check(s.AgreementDigests); err != nil {
			return err
		}
		if err := callers.check(s.CallerChanges); err != nil {
			return err
		}
	}
	out := cmd.OutOrStdout()
	if format == "json" {
		result := struct {
			coordinator.ReleaseStatus
			RequireBuildReview bool   `json:"require_build_review,omitempty"`
			MaxTraceAge        string `json:"max_breaking_trace_age,omitempty"`
			RequireTraces      bool   `json:"require_breaking_traces,omitempty"`
			RequireBreaking    bool   `json:"require_breaking_callers,omitempty"`
			RequireConditions  bool   `json:"require_caller_conditions,omitempty"`
			CallerFreeze       bool   `json:"freeze_callers,omitempty"`
			BaselinesChecked   bool   `json:"deployment_baselines_checked"`
			checkedBuilds
			CheckedInterfaces []string `json:"checked_interfaces"`
		}{s, policy.RequireBuildReview, callers.ageLabel(), callers.traces, callers.breaking, callers.conditions, callers.freeze, true, builds, slices.Sorted(maps.Keys(policy.Sources))}
		if err := writeJSON(out, result); err != nil {
			return err
		}
	} else {
		verdict := "Hold"
		if s.Current {
			verdict = "Current"
		}
		fmt.Fprintf(out, "%s · %s in %s · %d interface(s) · %s\n", verdict, d.Service, d.Environment, s.Interfaces, s.CheckedAt.Format(time.RFC3339Nano))
		printCheckedInputs(cmd, policy, builds)
		callers.printChanges(out, s.CallerChanges)
		if s.Current {
			callers.pins.print(out)
		}
		for _, h := range s.Holds {
			if h.Code == "rollout_required" {
				fmt.Fprintln(out, "  rollout_required  Inspect release rollout show and verify the latest review with --rollout-sha256.")
				continue
			}
			fmt.Fprintf(out, "  %s", h.Code)
			for _, item := range [][2]string{{"interface", h.InterfaceID}, {"active contract", h.ActiveContractID}, {"consumer", h.ConsumerID}, {"operation", h.Operation}, {"field", h.Field}, {"condition", h.ConditionID}, {"source", h.Source}, {"site", h.CallSite}} {
				if item[1] != "" {
					fmt.Fprintf(out, "  %s %s", item[0], item[1])
				}
			}
			fmt.Fprintln(out)
		}
		if !s.Current {
			fmt.Fprintln(out, "Review the active contracts and current consumer requirements before deployment.")
		}
	}
	if !s.Current {
		return ErrReviewRequired
	}
	return nil
}

func printReleaseEvidence(out io.Writer, e *coordinator.ReleaseEvidence) {
	fmt.Fprintf(out, "Evidence from %d dependencies · %d outside scope · %d retired · %d unmatched server operations\n", e.Dependencies, e.OutsideScope, e.Retired, e.UnmatchedObservations)
	if e.UnknownCallers {
		fmt.Fprintln(out, "Caller coverage is unknown.")
	}
	if !e.HasObservedTraffic {
		fmt.Fprintln(out, "No observed traffic recorded.")
	}
	for _, r := range e.Rows {
		fmt.Fprintf(out, "  %s  %s  %s  %s  %s", r.Source, r.Consumer, r.InterfaceName, r.Operation, r.Disposition)
		if r.ObservedCalls > 0 {
			fmt.Fprintf(out, "  %d calls", r.ObservedCalls)
		}
		if r.LinkedServerSpans > 0 {
			fmt.Fprintf(out, "  %d linked server spans", r.LinkedServerSpans)
			if r.LastLinkedAt != nil {
				fmt.Fprintf(out, "  latest %s", r.LastLinkedAt.Format(time.RFC3339Nano))
			}
		}
		if r.UnconfirmedServerSpans > 0 {
			fmt.Fprintf(out, "  %d server spans without a confirmed caller", r.UnconfirmedServerSpans)
		}
		if r.CallSite != "" {
			fmt.Fprintf(out, "  %s", r.CallSite)
		}
		if len(r.ExcludedFields) > 0 {
			fmt.Fprintf(out, "  excluded %s", strings.Join(r.ExcludedFields, ", "))
		}
		fmt.Fprintln(out)
	}
}
