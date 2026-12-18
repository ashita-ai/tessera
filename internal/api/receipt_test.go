package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func TestAuthenticatedReceiptLifecycle(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t := f.t
		publish := "services/" + f.services["producer"] + "/publish"
		var base coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", publish, releaseSchema("order: ID id: ID"), 201)), &base))
		contractPath := "contracts/" + base.Contracts[0].ID + "/release"
		if f.send("consumer", "GET", contractPath, "", 200) != f.send("consumer", "GET", "releases/"+base.Receipt.ID, "", 200) {
			t.Fatal("contract and audit lookup disagree")
		}
		f.send("consumer", "GET", contractPath+"?phase=proposed", "", 400)
		for _, role := range []string{"consumer", "other"} {
			body := fmt.Sprintf(`{"consumer_service_id":%q,"producer_service_id":%q,"operation_key":"Query.order"}`, f.services[role], f.services["producer"])
			f.post(role, "dependencies", body, 201)
		}
		var proposal coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", publish, releaseSchema("id: ID"), 202)), &proposal))
		path := "changesets/" + proposal.ChangeSet.ID
		f.send("producer", "GET", path+"/release", "", 404)
		f.send("producer", "GET", path+"/release?phase=proposed&phase=published", "", 400)
		fetch := func(url string) coordinator.ReleaseReceipt {
			raw := f.send("other", "GET", url, "", 200)
			for _, secret := range []string{"type Query", f.secret, "unverified", "secret notes", "private-prefix", "raw_spec"} {
				if strings.Contains(raw, secret) {
					t.Fatal("unexpected data in receipt")
				}
			}
			var r coordinator.ReleaseReceipt
			f.must(json.Unmarshal([]byte(raw), &r))
			return r
		}
		draft := fetch(path + "/release?phase=proposed")
		if draft.ReceiptRef != *proposal.Receipt || draft.Document.AuthenticatedBy.KeyID != f.keys["producer"].ID || draft.Document.Decision != "pending" {
			t.Fatal(draft)
		}
		for _, role := range []string{"consumer", "other"} {
			body := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved","actor":"unverified","notes":"secret notes"}`, f.services[role])
			f.post(role, path+"/acknowledge", body, 200)
		}
		final := fetch(path + "/release")
		var review coordinator.Review
		f.must(json.Unmarshal([]byte(f.send("consumer", "GET", path, "", 200)), &review))
		if *review.ProposalReceipt != draft.ReceiptRef || *review.PublicationReceipt != final.ReceiptRef || *final.Document.Proposal != draft.ReceiptRef || final.Document.Decision != "approved" || len(final.Document.Obligations) != 2 {
			t.Fatal(final)
		}
		f.must(final.Verify(coordinator.ReleasePolicy{SHA256: final.SHA256, ContractID: final.Document.Interfaces[0].ContractID, RequireAuthenticated: true, RequireBaseline: true, Consumers: []string{f.services["consumer"], f.services["other"]}}))
		if err := final.Verify(coordinator.ReleasePolicy{SHA256: final.SHA256, ContractID: final.Document.Interfaces[0].ContractID, RequireProducerConfirmation: true}); err == nil {
			f.t.Fatal("credited automatic publication as a separate producer decision")
		}
		for _, o := range final.Document.Obligations {
			role := "other"
			if o.ConsumerID == f.services["consumer"] {
				role = "consumer"
			}
			p := o.AuthenticatedBy
			if !o.Satisfied || p == nil || p.KeyID != f.keys[role].ID || p.TeamID != o.OwnerTeamID || p.Agent != (role == "consumer") || o.ResponseEventID == "" {
				t.Fatal(o)
			}
		}
		if fetch(path+"/release?phase=proposed").SHA256 != draft.SHA256 {
			t.Fatal("proposal mutated")
		}
		live := "contracts/" + final.Document.Interfaces[0].ContractID + "/release-status"
		f.send("unknown", "GET", live, "", 401)
		f.send("consumer", "GET", "contracts/missing/release-status", "", 404)
		for _, role := range []string{"", "consumer", "producer"} {
			if role != "" {
				svc, err := f.store.GetService(t.Context(), f.services[role])
				f.must(err)
				svc.OwnerTeamID = f.keys["other"].TeamID
				f.must(f.store.UpdateService(t.Context(), svc))
			}
			var status coordinator.ReleaseStatus
			f.must(json.Unmarshal([]byte(f.send("other", "GET", live, "", 200)), &status))
			if status.Receipt != final.ReceiptRef || status.Current != (role == "") || role != "" && (len(status.Holds) != 1 || status.Holds[0].Code != role+"_transferred") {
				t.Fatal(status)
			}
		}
	})
}
