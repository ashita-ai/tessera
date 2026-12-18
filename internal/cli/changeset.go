package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

const changeSetsPath = "/api/v1/changesets"

type changeSetOptions struct {
	server, apiKey, format string
}

func newChangeSetCmd() *cobra.Command {
	var opt changeSetOptions
	cmd := &cobra.Command{
		Use:   "changeset",
		Short: "Review pending contract changes and respond for a consumer",
		Example: `  tessera changeset list
  tessera changeset list --query currency
  tessera changeset inbox --consumer <service-id>
  tessera changeset show <id> --consumer <service-id>
  tessera changeset show <id>
  tessera changeset ack <id> --consumer billing-svc --response blocked --notes "Still reading currency"
  tessera changeset ack <id> --consumer billing-svc --response ready --if-response <response-id>
  tessera changeset finalize <id> --if-review <token>
  tessera changeset refresh <id>
  tessera changeset rebase <id>
  tessera changeset withdraw <id> --confirm`,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if opt.format == "brief" && (cmd.Name() == "ack" || cmd.Name() == "finalize") {
				return nil
			}
			return validateFormat(opt.format)
		},
	}
	addServerFlags(cmd, &opt.server, &opt.apiKey)
	cmd.PersistentFlags().StringVarP(&opt.format, "format", "f", "table", "Output format (table|json, also brief for ack and finalize)")

	var limit, offset int
	var query string
	list := &cobra.Command{
		Use:       "list [pending]",
		Short:     "List pending ChangeSets, newest first",
		ValidArgs: []string{"pending"},
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit <= 0 || offset < 0 {
				return fmt.Errorf("--limit must be positive and --offset must be nonnegative")
			}
			path := fmt.Sprintf("?status=pending&limit=%d&offset=%d", limit, offset)
			if query != "" {
				path += "&q=" + url.QueryEscape(query)
			}
			var page struct {
				ChangeSets []domain.ChangeSet `json:"changesets"`
			}
			if err := opt.request(cmd, path, nil, &page); err != nil || opt.format == "json" {
				return err
			}
			out := cmd.OutOrStdout()
			if len(page.ChangeSets) == 0 {
				if query != "" {
					fmt.Fprintf(out, "No pending ChangeSets matched %q on this page. Run tessera changeset list%s to see all pending proposals.\n", query, serverHint(cmd))
				} else if offset == 0 {
					fmt.Fprintln(out, "No pending ChangeSets.")
				} else {
					fmt.Fprintf(out, "No pending ChangeSets at offset %d.\n", offset)
				}
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tPRODUCER\tCONSUMERS\tTITLE")
			for _, cs := range page.ChangeSets {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", cs.ID, cmp.Or(cs.ServiceName, cs.ServiceID), len(cs.AffectedServices), cs.Title)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			fmt.Fprintf(out, "\nInspect the first proposal with tessera changeset show %s%s\n", hintID(page.ChangeSets[0].ID, "CHANGESET_ID"), serverHint(cmd))
			if len(page.ChangeSets) == limit {
				fmt.Fprintf(out, "Check for more with tessera changeset list --offset %d --limit %d", offset+limit, limit)
				if query != "" {
					fmt.Fprintf(out, " --query '%s'", strings.ReplaceAll(query, "'", "'\\''"))
				}
				fmt.Fprintln(out, serverHint(cmd))
			}
			return nil
		},
	}
	list.Flags().IntVar(&limit, "limit", 100, "Maximum number of proposals")
	list.Flags().IntVar(&offset, "offset", 0, "Number of proposals to skip")
	list.Flags().StringVarP(&query, "query", "q", "", "Search titles, services, actors, sources, interfaces and migration steps")

	var consumer string
	show := &cobra.Command{
		Use:   "show <id>",
		Short: "Inspect affected consumers, migration steps and responses",
		Args:  changeSetIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("consumer") {
				return opt.showConsumer(cmd, args[0], consumer)
			}
			var result coordinator.Review
			if err := opt.request(cmd, "/"+url.PathEscape(args[0]), nil, &result); err != nil || opt.format == "json" {
				return err
			}
			printChangeSet(cmd.OutOrStdout(), result, serverHint(cmd))
			return nil
		},
	}

	show.Flags().StringVar(&consumer, "consumer", "", "Inspect one consumer's current work by exact service ID")

	var actor string
	refresh := &cobra.Command{
		Use:   "refresh <id>",
		Short: "Replace a pending proposal after consumer impact changes",
		Long:  "Start a new review when consumer impact changed. The old proposal is withdrawn and approvals do not transfer. Only the producer team or an admin can refresh. If the active contract changed, run tessera changeset rebase to preview a merge.",
		Args:  changeSetIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			var result coordinator.Review
			if err := opt.request(cmd, "/"+url.PathEscape(args[0])+"/refresh", map[string]string{"actor": actor}, &result); err != nil || opt.format == "json" {
				return err
			}
			cs := result.ChangeSet
			fmt.Fprintf(cmd.OutOrStdout(), "Started a new review for %s. Previous approvals do not transfer.\n", cmp.Or(cs.ServiceName, cs.ServiceID))
			fmt.Fprintf(cmd.OutOrStdout(), "Review the new proposal with tessera changeset show %s%s\n", hintID(cs.ID, "CHANGESET_ID"), serverHint(cmd))
			return nil
		},
	}
	refresh.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor name")
	cmd.AddCommand(list, show, opt.inboxCmd(), opt.ackCmd(), opt.finalizeCmd(), refresh, opt.rebaseCmd(), opt.withdrawCmd())
	return cmd
}

