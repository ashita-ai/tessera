package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
)

// ErrMissingBaseline signals a failed comparison policy, distinct from an
// incompatible change. The structured report is already on stdout.
var ErrMissingBaseline = errors.New("active baseline required")

// ErrReviewRequired holds a compatible submission for explicit consent.
var ErrReviewRequired = errors.New("consumer review required")

func newCheckCmd() *cobra.Command {
	var opts submissionOptions
	var expectedContract string
	var expectInitial bool
	var requireBaseline, includeEvidence, requireCallers, requireTraces bool
	var traceAge time.Duration

	cmd := &cobra.Command{
		Use:     "check",
		Short:   "Check proposed specs against active contracts and known consumers without publishing",
		Example: "  tessera check\n  tessera check --service orders-api --spec openapi.yaml --format markdown",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("max-breaking-trace-age") && traceAge <= 0 {
				return errors.New("--max-breaking-trace-age must be positive")
			}
			pin := cmd.Flags().Changed("expected-contract-id")
			if pin && (strings.TrimSpace(expectedContract) != expectedContract || expectedContract == "") {
				return errors.New("provide a nonempty --expected-contract-id or use --expect-initial")
			}
			if (pin || expectInitial) && opts.specFile == "" {
				return errors.New("pin one interface with --spec and --service")
			}
			svc, subs, err := opts.load(cmd)
			if err != nil {
				return err
			}
			if pin || expectInitial {
				subs[0].ExpectedContractID = &expectedContract
			}
			payload := coordinator.PublishInput{Interfaces: subs, IncludeEvidence: includeEvidence, ReviewBuild: opts.reviewBuild}
			if opts.reviewBuild {
				payload.CommitSHA = opts.Head
			}
			var res coordinator.CheckResult
			if err := serverJSON(cmd.Context(), http.MethodPost, opts.serverURL, opts.apiKey, opts.servicePath(svc, "check"), payload, &res); err != nil {
				return err
			}
			if opts.reviewBuild && res.ReviewedCommit != opts.Head {
				return fmt.Errorf("server did not confirm --review-build for the requested commit. Check the server version")
			}
			if includeEvidence && res.Evidence == nil {
				return fmt.Errorf("no release evidence returned. Check the server version")
			}
			if pin || expectInitial || opts.format == "brief" || opts.Base != "" || opts.Head != "" {
				if err := verifyCheckedInputs(res, subs); err != nil {
					return err
				}
			}
			if opts.Base != "" {
				if err := opts.verifyBaseline(res); err != nil {
					return err
				}
			}
			missing := requireBaseline && enforceBaselines(&res, subs)
			if requireTraces || traceAge > 0 {
				res.RequireBreakingTraces(traceAge)
			}
			if requireCallers {
				res.RequireBreakingCallers()
			}
			switch opts.format {
			case "brief":
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					coordinator.CheckBrief
					inputRevisions
				}{res.Brief(), opts.inputRevisions}); err != nil {
					return err
				}
			case "json":
				if err := writeJSON(cmd.OutOrStdout(), struct {
					coordinator.CheckResult
					inputRevisions
				}{res, opts.inputRevisions}); err != nil {
					return err
				}
			case "markdown":
				printCheckMarkdown(cmd.OutOrStdout(), res)
			default:
				printCheckTable(cmd.OutOrStdout(), res)
			}
			if includeEvidence && opts.format != "json" && opts.format != "brief" {
				printReleaseEvidence(cmd.OutOrStdout(), res.Evidence)
			}
			if missing {
				return ErrMissingBaseline
			}
			if !res.SafeToShip {
				if res.RequiresProposal && !slices.ContainsFunc(res.Changes, func(ch domain.InterfaceChange) bool { return ch.Diff.IsBreaking }) {
					return ErrReviewRequired
				}
				return ErrBreaking
			}
			return nil
		},
	}
	opts.bind(cmd)
	cmd.Flags().StringVar(&expectedContract, "expected-contract-id", "", "Require this active contract ID for --spec")
	cmd.Flags().BoolVar(&expectInitial, "expect-initial", false, "Require that --spec has no active contract yet")
	cmd.Flags().BoolVar(&includeEvidence, "evidence", false, "Show declared, static and observed evidence behind this check")
	cmd.Flags().BoolVar(&requireBaseline, "require-baseline", false, "Fail if any submitted interface lacks an active contract for comparison")
	cmd.Flags().DurationVar(&traceAge, "max-breaking-trace-age", 0, traceAgeHelp)
	cmd.Flags().BoolVar(&requireTraces, "require-breaking-traces", false, breakingTraceHelp)
	cmd.Flags().BoolVar(&requireCallers, "require-breaking-callers", false, "Require specific active callers for every breaking operation and hold on unscoped breaks")
	cmd.Flags().StringVar(&opts.Base, "base", "", "Require all active sources to match this Git commit byte for byte")
	cmd.MarkFlagsMutuallyExclusive("base", "expect-initial")
	cmd.MarkFlagsMutuallyExclusive("expect-initial", "expected-contract-id")
	cmd.MarkFlagsMutuallyExclusive("expect-initial", "require-baseline")
	return cmd
}

