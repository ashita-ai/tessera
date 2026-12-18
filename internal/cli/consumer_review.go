package cli

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func validateConsumerID(id string) error {
	if strings.TrimSpace(id) == "" || id == "." || id == ".." {
		return fmt.Errorf("--consumer requires an exact consumer service ID")
	}
	return nil
}

func (opt *changeSetOptions) inboxCmd() *cobra.Command {
	var consumer, after string
	var limit int
	cmd := &cobra.Command{
		Use:   "inbox --consumer <service-id>",
		Short: "List pending proposals that named this downstream service when opened",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateConsumerID(consumer); err != nil {
				return err
			}
			if limit < 1 || limit > 200 {
				return fmt.Errorf("--limit must be between 1 and 200")
			}
			path := fmt.Sprintf("/api/v1/services/%s/pending-reviews?limit=%d", url.PathEscape(consumer), limit)
			if cmd.Flags().Changed("after-id") {
				if strings.TrimSpace(after) == "" {
					return fmt.Errorf("--after-id requires the previous page's last ChangeSet ID")
				}
				path += "&after_id=" + url.QueryEscape(after)
			}
			var inbox coordinator.ConsumerInbox
			if err := serverJSON(cmd.Context(), http.MethodGet, opt.server, opt.apiKey, path, nil, &inbox); err != nil {
				return err
			}
			if inbox.ConsumerID != consumer || inbox.Items == nil {
				return fmt.Errorf("server did not return the requested consumer inbox")
			}
			for _, item := range inbox.Items {
				if item.Consumer == nil || item.Consumer.ServiceID != consumer || item.ID == "" {
					return fmt.Errorf("server returned an invalid assignment")
				}
			}
			out := cmd.OutOrStdout()
			if opt.format == "json" {
				return writeJSON(out, inbox)
			}
			fmt.Fprintf(out, "%s (%s) · Recorded assignments only. New callers may be missing.\n", inbox.Consumer, inbox.Environment)
			if len(inbox.Items) == 0 {
				fmt.Fprintln(out, "No pending assignments on this page.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "CHANGESET\tPRODUCER\tAT PROPOSAL\tRESPONSE\tTITLE")
			for _, item := range inbox.Items {
				role := "advisory"
				if item.Consumer.Required {
					role = "required"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%q\n", item.ID, cmp.Or(item.Producer, item.ServiceID), role, cmp.Or(string(item.Consumer.Response), "none"), item.Title)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			flag := " --consumer " + hintID(consumer, "SERVICE_ID")
			fmt.Fprintf(out, "\nCheck current work with tessera changeset show %s%s%s\n", hintID(inbox.Items[0].ID, "CHANGESET_ID"), flag, serverHint(cmd))
			if inbox.NextAfterID != "" {
				fmt.Fprintf(out, "Continue with tessera changeset inbox%s --limit %d --after-id %s%s\n", flag, limit, hintID(inbox.NextAfterID, "CHANGESET_ID"), serverHint(cmd))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&consumer, "consumer", "", "Exact consumer service ID (required)")
	cmd.Flags().IntVar(&limit, "limit", 10, "Maximum proposals to return (1–200)")
	cmd.Flags().StringVar(&after, "after-id", "", "Continue after this ChangeSet ID")
	return cmd
}

func (opt *changeSetOptions) showConsumer(cmd *cobra.Command, id, consumer string) error {
	if err := validateConsumerID(consumer); err != nil {
		return err
	}
	var review coordinator.ConsumerReview
	path := changeSetsPath + "/" + url.PathEscape(id) + "/consumers/" + url.PathEscape(consumer)
	if err := serverJSON(cmd.Context(), http.MethodGet, opt.server, opt.apiKey, path, nil, &review); err != nil {
		return err
	}
	if review.ConsumerID != consumer || review.ChangeSetID != id || review.State == "" || review.Impact != nil && review.Impact.ServiceID != consumer {
		return fmt.Errorf("server did not return the requested consumer review")
	}
	out := cmd.OutOrStdout()
	if opt.format == "json" {
		return writeJSON(out, review)
	}
	fmt.Fprintf(out, "[%s] %s · %s consumes %s · %s\n", review.State, id, review.Consumer, review.Producer, review.Status)
	if review.CommitSHA != "" {
		fmt.Fprintf(out, "Commit  %s\n", review.CommitSHA)
	}
	if review.Proposal != nil {
		fmt.Fprintf(out, "Proposal  %s · SHA-256 %s\n", review.Proposal.ID, review.Proposal.SHA256)
	}
	if review.ReplacementID != "" {
		fmt.Fprintf(out, "Replacement  tessera changeset show %s --consumer %s%s\n", hintID(review.ReplacementID, "CHANGESET_ID"), hintID(consumer, "SERVICE_ID"), serverHint(cmd))
	}
	if review.ConflictCode != "" {
		fmt.Fprintln(out, review.ConflictCode)
	}
	if a := review.NextAction; a.Question != "" {
		fmt.Fprintf(out, "%s · %s · %s\n", cmp.Or(a.OwnerTeamName, a.ServiceName, a.ServiceID), a.Kind, a.Question)
		if a.Step == nil || a.Verification != a.Step.Action {
			fmt.Fprintln(out, a.Verification)
		}
	}
	if review.CoverageGaps > 0 {
		fmt.Fprintf(out, "%d coverage gaps hold publication. Check unidentified callers.\n", review.CoverageGaps)
	}
	if review.Impact == nil {
		return nil
	}
	if review.Deadline != nil {
		fmt.Fprintf(out, "Deadline  %s\n", review.Deadline.Format(time.RFC3339))
	}
	if printConsumerImpact(out, review.Impact) {
		fmt.Fprintln(out, "Approval requires a signed check for each verification key.")
	}
	fmt.Fprintf(out, "Response  %s · --if-response %s · Other outstanding consumers %d\n", cmp.Or(string(review.Response), "none"), hintID(review.PreviousID, "RESPONSE_ID"), review.NextAction.OtherOutstandingConsumers)
	if review.NeedsProducer {
		fmt.Fprintln(out, "A ready response reserves publication for the producer. Replacing it with approved removes that request.")
	}
	if review.FinalApproval {
		fmt.Fprintln(out, "An approval can publish these contracts immediately.")
	} else if review.CoverageGaps == 0 && !review.NeedsProducer {
		fmt.Fprintln(out, "Recheck before responding. A concurrent approval can make yours the last and publish the contracts.")
	}
	return nil
}