func (opt *changeSetOptions) withdrawCmd() *cobra.Command {
	var actor string
	var confirm bool
	cmd := &cobra.Command{
		Use:   "withdraw <id> --confirm",
		Short: "Close a pending proposal without publishing its contracts",
		Long:  "Withdraw a pending proposal as the producer team or an administrator. Reviewer responses stay in the audit history. This cannot be undone.",
		Args:  changeSetIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if !confirm {
				return fmt.Errorf("withdrawal requires --confirm. Inspect the proposal first with tessera changeset show %s%s", hintID(id, "CHANGESET_ID"), serverHint(cmd))
			}
			var cs domain.ChangeSet
			if err := opt.request(cmd, "/"+url.PathEscape(id)+"/withdraw", map[string]string{"actor": actor}, &cs); err != nil || opt.format == "json" {
				return err
			}
			if cs.ID != id || cs.Status != domain.ChangeSetWithdrawn {
				return fmt.Errorf("server did not confirm withdrawal. Check the status with tessera changeset show %s%s", hintID(id, "CHANGESET_ID"), serverHint(cmd))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Withdrew ChangeSet %s for %s. Active contracts are unchanged.\n", cs.ID, cmp.Or(cs.ServiceName, cs.ServiceID))
			return nil
		},
	}
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor name for the audit history")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "Confirm permanent withdrawal of this proposal")
	return cmd
}

func changeSetIDArg(cmd *cobra.Command, args []string) error {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" || args[0] == "." || args[0] == ".." {
		return fmt.Errorf("provide a ChangeSet ID with %s <id>. Find pending IDs with tessera changeset list%s", cmd.CommandPath(), serverHint(cmd))
	}
	return nil
}

