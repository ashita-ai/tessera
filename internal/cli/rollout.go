package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func newRolloutCmd(format *string) *cobra.Command {
	root := &cobra.Command{Use: "rollout", Short: "Review a direct deployment of an already published contract"}
	var server, key, contract string
	addServerFlags(root, &server, &key)
	root.PersistentFlags().StringVar(&contract, "contract", "", "Exact target contract ID")
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if !commandID.MatchString(contract) {
			return fmt.Errorf("provide --contract with the target contract ID")
		}
		return validateFormat(*format)
	}
	path := func() string { return "/api/v1/contracts/" + url.PathEscape(contract) }
	var from coordinator.DeploymentBaselines
	preview := &cobra.Command{Use: "preview", Short: "Check the exact step from the deployed contracts", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if !from.Specified() {
			return fmt.Errorf("supply --from-contract or --initial-interface for every published interface")
		}
		q := url.Values{"from_contract_id": from.ContractIDs, "initial_interface": from.InitialInterfaces}
		var t coordinator.Transition
		if err := serverJSON(cmd.Context(), http.MethodGet, server, key, path()+"/transition?"+q.Encode(), nil, &t); err != nil {
			return err
		}
		if t.ContractID != contract || t.ScopeSHA256 == "" || t.Receipt.SHA256 == "" {
			return fmt.Errorf("missing direct comparison for the requested contract")
		}
		if *format == "json" {
			return writeJSON(cmd.OutOrStdout(), t)
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Preview · %s · %s · %d breaking changes · %d required consumers · %d signed conditions\nPublication SHA256  %s\nScope SHA256        %s\n", t.ServiceID, t.Environment, t.Breaking, t.Blocking, t.Signed, t.Receipt.SHA256, t.ScopeSHA256)
		for _, pair := range t.Interfaces {
			fmt.Fprintf(out, "  %s  %s → %s\n", pair.Name, pair.From, pair.To)
		}
		for _, a := range t.Consumers {
			if a.Blocking {
				fmt.Fprintf(out, "  Required  %s  %s  %s\n", a.ID, a.Name, a.FirstOperation)
			}
		}
		if len(t.Gaps) > 0 || t.Evidence.UnknownCallers || t.Evidence.OmittedRows != 0 {
			fmt.Fprintln(out, "Incomplete coverage. Resolve missing evidence before review.")
		}
		return nil
	}}
	addDeploymentFlags(preview, &from)

	var proposalOnly bool
	run := func(cmd *cobra.Command, suffix string, in any) error {
		method := http.MethodGet
		if in != nil {
			method = http.MethodPost
		}
		var status coordinator.RolloutStatus
		if err := serverJSON(cmd.Context(), method, server, key, path()+"/rollout"+suffix, in, &status); err != nil {
			return err
		}
		proposal := status.Review.Proposal
		if proposal.Document.Rollout == nil || status.SHA256 == "" || proposal.SHA256 == "" {
			return fmt.Errorf("expected a rollout review")
		}
		if proposalOnly {
			return writeJSON(cmd.OutOrStdout(), proposal)
		}
		if *format == "json" {
			return writeJSON(cmd.OutOrStdout(), status)
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Rollout %s · %s · %s\nPublication SHA256  %s\nProposal SHA256     %s\nReview SHA256       %s\n", proposal.ID, proposal.Document.Service, proposal.Document.Environment, proposal.Document.Rollout.Publication.SHA256, proposal.SHA256, status.SHA256)
		if !status.ScopeCurrent {
			fmt.Fprintln(out, "Hold deployment. The reviewed requirements changed. Preview the transition again.")
		}
		for _, i := range proposal.Document.Interfaces {
			fmt.Fprintf(out, "  %s  %s → %s\n", i.Name, i.BaselineContractID, i.ContractID)
		}
		for _, o := range proposal.Document.Obligations {
			if !o.Blocking {
				continue
			}
			response, previous := "unanswered", "none"
			for _, v := range status.Review.Decisions {
				if v.ConsumerID == o.ConsumerID {
					response, previous = string(v.Response), v.ID
				}
			}
			fmt.Fprintf(out, "  %s  %s  %s  team %s  response ID %s\n", o.Consumer, o.ConsumerID, response, o.OwnerTeamID, previous)
		}
		fmt.Fprintf(out, "%d outstanding · Run release gate with independently pinned review and deployment inputs before shipping.\n", len(status.Outstanding))
		return nil
	}
	var event string
	show := &cobra.Command{Use: "show", Short: "Read the review and latest decisions", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("at-event") {
			return run(cmd, "", nil)
		}
		if !commandID.MatchString(event) {
			return fmt.Errorf("--at-event requires a rollout event ID")
		}
		var raw json.RawMessage
		if err := serverJSON(cmd.Context(), http.MethodGet, server, key, path()+"/rollout/events/"+url.PathEscape(event), nil, &raw); err != nil {
			return err
		}
		a, err := coordinator.DecodeRolloutArchive(raw)
		if err != nil {
			return err
		}
		if a.EventID != event {
			return fmt.Errorf("unexpected rollout event")
		}
		return writeJSON(cmd.OutOrStdout(), a)
	}}
	show.Flags().StringVar(&event, "at-event", "", "Export the historical review at this rollout event as JSON")
	show.Flags().BoolVar(&proposalOnly, "proposal", false, "Export the immutable proposal as JSON for release attest")
	show.MarkFlagsMutuallyExclusive("proposal", "at-event")

	var req coordinator.RolloutRequest
	var deployed coordinator.DeploymentBaselines
	propose := &cobra.Command{Use: "propose", Short: "Open a fresh review as the producer team, clearing prior rollout responses", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if req.PublicationSHA256 == "" || req.ScopeSHA256 == "" || req.ExpectedReview == "" || !deployed.Specified() {
			return fmt.Errorf("provide --sha256, --scope-sha256, --if-review and the deployment baselines from the preview")
		}
		req.From, req.Initial = deployed.ContractIDs, deployed.InitialInterfaces
		return run(cmd, "", req)
	}}
	propose.Flags().StringVar(&req.PublicationSHA256, "sha256", "", "Pinned original publication digest")
	propose.Flags().StringVar(&req.ScopeSHA256, "scope-sha256", "", "Scope digest from rollout preview")
	propose.Flags().StringVar(&req.ExpectedReview, "if-review", "", "Current review digest or none to open the first review")
	addDeploymentFlags(propose, &deployed)

	var response coordinator.RolloutResponse
	var files []string
	respond := &cobra.Command{Use: "respond approved|blocked", Short: "Record a consumer decision on this rollout only", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		response.Response = domain.AckResponse(args[0])
		if response.ConsumerID == "" || response.ProposalSHA256 == "" || response.Previous == "" || response.Response != domain.AckApproved && response.Response != domain.AckBlocked {
			return fmt.Errorf("choose approved or blocked with --consumer, --proposal-sha256 and --if-response")
		}
		if len(files) > 0 && response.Response != domain.AckApproved {
			return fmt.Errorf("only approvals accept signed checks")
		}
		proofs, err := readAttestations(files, "", response.ConsumerID, response.Previous)
		if err != nil {
			return err
		}
		for _, proof := range proofs {
			if proof.Statement.RolloutID == "" || proof.Statement.ProposalSHA256 != response.ProposalSHA256 {
				return fmt.Errorf("provide checks for the pinned rollout proposal")
			}
		}
		response.Attestations = proofs
		return run(cmd, "/respond", response)
	}}
	respond.Flags().StringVar(&response.ConsumerID, "consumer", "", "Consumer service ID")
	respond.Flags().StringVar(&response.ProposalSHA256, "proposal-sha256", "", "Pinned rollout proposal digest")
	respond.Flags().StringVar(&response.Previous, "if-response", "", "Current response ID or none")
	respond.Flags().StringArrayVar(&files, "attestation", nil, "Signed rollout check from release attest (repeat per key)")
	root.AddCommand(preview, show, propose, respond)
	return root
}

