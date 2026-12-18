package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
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
			}
			for _, o := range d.Obligations {
				status := "unanswered"
				if o.Response != "" {
					status = string(o.Response)
				}
				fmt.Fprintf(out, "  %s  %s  team %s  %d conditions\n", o.Consumer, status, o.OwnerTeamID, len(o.Requirements))
				for _, proof := range o.Attestations {
					fmt.Fprintf(out, "    Signed check · %s\n    Report SHA256  %s\n", proof.Statement.VerificationKey, proof.Statement.ReportSHA256)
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
	var policy coordinator.ReleasePolicy
	var file, spec string
	var trustedKeys, reports []string
	verify := &cobra.Command{
		Use: "verify", Short: "Check a saved JSON publication offline against a pinned digest and contract ID", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" || policy.SHA256 == "" || policy.ContractID == "" {
				return fmt.Errorf("provide --file, --sha256 and --contract")
			}
			if cmd.Flags().Changed("commit") && strings.TrimSpace(policy.CommitSHA) == "" {
				return fmt.Errorf("--commit cannot be empty")
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			r, err := coordinator.DecodeReceipt(raw)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("spec") {
				b, err := os.ReadFile(spec)
				if err != nil {
					return err
				}
				policy.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(b))
			}
			policy.TrustedChecks, err = trustedChecks(trustedKeys, reports)
			if err != nil {
				return err
			}
			if err := r.Verify(policy); err != nil {
				return &commandError{Code: "RELEASE_REJECTED", Message: err.Error()}
			}
			if format == "json" {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"verified": true, "receipt": r.ReceiptRef, "contract_id": policy.ContractID, "decision": r.Document.Decision})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Verified %s publication for %s against receipt %s.\n", r.Document.Decision, policy.ContractID, r.ID)
			return nil
		},
	}
	verify.Flags().StringVar(&file, "file", "", "Original JSON from tessera release show -f json")
	verify.Flags().StringVar(&policy.SHA256, "sha256", "", "Independently saved receipt checksum (required)")
	verify.Flags().StringVar(&policy.ContractID, "contract", "", "Expected published contract ID (required)")
	verify.Flags().StringVar(&policy.CommitSHA, "commit", "", "Expected producer commit")
	verify.Flags().StringVar(&spec, "spec", "", "Compare exact submitted bytes, including any protobuf bundle")
	verify.Flags().StringArrayVar(&policy.Consumers, "consumer", nil, "Require this consumer service ID to have approved the publication (repeatable)")
	verify.Flags().BoolVar(&policy.RequireBaseline, "require-baseline", false, "Require readable prior versions for every published interface")
	verify.Flags().BoolVar(&policy.RequireAuthenticated, "require-authenticated", false, "Require recorded credentials for publication and approvals")
	verify.Flags().StringArrayVar(&trustedKeys, "trusted-key", nil, "Require a signed check by CONSUMER_ID=PUBLIC_KEY_FILE (repeatable)")
	verify.Flags().StringArrayVar(&reports, "report", nil, "Check local report bytes against each --trusted-key in order")
	root.AddCommand(show, verify, newAttestCmd(), newVerifyCheckCmd(&format))
	return root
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
		if r.CallSite != "" {
			fmt.Fprintf(out, "  %s", r.CallSite)
		}
		if len(r.ExcludedFields) > 0 {
			fmt.Fprintf(out, "  excluded %s", strings.Join(r.ExcludedFields, ", "))
		}
		fmt.Fprintln(out)
	}
}
