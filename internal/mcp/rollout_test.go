package mcp

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestRolloutPinsAndPages(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	keys := map[string]context.Context{}
	for _, name := range []string{"catalog", "search", "cart"} {
		team := &domain.Team{Name: name}
		must(s.store.CreateTeam(ctx, team))
		svc := &domain.Service{ID: name, Name: name, OwnerTeamID: team.ID}
		must(s.store.CreateService(ctx, svc))
		key := &domain.APIKey{TeamID: team.ID, KeyHash: name, Scopes: []string{"write"}}
		must(s.store.CreateAPIKey(ctx, key))
		keys[name] = domain.WithPrincipal(ctx, domain.Principal{KeyID: key.ID, TeamID: team.ID})
	}
	publish := func(spec string) domain.Contract {
		t.Helper()
		result, err := s.coordinator.Publish(keys["catalog"], coordinator.PublishInput{ServiceID: "catalog", Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: spec}}})
		must(err)
		return result.Contracts[0]
	}
	a := publish("type Query { sku: String price: Int }")
	b := publish("type Query { sku: String price: Int page: Int }")
	var standing []string
	for _, name := range []string{"search", "cart"} {
		dep := &domain.ServiceDependency{ConsumerServiceID: name, ProducerServiceID: "catalog", InterfaceID: a.InterfaceID, OperationKey: "Query.sku", Source: domain.SourceDeclared}
		must(s.store.UpsertDependency(ctx, dep))
		_, err := s.store.SetReleaseCondition(ctx, dep.ID, dep.UpdatedAt, &domain.ReleaseCondition{ID: name, Trigger: domain.ReleaseTrigger("interface_change")})
		must(err)
		agreement, err := s.coordinator.Agreement(ctx, dep.ID)
		must(err)
		standing = append(standing, dep.ID+"="+agreement.SHA256)
	}
	live := map[string]any{"section": "current", "contract_id": b.ID, "from_contract_ids": []string{a.ID}, "require_agreements": standing, "limit": 1}
	var held currentReleasePage
	result := call(t, s, "tessera_release", live, &held)
	if held.CheckedAgreements != 2 || held.AgreementDigests != nil || held.Next == nil || held.Current {
		t.Fatal(result)
	}
	var next currentReleasePage
	call(t, s, "tessera_release", held.Next, &next)
	if next.CheckedAgreements != 2 || next.Next != nil {
		t.Fatal(next)
	}
	delete(held.Next, "require_agreements")
	if msg := call(t, s, "tessera_release", held.Next, nil); !strings.Contains(msg, "RELEASE_STATUS_CHANGED") {
		t.Fatal(msg)
	}
	for _, bad := range [][]string{{}, {"x"}, {"unknown=" + strings.Repeat("f", 64)}, {standing[0], standing[0]}, {strings.Replace(standing[1], "=", "=a", 1)}} {
		live["require_agreements"] = bad
		call(t, s, "tessera_release", live, nil)
	}
	id0, _, _ := strings.Cut(standing[0], "=")
	live["require_agreements"] = []string{id0 + "=" + strings.Repeat("d", 64)}
	if msg := call(t, s, "tessera_release", live, nil); !strings.Contains(msg, "AGREEMENT_CHANGED") || !strings.Contains(msg, id0) {
		t.Fatal(msg)
	}
	live["section"] = "agreements"
	if msg := call(t, s, "tessera_release", live, nil); !strings.Contains(msg, "require_agreements") {
		t.Fatal(msg)
	}
	from := coordinator.DeploymentBaselines{ContractIDs: []string{a.ID}}
	preview, err := s.coordinator.DeploymentTransition(ctx, b.ID, from)
	must(err)
	r, err := s.coordinator.ProposeRollout(keys["catalog"], b.ID, coordinator.RolloutRequest{PublicationSHA256: preview.Receipt.SHA256, ScopeSHA256: preview.ScopeSHA256, From: from.ContractIDs, ExpectedReview: "none"})
	must(err)
	args := map[string]any{"section": "rollout", "contract_id": b.ID, "limit": 1}
	call(t, s, "tessera_release", args, nil)
	args["from_contract_ids"] = []string{b.ID}
	call(t, s, "tessera_release", args, nil)
	args["from_contract_ids"] = from.ContractIDs
	var first, last rolloutPage
	text := call(t, s, "tessera_release", args, &first)
	if first.Outstanding != 2 || first.Required != 2 || len(first.Items) != 1 || first.Next == nil || len(text) > 2000 || strings.Contains(text, "raw_spec") {
		t.Fatal(text)
	}
	call(t, s, "tessera_release", first.Next, &last)
	if last.Next != nil || len(last.Items) != 1 || last.Items[0].ID == first.Items[0].ID {
		t.Fatal(last)
	}
	pinned := maps.Clone(args)
	pinned["require_agreements"] = standing
	var reviewed, second rolloutPage
	check := call(t, s, "tessera_release", pinned, &reviewed)
	if reviewed.CheckedAgreements != 2 || reviewed.Next == nil || reviewed.ReviewSHA256 != first.ReviewSHA256 || len(check) > 2300 {
		t.Fatal(check)
	}
	call(t, s, "tessera_release", reviewed.Next, &second)
	if second.CheckedAgreements != 2 || second.Next != nil {
		t.Fatal(second)
	}
	delete(reviewed.Next, "require_agreements")
	if msg := call(t, s, "tessera_release", reviewed.Next, nil); !strings.Contains(msg, "ROLLOUT_CHANGED") {
		t.Fatal(msg)
	}
	id := first.Items[0].ID
	_, err = s.coordinator.RespondRollout(keys[id], b.ID, coordinator.RolloutResponse{ConsumerID: id, ProposalSHA256: r.Review.Proposal.SHA256, Previous: "none", Response: domain.AckApproved})
	must(err)
	if msg := call(t, s, "tessera_release", first.Next, nil); !strings.Contains(msg, "ROLLOUT_CHANGED") {
		t.Fatal(msg)
	}
	var fresh rolloutPage
	call(t, s, "tessera_release", args, &fresh)
	if fresh.Outstanding != 1 || fresh.Items[0].Response != domain.AckApproved || fresh.Items[0].Previous == "none" {
		t.Fatal(fresh)
	}
	commit := strings.Repeat("a", 40)
	reader := map[string]any{"section": "readers", "consumer_id": id, "contract_id": b.ID, "from_contract_ids": from.ContractIDs, "consumer_commits": []string{commit}, "expected_status": fresh.ReviewSHA256, "expected_sha256": fresh.Publication.SHA256}
	var coverage readerPage
	text = call(t, s, "tessera_release", reader, &coverage)
	if len(text) > 1024 || coverage.Status != "unsigned" || coverage.OtherOutstanding != 1 || coverage.RequiredChecks != 0 || coverage.Builds[0].SignedChecks != 0 || coverage.Guidance == "" {
		t.Fatal(text)
	}
	artifactOnly := maps.Clone(reader)
	delete(artifactOnly, "consumer_commits")
	artifactOnly["producer_artifacts"] = []string{"api=sha256:" + strings.Repeat("a", 64)}
	var only readerPage
	call(t, s, "tessera_release", artifactOnly, &only)
	if only.Status != "unsigned" || only.Artifacts == nil || only.Artifacts.Requested != 1 || only.Artifacts.MatchingChecks != 0 || len(only.Builds) != 0 {
		t.Fatal(only)
	}
	for param, values := range map[string][]any{
		"producer_artifacts": {[]string{}, []string{"api=latest"}, []string{"api=sha256:" + strings.Repeat("a", 64), "api=sha256:" + strings.Repeat("b", 64)}},
		"section":            {"rollout", "obligations", "current"},
		"limit":              {1}, "offset": {1},
		"expected_sha256": {"wrong"}, "expected_status": {"none", first.ReviewSHA256},
		"operation": {"Query.sku"}, "from_contract_ids": {[]string{b.ID}},
		"consumer_commits": {[]string{}, []string{commit, commit}, []string{strings.Repeat("0", 40)}, []string{"HEAD"}, []string{strings.ToUpper(commit)}},
	} {
		for _, v := range values {
			bad := maps.Clone(reader)
			bad[param] = v
			call(t, s, "tessera_release", bad, nil)
		}
	}
	for _, param := range []string{"consumer_id", "consumer_commits", "contract_id", "from_contract_ids"} {
		bad := maps.Clone(reader)
		delete(bad, param)
		call(t, s, "tessera_release", bad, nil)
	}
}