func checkLiveRollout(cmd *cobra.Command, server, key string, publication *coordinator.ReleaseReceipt, p coordinator.ReleasePolicy, expected, format string, builds checkedBuilds, callers callerPolicy) error {
	var s coordinator.RolloutStatus
	path := "/api/v1/contracts/" + url.PathEscape(p.ContractID) + "/rollout" + callers.pins.query()
	if err := serverJSON(cmd.Context(), http.MethodGet, server, key, path, nil, &s); err != nil {
		return err
	}
	if err := s.Verify(publication, p, expected); err != nil {
		return &commandError{Code: "ROLLOUT_REJECTED", Message: err.Error()}
	}
	if err := callers.pins.check(s.AgreementDigests); err != nil {
		return err
	}
	if err := callers.check(s.CallerChanges); err != nil {
		return err
	}
	if format == "json" {
		return writeJSON(cmd.OutOrStdout(), map[string]any{"current": true, "policy_sha256": builds.PolicySHA256, "require_build_review": p.RequireBuildReview, "agreement_sha256": s.AgreementDigests, "caller_changes": s.CallerChanges, "require_breaking_traces": callers.traces, "max_breaking_trace_age": callers.ageLabel(), "require_breaking_callers": callers.breaking, "freeze_callers": callers.freeze, "require_caller_conditions": callers.conditions, "checked_at": s.CheckedAt, "contract_id": p.ContractID, "receipt": publication.ReceiptRef, "rollout": s.Review.Proposal.ReceiptRef, "rollout_event_id": s.Review.EventID(), "review_sha256": s.SHA256, "deployment_baselines_checked": true, "checked_consumer_commits": builds.Consumers, "checked_serving_commits": builds.Serving, "checked_producer_artifacts": builds.Artifacts, "checked_interfaces": slices.Sorted(maps.Keys(p.Sources))})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Current · direct rollout %s · %s · %s · %d approved consumers\n", s.Review.Proposal.ID, publication.Document.Service, publication.Document.Environment, len(s.Review.Decisions))
	printCheckedInputs(cmd, p, builds)
	callers.printChanges(cmd.OutOrStdout(), s.CallerChanges)
	callers.pins.print(cmd.OutOrStdout())
	fmt.Fprintf(cmd.OutOrStdout(), "Rollout event  %s\n", s.Review.EventID())
	return nil
}

func verifySavedRollout(cmd *cobra.Command, file string, pub *coordinator.ReleaseReceipt, p coordinator.ReleasePolicy, digest, format string, builds checkedBuilds) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	a, err := coordinator.DecodeRolloutArchive(raw)
	if err != nil {
		return err
	}
	if err := a.Review.Verify(pub, p, digest); err != nil {
		return &commandError{Code: "ROLLOUT_REJECTED", Message: err.Error()}
	}
	if format == "json" {
		return writeJSON(cmd.OutOrStdout(), map[string]any{"verified": true, "historical": true, "contract_id": p.ContractID,
			"receipt": pub.ReceiptRef, "require_build_review": p.RequireBuildReview, "rollout_event_id": a.EventID, "review_sha256": digest, "deployment_baselines_checked": true, "checked_consumer_commits": builds.Consumers, "checked_serving_commits": builds.Serving, "checked_producer_artifacts": builds.Artifacts, "checked_interfaces": slices.Sorted(maps.Keys(p.Sources))})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Verified historical decisions at rollout event %s. Run release gate for current status.\n", a.EventID)
	printCheckedInputs(cmd, p, builds)
	return nil
}