// Older servers can ignore new request fields. Require positive confirmation
// of every compared input before presenting a pinned or abbreviated result.
func verifyCheckedInputs(r coordinator.CheckResult, subs []coordinator.InterfaceSubmission) error {
	if _, err := hex.DecodeString(r.CheckToken); err != nil || len(r.CheckToken) != 64 || len(subs) != len(r.CheckedInterfaces) || len(subs) != len(r.Changes) {
		return errors.New("server did not confirm the complete check. Verify the server version and retry")
	}
	for i, sub := range subs {
		got, ch := r.CheckedInterfaces[i], r.Changes[i]
		if got.Name != sub.InterfaceName || got.Protocol != sub.Protocol || got.SourceSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(sub.RawSpec))) ||
			got.ID != ch.InterfaceID || got.Name != ch.InterfaceName || got.Protocol != ch.Protocol || got.BaselineVersion != ch.CurrentVersion ||
			got.Version != ch.ProposedVersion || got.Breaking != ch.Diff.IsBreaking || (got.BaselineContractID == "") != (ch.CurrentVersion == "") {
			return errors.New("server check does not match the submitted interfaces and comparison")
		}
		if sub.ExpectedContractID != nil && *sub.ExpectedContractID != got.BaselineContractID {
			return &commandError{Code: "CHECK_STALE", Message: "The server compared a different baseline. Refresh the active contract and repeat the check."}
		}
	}
	return nil
}

// Verify the response covers the complete request, including on servers
// predating missing_baselines. A truncated result must not pass a CI gate.
func enforceBaselines(result *coordinator.CheckResult, submitted []coordinator.InterfaceSubmission) bool {
	compared := make(map[string]bool, len(result.Changes))
	for _, change := range result.Changes {
		if change.CurrentVersion != "" {
			compared[change.InterfaceName] = true
		}
	}
	for _, name := range result.MissingBaselines {
		delete(compared, name)
	}
	result.MissingBaselines = nil
	for _, sub := range submitted {
		if !compared[sub.InterfaceName] {
			result.MissingBaselines = append(result.MissingBaselines, sub.InterfaceName)
		}
	}
	if len(result.MissingBaselines) == 0 {
		return false
	}
	summary := fmt.Sprintf("Active baseline required for %s. Verify the service, environment and interface. Import the current contract before comparing this edit.", strings.Join(result.MissingBaselines, ", "))
	if !result.SafeToShip && result.Summary != "" {
		summary += " " + result.Summary
	}
	result.Summary = summary
	result.SafeToShip = false
	return true
}

