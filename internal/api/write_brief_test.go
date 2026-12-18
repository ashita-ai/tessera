package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestWriteBrief(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t := f.t
		base := "services/" + f.services["producer"]
		check := releaseSchema("order: ID id: ID")
		var compact, complete coordinator.CheckResult
		f.must(json.Unmarshal([]byte(f.post("producer", base+"/check?view=compact", check, 200)), &compact))
		f.must(json.Unmarshal([]byte(f.post("producer", base+"/check", check, 200)), &complete))
		if compact.CheckToken != complete.CheckToken || complete.Changes[0].RawSpec == "" || compact.Changes[0].RawSpec != "" || len(compact.CheckedInterfaces) != 1 {
			t.Fatal("wrong check projection")
		}
		submit := func(role, path, input string, status int, out any) {
			t.Helper()
			raw := f.post(role, path+"?view=brief", input, status)
			f.must(json.Unmarshal([]byte(raw), out))
			for _, name := range []string{"raw_spec", "changes\"", "operations", "type Query", "private-marker", "notes", "migration_steps", "actor", "attestations"} {
				if strings.Contains(raw, name) {
					t.Fatal(raw)
				}
			}
		}
		var initial coordinator.PublicationBrief
		submit("producer", base+"/publish", check, 201, &initial)
		if initial.Action != "published" || len(initial.Contracts) != 1 || initial.Receipt == nil || initial.Contracts[0].Service != f.services["producer"] {
			t.Fatal(initial)
		}
		for _, role := range []string{"consumer", "other"} {
			f.post(role, "dependencies", fmt.Sprintf(`{"producer_service_id":%q,"consumer_service_id":%q,"operation_key":"Query.order"}`, f.services["producer"], f.services[role]), 201)
		}
		var pending coordinator.PublicationBrief
		submit("producer", base+"/publish", releaseSchema("id: ID"), 202, &pending)
		if pending.Action != "proposal_created" || pending.ChangeSet == nil || pending.Receipt == nil || len(pending.Contracts) != 0 {
			t.Fatal(pending)
		}
		path := "changesets/" + pending.ChangeSet.ID
		for _, role := range []string{"consumer", "other"} {
			var ack coordinator.ResponseBrief
			body := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved","notes":"private-marker"}`, f.services[role])
			submit(role, path+"/acknowledge", body, 200, &ack)
			if ack.Response != domain.AckApproved || ack.ConsumerServiceID != f.services[role] || ack.AcknowledgmentID == "" || ack.ChangeSet == nil || ack.ChangeSet.ID != pending.ChangeSet.ID {
				t.Fatal(ack)
			}
			if role == "consumer" {
				if ack.PublicationReceipt != nil || len(ack.PublishedContracts) > 0 || ack.ChangeSet.Status != domain.ChangeSetPending {
					t.Fatal(ack)
				}
				continue
			}
			if ack.PublicationReceipt == nil || len(ack.PublishedContracts) != 1 || ack.ChangeSet.Status != domain.ChangeSetPublished || ack.ChangeSet.Forced {
				t.Fatal(ack)
			}
			var receipt coordinator.ReleaseReceipt
			f.must(json.Unmarshal([]byte(f.send(role, "GET", path+"/release", "", 200)), &receipt))
			if receipt.ReceiptRef != *ack.PublicationReceipt || receipt.Document.Interfaces[0].ContractID != ack.PublishedContracts[0].ID || *receipt.Document.Proposal != *pending.Receipt {
				t.Fatal(ack)
			}
		}
	})
}

func TestOverrideBriefIsNotConsumerConsent(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		dep := f.declareOrder()
		f.condition(dep, "interface_change")
		var p coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", "services/"+f.services["producer"]+"/publish", releaseSchema("id: ID"), 202)), &p))
		path := "changesets/" + p.ChangeSet.ID
		var ack coordinator.ResponseBrief
		f.must(json.Unmarshal([]byte(f.post("admin", path+"/force-publish?view=brief", `{"reason":"test override"}`, 200)), &ack))
		if ack.AcknowledgmentID != "" || ack.ConsumerServiceID != "" || ack.Response != "" || ack.PublicationReceipt == nil || !ack.ChangeSet.Forced || len(ack.PublishedContracts) != 1 {
			f.t.Fatal(ack)
		}
	})
}