func (opt *changeSetOptions) ackCmd() *cobra.Command {
	var consumer, response, notes, deadline, actor, environment, expected string
	var attestations []string
	cmd := &cobra.Command{
		Use:   "ack <id> --consumer <service> --response <approved|ready|migrating|blocked>",
		Short: "Record a response. Approved can publish immediately. Ready requires producer confirmation.",
		Args:  changeSetIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(consumer) == "" {
				return fmt.Errorf("--consumer requires a service name or ID")
			}
			switch domain.AckResponse(response) {
			case domain.AckApproved, domain.AckMigrating, domain.AckBlocked:
			case domain.AckReady:
				if !cmd.Flags().Changed("if-response") {
					return fmt.Errorf("ready requires --if-response with the current response ID or none")
				}
			default:
				return fmt.Errorf("--response must be approved, ready, migrating or blocked")
			}
			payload := map[string]any{"consumer_service_id": consumer, "response": response, "actor": actor, "notes": notes}
			if cmd.Flags().Changed("if-response") {
				if strings.TrimSpace(expected) == "" {
					return fmt.Errorf("--if-response requires the previous response ID or none")
				}
				payload["expected_acknowledgment_id"] = expected
			}
			if cmd.Flags().Changed("deadline") {
				t, err := time.Parse(time.RFC3339, deadline)
				if err != nil {
					return fmt.Errorf("--deadline must be RFC3339, for example 2027-01-15T12:00:00Z")
				}
				payload["migration_deadline"] = t
			}
			var result coordinator.Review
			action := "/acknowledge"
			if len(attestations) > 0 {
				if !domain.AckResponse(response).Consents() || expected == "" {
					return fmt.Errorf("--attestation requires --response approved or ready and --if-response")
				}
				proofs, err := readAttestations(attestations, args[0], consumer, expected)
				if err != nil {
					return err
				}
				payload["attestations"] = proofs
				// Older servers ignore unknown fields in request bodies.
				// A separate endpoint prevents silent unsigned approval.
				action = "/approve-with-evidence"
			}
			path := inEnvironment("/"+url.PathEscape(args[0])+action, environment)
			if opt.format == "brief" {
				var brief coordinator.ResponseBrief
				if err := serverJSON(cmd.Context(), http.MethodPost, opt.server, opt.apiKey, addView(changeSetsPath+path, "brief"), payload, &brief); err != nil {
					return err
				}
				if brief.ChangeSet == nil || brief.ChangeSet.ID != args[0] || brief.ChangeSet.Status == "" || brief.AcknowledgmentID == "" || brief.Response != "" && string(brief.Response) != response {
					return fmt.Errorf("server did not confirm the acknowledgment. Inspect the ChangeSet before retrying")
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(brief)
			}
			if err := opt.request(cmd, path, payload, &result); err != nil || opt.format == "json" {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Recorded %s for %s. ChangeSet %s is %s.\n", response, consumer, result.ChangeSet.ID, result.ChangeSet.Status)
			if result.ChangeSet.Status == domain.ChangeSetPending && domain.AckResponse(response).Consents() {
				fmt.Fprintf(cmd.OutOrStdout(), "Check remaining reviews, traffic gaps and producer confirmation with tessera changeset show %s%s\n", hintID(result.ChangeSet.ID, "CHANGESET_ID"), serverHint(cmd))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&consumer, "consumer", "", "Affected consumer service name or ID (required)")
	cmd.Flags().StringVar(&environment, "environment", "", "Consumer service environment")
	cmd.Flags().StringVar(&response, "response", "", "Consumer response (approved|ready|migrating|blocked, required)")
	cmd.Flags().StringArrayVar(&attestations, "attestation", nil, "Attach a signed consumer check JSON file (repeatable)")
	cmd.Flags().StringVar(&expected, "if-response", "", "Require this consumer's current response ID, or none for a first response")
	cmd.Flags().StringVar(&notes, "notes", "", "Notes for the producer and other reviewers")
	cmd.Flags().StringVar(&deadline, "deadline", "", "Migration deadline in RFC3339 format")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor name")
	return cmd
}

// Keep the complete API response in JSON mode, including published contracts.
func (opt *changeSetOptions) request(cmd *cobra.Command, path string, body, result any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	if opt.format != "json" {
		if err := serverJSON(cmd.Context(), method, opt.server, opt.apiKey, changeSetsPath+path, body, result); err != nil {
			return err
		}
		if review, ok := result.(*coordinator.Review); ok && (review.ChangeSet == nil || review.ChangeSet.ID == "") {
			return fmt.Errorf("server returned no ChangeSet for %s", path)
		}
		return nil
	}
	var raw json.RawMessage
	if err := serverJSON(cmd.Context(), method, opt.server, opt.apiKey, changeSetsPath+path, body, &raw); err != nil {
		return err
	}
	return writeJSON(cmd.OutOrStdout(), raw)
}

// IDs normally come from the server's UUID generator. Older imports can
// supply free-form IDs, which should not be pasted into shell commands.
var commandID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]*$`)

func hintID(id, placeholder string) string {
	if commandID.MatchString(id) {
		return id
	}
	return placeholder
}

func printChangeSet(out io.Writer, result coordinator.Review, server string) {
	cs := result.ChangeSet
	fmt.Fprintf(out, "[%s] %s · %s\n%s\n", cs.Status, cmp.Or(cs.ServiceName, cs.ServiceID), cs.ID, cs.Title)
	if result.ReplacementChangeSetID != "" {
		fmt.Fprintf(out, "Replacement review  tessera changeset show %s%s\n", hintID(result.ReplacementChangeSetID, "CHANGESET_ID"), server)
	}
	if result.ReplacesChangeSetID != "" {
		fmt.Fprintf(out, "Previous review     tessera changeset show %s%s\n", hintID(result.ReplacesChangeSetID, "CHANGESET_ID"), server)
	}
	if cs.SourceRef != "" {
		fmt.Fprintf(out, "Source  %s\n", cs.SourceRef)
	}
	if cs.CommitSHA != "" && cs.CommitSHA != cs.SourceRef {
		fmt.Fprintf(out, "Commit  %s\n", cs.CommitSHA)
	}
	if cs.Description != "" {
		fmt.Fprintln(out, cs.Description)
	}
	for _, ch := range cs.Changes {
		fmt.Fprintf(out, "  %s (%s) %s → %s\n", ch.InterfaceName, ch.Protocol, cmp.Or(ch.CurrentVersion, "new"), ch.ProposedVersion)
	}
	if cs.Status == domain.ChangeSetPending && len(result.CoverageGaps) > 0 {
		fmt.Fprintf(out, "\nWarning — observed operations with unidentified callers\n  %s\n", strings.Join(result.CoverageGaps, "\n  "))
		fmt.Fprintln(out, "Approvals alone cannot publish until callers are identified. Add the missing dependencies, then refresh if impact changed or approve again.")
	}
	if conflict := result.Conflict; conflict != nil {
		fmt.Fprintf(out, "\n[%s] %s\n", conflict.Code, conflict.Message)
		for _, detail := range conflict.Details {
			fmt.Fprintf(out, "  [%s] %s · %s\n", detail.Kind, detail.Name, detail.Summary)
		}
		switch conflict.Code {
		case "CHANGESET_IMPACT_CHANGED":
			fmt.Fprintf(out, "The producer can start a new review with tessera changeset refresh %s%s\nPrevious approvals will not transfer.\n", hintID(cs.ID, "CHANGESET_ID"), server)
		case "CHANGESET_STALE":
			fmt.Fprintf(out, "Preview the merge with tessera changeset rebase %s%s\n", hintID(cs.ID, "CHANGESET_ID"), server)
			fmt.Fprintf(out, "The producer can close this draft with tessera changeset withdraw %s --confirm%s\n", hintID(cs.ID, "CHANGESET_ID"), server)
		}
		fmt.Fprintln(out, "\nOriginal review")
	}

	held := false
	acks := make(map[string]domain.Acknowledgment, len(result.Acknowledgments))
	for _, ack := range result.Acknowledgments {
		acks[ack.ConsumerServiceID] = ack
		held = held || ack.Response == domain.AckReady
	}
	if len(cs.AffectedServices) == 0 {
		fmt.Fprintln(out, "\nNo affected consumers identified for this review.")
		if cs.Status == domain.ChangeSetPending && result.Conflict == nil {
			fmt.Fprintln(out, "A manual publication decision is still required.")
		}
		return
	}
	for _, svc := range cs.AffectedServices {
		ack := acks[svc.ServiceID]
		state := cmp.Or(string(ack.Response), "no response")
		if ack.Actor != "" {
			state += " by " + ack.Actor
		}
		requirement := "optional"
		if svc.Blocking {
			requirement = "required"
		}
		fmt.Fprintf(out, "\n%s (%s) · %s · %s\n", cmp.Or(svc.ServiceName, svc.ServiceID), cmp.Or(svc.OwnerTeamName, svc.OwnerTeamID, "unassigned"), requirement, state)
		if ack.MigrationDeadline != nil {
			fmt.Fprintf(out, "  Deadline  %s\n", ack.MigrationDeadline.Format(time.RFC3339))
		}
		if ack.Notes != "" {
			fmt.Fprintf(out, "  Notes     %s\n", ack.Notes)
		}
		signed := printConsumerImpact(out, &svc)
		if cs.Status == domain.ChangeSetPending && result.Conflict == nil {
			if signed {
				fmt.Fprintln(out, "  Approval requires --attestation FILE for each signing key. Blocking or migrating needs no signature.")
			}
			fmt.Fprintf(out, "  tessera changeset ack %s --consumer %s --response RESPONSE --if-response %s%s\n",
				hintID(cs.ID, "CHANGESET_ID"), hintID(svc.ServiceID, "SERVICE_ID"), hintID(cmp.Or(ack.ID, "none"), "RESPONSE_ID"), server)
		}
	}
	if cs.Status == domain.ChangeSetPending && result.Conflict == nil {
		fmt.Fprintln(out, "\nReplace RESPONSE with approved, migrating or blocked.")
		if result.SupportsReady {
			fmt.Fprintln(out, "A required consumer can use ready to reserve publication for the producer.")
		}
		if token := result.NextAction.FinalizationToken; token != "" {
			fmt.Fprintf(out, "All required consumers consented. After reviewing the responses, the producer can publish with\n  tessera changeset finalize %s --if-review %s%s\n", hintID(cs.ID, "CHANGESET_ID"), hintID(token, "TOKEN"), server)
		} else if held {
			fmt.Fprintln(out, "A consumer requested producer confirmation. Publication remains pending.")
		} else if len(result.CoverageGaps) == 0 {
			fmt.Fprintln(out, "The last required approval publishes the contracts.")
		}
	}
}

func printConsumerImpact(out io.Writer, svc *domain.AffectedService) bool {
	signed := false
	for _, rule := range svc.Requirements {
		fmt.Fprintf(out, "  Release condition  %s · %s · %s (%s)\n", rule.Trigger, rule.InterfaceName, rule.Operation, rule.ID)
		if rule.Trigger.Signed() {
			signed = true
			fmt.Fprintf(out, "  Required public key  %s\n", rule.VerificationKey)
		}
	}
	if len(svc.MigrationSteps) == 0 {
		fmt.Fprintf(out, "  %s  %s\n", strings.Join(svc.AffectedOperations, ", "), svc.Reason)
	}
	for _, step := range svc.MigrationSteps {
		location := cmp.Or(step.Operation, step.Path)
		if step.FieldPath != "" {
			location += " · " + step.FieldPath
		}
		fmt.Fprintf(out, "  [%s] %s · %s\n", step.Code, step.InterfaceName, location)
		fmt.Fprintf(out, "    %s\n    %s\n", step.Message, migrationInstruction(step))
	}
	return signed
}