func newPublishCmd() *cobra.Command {
	var opts submissionOptions
	var title, sourceRef, commitSHA, actor, checkToken string
	var force bool
	var forceReason string

	cmd := &cobra.Command{
		Use:     "publish",
		Short:   "Publish compatible updates or open a ChangeSet for review",
		Example: "  tessera publish --manifest tessera.yaml\n  tessera publish --service orders-api --spec openapi.yaml --format json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("check-token") {
				if _, err := hex.DecodeString(checkToken); err != nil || len(checkToken) != 64 {
					return fmt.Errorf("--check-token requires the 64-character check_token from tessera check -f json or -f brief")
				}
				checkToken = strings.ToLower(checkToken)
			}
			if force && strings.TrimSpace(forceReason) == "" {
				return fmt.Errorf("--force requires a non-empty --force-reason for the audit history")
			}
			if !force && forceReason != "" {
				return fmt.Errorf("--force-reason requires --force")
			}
			svc, subs, err := opts.load(cmd)
			if err != nil {
				return err
			}
			if opts.Head != "" {
				commitSHA = opts.Head
			}
			payload := coordinator.PublishInput{
				ReviewBuild: opts.reviewBuild,
				Title:       title,
				SourceRef:   sourceRef,
				CommitSHA:   strings.TrimSpace(commitSHA),
				Actor:       actor,
				Force:       force,
				ForceReason: forceReason,
				Interfaces:  subs,
			}
			if checkToken != "" || opts.reviewBuild {
				// Older servers silently ignore unknown JSON fields. Check for
				// support before sending any state-changing request. The server
				// compares again under the producer lock at publication time.
				var latest coordinator.CheckResult
				if err := serverJSON(cmd.Context(), http.MethodPost, opts.serverURL, opts.apiKey, opts.servicePath(svc, "check"), payload, &latest); err != nil {
					return err
				}
				if latest.CheckToken == "" {
					return fmt.Errorf("server does not support --check-token. Upgrade the server before publishing")
				}
				if opts.reviewBuild && latest.ReviewedCommit != payload.CommitSHA {
					return fmt.Errorf("server did not confirm --review-build for the requested commit. Check the server version before publishing")
				}
				if checkToken != "" && latest.CheckToken != checkToken {
					return &commandError{
						Code:    "CHECK_STALE",
						Message: "The submitted edits, active contract or affected consumers changed. Run tessera check again and review the updated result.",
					}
				}
				payload.CheckToken = latest.CheckToken
			}
			if opts.format == "brief" {
				var brief coordinator.PublicationBrief
				if err := serverJSON(cmd.Context(), http.MethodPost, opts.serverURL, opts.apiKey, opts.servicePath(svc, "publish"), payload, &brief); err != nil {
					return err
				}
				if brief.Action == "" {
					return errors.New("server did not confirm the publication result. Inspect the service before retrying")
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(brief)
			}
			var res coordinator.PublishResult
			if err := serverJSON(cmd.Context(), http.MethodPost, opts.serverURL, opts.apiKey, opts.servicePath(svc, "publish"), payload, &res); err != nil {
				return err
			}
			if opts.format == "json" {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Action:  %s\nSummary: %s\n", res.Action, res.Summary)
			if res.Receipt != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "Receipt %s  SHA256 %s\n", res.Receipt.ID, res.Receipt.SHA256)
			}
			if res.ChangeSet != nil {
				if base := strings.TrimRight(opts.serverURL, "/"); displayableServer.MatchString(base) {
					fmt.Fprintf(cmd.OutOrStdout(), "Review and respond at %s/changesets/%s\n", base, res.ChangeSet.ID)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "In the terminal, run tessera changeset show %s%s\n", hintID(res.ChangeSet.ID, "CHANGESET_ID"), serverHint(cmd))
			}
			return nil
		},
	}
	opts.bind(cmd)
	cmd.Flags().StringVar(&checkToken, "check-token", "", "Require the exact submission and verdict from tessera check -f json or -f brief")
	cmd.Flags().StringVar(&title, "title", "", "ChangeSet title if review is required")
	cmd.Flags().StringVar(&sourceRef, "ref", "", "PR URL or commit SHA")
	cmd.Flags().StringVar(&commitSHA, "commit-sha", "", "Git commit containing the submitted contracts")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor name")
	cmd.Flags().BoolVar(&force, "force", false, "Force publish breaking changes (audit-logged)")
	cmd.Flags().StringVar(&forceReason, "force-reason", "", "Reason for force publish")
	cmd.MarkFlagsMutuallyExclusive("head", "commit-sha")
	cmd.MarkFlagsMutuallyExclusive("check-token", "force")
	return cmd
}

// Check and publish must submit the same interfaces for the same inputs.
type submissionOptions struct {
	inputRevisions
	reviewBuild                                      bool
	baseDigests                                      map[string]string
	serverURL, apiKey, serviceRef, environment       string
	manifestPath, specFile, ifaceName, proto, format string
}

