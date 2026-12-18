package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

// A consumer registers a condition after publication. The same bytes can
// then receive consent without editing the original publication record.
func TestRolloutAfterNewCondition(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t := f.t
		dep := f.declareOrder()
		before, err := f.store.GetInterface(t.Context(), dep.InterfaceID)
		f.must(err)
		publish := "services/" + f.services["producer"] + "/publish"
		var result coordinator.PublishResult
		candidate := releaseSchema("order(currency: String): String id: ID")
		f.must(json.Unmarshal([]byte(f.post("producer", publish, candidate, 201)), &result))
		target := result.Contracts[0].ID
		path := "contracts/" + target
		original := f.send("producer", "GET", path+"/release", "", 200)
		dep = f.condition(dep, "operation_change")
		hold := f.send("consumer", "GET", path+"/release-status", "", 200)
		if !strings.Contains(hold, "new_consumer") {
			t.Fatal(hold)
		}
		var preview coordinator.Transition
		f.must(json.Unmarshal([]byte(f.send("consumer", "GET", path+"/transition?from_contract_id="+before.ActiveContractID, "", 200)), &preview))
		if !preview.BaselinesMatch || preview.Blocking != 1 || preview.Breaking != 0 {
			t.Fatal(preview)
		}
		post := path + "/rollout"
		f.send("producer", "GET", post, "", 404)
		request := fmt.Sprintf(`{"publication_sha256":%q,"scope_sha256":%q,"from_contract_ids":[%q],"expected_review":"none"}`, preview.Receipt.SHA256, preview.ScopeSHA256, before.ActiveContractID)
		f.post("consumer", post, request, 403)
		var opened coordinator.RolloutStatus
		f.must(json.Unmarshal([]byte(f.post("producer", post, request, 201)), &opened))
		f.post("producer", post, request, 409)
		approve := fmt.Sprintf(`{"consumer_id":%q,"previous_response_id":"none","proposal_sha256":%q,"response":"approved"}`, dep.ConsumerServiceID, opened.Review.Proposal.SHA256)
		for _, role := range []string{"producer", "admin", "other"} {
			f.post(role, post+"/respond", approve, 403)
		}
		f.post("consumer", post+"/respond", approve, 200)
		f.post("consumer", post+"/respond", approve, 409)
		var completed coordinator.RolloutStatus
		f.must(json.Unmarshal([]byte(f.send("producer", "GET", post, "", 200)), &completed))
		if completed.SHA256 == opened.SHA256 || !completed.ScopeCurrent || len(completed.Outstanding) != 0 || len(completed.Review.Decisions) != 1 || completed.Review.Decisions[0].AuthenticatedBy.KeyID != f.keys["consumer"].ID {
			t.Fatal(completed)
		}
		if original != f.send("producer", "GET", path+"/release", "", 200) || !strings.Contains(f.send("consumer", "GET", path+"/release-status", "", 200), "new_consumer") {
			t.Fatal("rollout changed the original decision")
		}
		f.condition(dep, "interface_change")
		var stale coordinator.RolloutStatus
		f.must(json.Unmarshal([]byte(f.send("producer", "GET", post, "", 200)), &stale))
		if stale.ScopeCurrent {
			t.Fatal("replaced condition kept approval")
		}
		f.post("producer", publish, releaseSchema("order(currency: String): String id: ID page: Int"), 202)
	})
}