func (o *submissionOptions) bind(cmd *cobra.Command) {
	addServerFlags(cmd, &o.serverURL, &o.apiKey)
	cmd.Flags().BoolVar(&o.reviewBuild, "review-build", false, "Apply existing consumer conditions to the --head implementation across each submitted interface, even with unchanged specs")
	cmd.Flags().StringVar(&o.Head, "head", "", "Read --spec or an explicit --manifest and its specs, including protobuf imports, from this Git commit")
	cmd.Flags().StringVarP(&o.serviceRef, "service", "s", "", "Service name or ID (required for --spec)")
	cmd.Flags().StringVar(&o.environment, "environment", "", "Service environment (overrides the manifest)")
	o.manifestPath = "tessera.yaml"
	bindPath := func(name, usage string, path *string) {
		cmd.Flags().Func(name, usage, func(value string) error {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("use --%s only once. Put multiple interfaces in one --manifest", name)
			}
			if value == "" {
				return fmt.Errorf("--%s requires a path", name)
			}
			*path = value
			return nil
		})
	}
	bindPath("manifest", "Submit a manifest `file` (defaults to tessera.yaml or tessera.yml without Git flags)", &o.manifestPath)
	bindPath("spec", "Submit one specification `file`", &o.specFile)
	cmd.Flags().StringVar(&o.ifaceName, "interface", "", "Interface name for --spec")
	cmd.Flags().StringVarP(&o.proto, "protocol", "p", "", "Protocol override for --spec (openapi|grpc|graphql)")
	formats := "table|json|brief"
	if cmd.Name() == "check" {
		formats += "|markdown"
	}
	cmd.Flags().StringVarP(&o.format, "format", "f", "table", "Output format ("+formats+")")
	cmd.MarkFlagsMutuallyExclusive("manifest", "spec")
}

func (o *submissionOptions) servicePath(service, operation string) string {
	path := inEnvironment("/api/v1/services/"+url.PathEscape(service)+"/"+operation, o.environment)
	if o.format == "brief" {
		switch operation {
		case "check":
			return addView(path, "compact")
		case "publish":
			return addView(path, "brief")
		}
	}
	return path
}

func (o *submissionOptions) load(cmd *cobra.Command) (string, []coordinator.InterfaceSubmission, error) {
	if cmd.Name() == "check" {
		if o.format != "table" && o.format != "json" && o.format != "markdown" && o.format != "brief" {
			return "", nil, fmt.Errorf("--format must be table, json, brief or markdown")
		}
	} else if o.format != "brief" && o.format != "json" && o.format != "table" {
		return "", nil, errors.New("--format must be table, json or brief")
	}
	if o.reviewBuild && !cmd.Flags().Changed("head") {
		return "", nil, errors.New("--review-build requires --head with a Git revision")
	}
	if err := o.resolveInputs(cmd); err != nil {
		return "", nil, err
	}
	if o.specFile == "" && (cmd.Flags().Changed("spec") || o.ifaceName != "" || o.proto != "") {
		return "", nil, fmt.Errorf("provide --spec <path> and --service <name> to submit a single contract")
	}
	if o.specFile != "" {
		return o.loadSingleSpec(cmd.Context())
	}
	if !cmd.Flags().Changed("manifest") {
		if _, err := os.Stat("tessera.yaml"); errors.Is(err, os.ErrNotExist) {
			if _, err := os.Stat("tessera.yml"); err == nil {
				o.manifestPath = "tessera.yml"
			}
		}
	}
	base := *o // Resolve the effective service and environment independently.
	svc, subs, err := o.loadManifest(cmd.Context(), o.Head)
	if err != nil {
		return "", nil, err
	}
	if o.Base != "" {
		if err := o.readManifestBase(cmd.Context(), base, svc, subs); err != nil {
			return "", nil, err
		}
	}
	return svc, subs, nil
}

func (o *submissionOptions) loadSingleSpec(ctx context.Context) (string, []coordinator.InterfaceSubmission, error) {
	serviceRef, specFile, ifaceName := o.serviceRef, o.specFile, strings.TrimSpace(o.ifaceName)
	if serviceRef == "" {
		return "", nil, fmt.Errorf("--service is required when using --spec")
	}
	content, proto, err := submissionFile(ctx, o.Head, specFile, domain.Protocol(o.proto))
	if err != nil {
		return "", nil, err
	}
	if ifaceName == "" {
		ifaceName = strings.TrimSuffix(filepath.Base(specFile), filepath.Ext(specFile))
		var result struct {
			Interfaces []domain.ServiceInterface `json:"interfaces"`
		}
		if err := serverJSON(ctx, http.MethodGet, o.serverURL, o.apiKey, o.servicePath(serviceRef, "interfaces"), nil, &result); err != nil {
			return "", nil, err
		}
		var candidates []string
		for _, iface := range result.Interfaces {
			if iface.Name == ifaceName {
				candidates = []string{ifaceName}
				break
			}
			if iface.Protocol == proto {
				candidates = append(candidates, iface.Name)
			}
		}
		if len(candidates) > 1 {
			return "", nil, fmt.Errorf("multiple %s interfaces on %s. Specify --interface (%s)", proto, serviceRef, strings.Join(candidates, ", "))
		}
		if len(candidates) == 1 {
			ifaceName = candidates[0]
		}
	}
	if o.Base != "" {
		previous, _, err := localreview.ContractAt(ctx, ".", o.Base, specFile, proto)
		if err != nil {
			return "", nil, err
		}
		o.baseDigests = map[string]string{ifaceName: fmt.Sprintf("%x", sha256.Sum256([]byte(previous)))}
	}
	return serviceRef, []coordinator.InterfaceSubmission{{
		InterfaceName:      ifaceName,
		Protocol:           proto,
		RawSpec:            content,
		PreserveGuarantees: true,
	}}, nil
}

func (o *submissionOptions) loadManifest(ctx context.Context, revision string) (string, []coordinator.InterfaceSubmission, error) {
	manifestPath := o.manifestPath
	var data []byte
	var err error
	if revision != "" {
		var text string
		text, err = localreview.TrackedTextAt(ctx, ".", revision, manifestPath)
		data = []byte(text)
	} else {
		data, err = os.ReadFile(manifestPath)
	}
	if err != nil {
		return "", nil, fmt.Errorf("read %s (or pass --service and --spec): %w", manifestPath, err)
	}
	var m discovery.Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return "", nil, fmt.Errorf("parse %s: %w", manifestPath, err)
	}
	if o.environment == "" {
		o.environment = strings.TrimSpace(m.Environment)
	}
	svc := o.serviceRef
	if svc == "" {
		svc = strings.TrimSpace(m.Service)
	}
	if svc == "" {
		return "", nil, fmt.Errorf("service name missing in %s", manifestPath)
	}
	if len(m.Interfaces) == 0 {
		return "", nil, fmt.Errorf("%s has no interfaces. Add interfaces with spec paths or use --service and --spec", manifestPath)
	}
	baseDir := filepath.Dir(manifestPath)
	subs := make([]coordinator.InterfaceSubmission, 0, len(m.Interfaces))
	for i, inf := range m.Interfaces {
		if inf.Spec == "" {
			return "", nil, fmt.Errorf("%s is missing interfaces[%d].spec", manifestPath, i)
		}
		specPath := inf.Spec
		if !filepath.IsAbs(specPath) {
			specPath = filepath.Join(baseDir, specPath)
		}
		content, proto, err := submissionFile(ctx, revision, specPath, inf.Protocol)
		if err != nil {
			return "", nil, fmt.Errorf("read spec %s: %w", specPath, err)
		}
		name := strings.TrimSpace(inf.Name)
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(specPath), filepath.Ext(specPath))
		}
		subs = append(subs, coordinator.InterfaceSubmission{
			InterfaceName:     name,
			Protocol:          proto,
			RawSpec:           content,
			CompatibilityMode: inf.CompatibilityMode,
			Guarantees:        inf.Guarantees,
		})
	}
	return svc, subs, nil
}

func baselineLabel(version string) string {
	if version == "" {
		return "initial"
	}
	return version
}

func printCheckTable(out io.Writer, res coordinator.CheckResult) {
	status := "PASS"
	if !res.SafeToShip {
		status = "BLOCKED"
	} else if len(res.MissingBaselines) > 0 {
		status = "INITIAL"
	}
	fmt.Fprintf(out, "[%s] %s — %s\n\n", status, res.ServiceName, res.Summary)
	for _, ch := range res.Changes {
		fmt.Fprintf(out, "Interface: %s (%s) %s -> %s\n", ch.InterfaceName, ch.Protocol, baselineLabel(ch.CurrentVersion), ch.ProposedVersion)
		for _, d := range ch.Diff.Changes {
			fmt.Fprintf(out, "  [%s] %s: %s\n", strings.ToUpper(string(d.Severity)), d.Code, d.Message)
			if d.Suggestion != "" {
				fmt.Fprintf(out, "    %s\n", d.Suggestion)
			}
		}
	}
	if len(res.AffectedServices) > 0 {
		fmt.Fprintln(out, "\nAffected consumers")
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVICE\tTEAM\tOBSERVED CALLS\tOPERATIONS")
		for _, a := range res.AffectedServices {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", a.ServiceName, a.OwnerTeamName, a.ObservedCalls, strings.Join(a.AffectedOperations, ", "))
		}
		_ = tw.Flush()
		printMigrationActions(out, res.AffectedServices, false)
	}
	if len(res.CoverageGaps) > 0 {
		printUnknownCallers(out, res.CoverageGaps)
	} else if res.RequiresProposal {
		fmt.Fprintln(out, "\nNo contracts were published. To request review, run tessera publish with the same contract inputs.")
	}
}

func printCheckMarkdown(out io.Writer, res coordinator.CheckResult) {
	icon := "✅"
	if !res.SafeToShip {
		icon = "🚨"
	} else if len(res.MissingBaselines) > 0 {
		icon = "ℹ️"
	}
	fmt.Fprintf(out, "## %s Tessera Contract Check: `%s`\n\n%s\n\n", icon, res.ServiceName, res.Summary)
	for _, ch := range res.Changes {
		fmt.Fprintf(out, "### `%s` (%s) `%s` → `%s`\n", ch.InterfaceName, ch.Protocol, baselineLabel(ch.CurrentVersion), ch.ProposedVersion)
		for _, d := range ch.Diff.Changes {
			fmt.Fprintf(out, "- **%s** `%s`: %s\n", strings.ToUpper(string(d.Severity)), d.Code, d.Message)
			if d.Suggestion != "" {
				fmt.Fprintf(out, "    %s\n", d.Suggestion)
			}
		}
		fmt.Fprintln(out)
	}
	if len(res.AffectedServices) > 0 {
		fmt.Fprintln(out, "### Impacted Downstream Services")
		fmt.Fprintln(out, "| Service | Team | Live Calls | Operations |")
		fmt.Fprintln(out, "|---|---|---|---|")
		for _, a := range res.AffectedServices {
			fmt.Fprintf(out, "| `%s` | %s | %d | `%s` |\n", a.ServiceName, a.OwnerTeamName, a.ObservedCalls, strings.Join(a.AffectedOperations, ", "))
		}

		printMigrationActions(out, res.AffectedServices, true)
	}
	if len(res.CoverageGaps) > 0 {
		printUnknownCallers(out, res.CoverageGaps)
	}
}

func printUnknownCallers(out io.Writer, gaps []string) {
	fmt.Fprintln(out, "\nAdd the missing dependencies for these observed operations, then run tessera check again.")
	for _, op := range gaps {
		fmt.Fprintf(out, "- %s\n", op)
	}
}

func printMigrationActions(out io.Writer, consumers []domain.AffectedService, markdown bool) {
	heading, line := "Consumer migration steps", "  %s · %s  %s\n"
	if markdown {
		heading, line = "### Consumer migration steps", "- `%s` · `%s`  %s\n"
	}
	for _, consumer := range consumers {
		for _, step := range consumer.MigrationSteps {
			if heading != "" {
				fmt.Fprintln(out)
				fmt.Fprintln(out, heading)
				heading = ""
			}
			fmt.Fprintf(out, line, consumer.ServiceName, step.Operation, migrationInstruction(step))
		}
	}
}

func migrationInstruction(step domain.MigrationStep) string {
	if step.NeedsUsageCheck {
		return "Only a service-level link was inferred. Verify usage before migrating. " + step.Action
	}
	if step.CallSite != "" {
		return "Call at " + step.CallSite + ". " + step.Action
	}
	return step.Action
}

// Keep local import resolution within the current project. For an explicit
// input outside the working tree, limit discovery to its own directory.
func submissionSource(protocol domain.Protocol, filename string, raw []byte) (string, error) {
	if protocol != domain.ProtocolGRPC {
		return string(raw), nil
	}
	abs, err := filepath.Abs(filename)
	if err != nil {
		return "", err
	}
	base, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(base, abs); err != nil || !filepath.IsLocal(rel) {
		base = filepath.Dir(abs)
	}
	return discovery.BundleProtoFile(base, abs, string(raw))
}
