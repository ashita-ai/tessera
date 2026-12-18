package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestFinalizeSignedReview(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		pub, private, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		dep := f.protect(f.declareOrder(), "signed_operation_change", pub)
		var opened coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", "services/"+dep.ProducerServiceID+"/publish", releaseSchema("order(currency: String): String id: ID"), 202)), &opened))
		path := "changesets/" + opened.ChangeSet.ID
		final := path + "/finalize?view=brief"
		draft, err := coordinator.DecodeReceipt([]byte(f.send("consumer", "GET", path+"/release?phase=proposed", "", 200)))
		f.must(err)
		report := strings.Repeat("7", 64)
		sign := func(previous string) coordinator.Attestation {
			a, err := draft.Attest(draft.SHA256, dep.ConsumerServiceID, previous, report, private)
			f.must(err)
			return *a
		}
		respond := func(previous string, action domain.AckResponse, code int, proofs ...coordinator.Attestation) string {
			body, err := json.Marshal(coordinator.ConsumerResponse{Response: action, ConsumerServiceID: dep.ConsumerServiceID, ExpectedAcknowledgmentID: &previous, Attestations: proofs})
			f.must(err)
			ep := "/acknowledge"
			if len(proofs) > 0 {
				ep = "/approve-with-evidence"
			}
			output := f.post("consumer", path+ep+"?view=brief", string(body), code)
			if code != 200 {
				return ""
			}
			var ack coordinator.ResponseBrief
			f.must(json.Unmarshal([]byte(output), &ack))
			if ack.ChangeSet.Status != domain.ChangeSetPending || ack.PublicationReceipt != nil || ack.AcknowledgmentID == "" || ack.Response != action {
				f.t.Fatal(ack)
			}
			return ack.AcknowledgmentID
		}
		read := func(want string) string {
			var r coordinator.Review
			f.must(json.Unmarshal([]byte(f.send("producer", "GET", path, "", 200)), &r))
			if r.NextAction.Kind != want || (r.NextAction.FinalizationToken != "") != (want == "finalize") {
				f.t.Fatalf("want %s, got %+v", want, r.NextAction)
			}
			return r.NextAction.FinalizationToken
		}
		f.post("producer", final, `{"finalization_token":"bad"}`, 400)
		f.post("producer", final, fmt.Sprintf(`{"finalization_token":%q}`, draft.SHA256), 409)
		read("verify_signed_check")
		respond("none", domain.AckReady, 400)
		first := sign("none")
		ready := respond("none", domain.AckReady, 200, first)
		confirm := func(token string) string {
			return fmt.Sprintf(`{"finalization_token":%q,"actor":"untrusted actor"}`, token)
		}
		old := confirm(read("finalize"))
		for _, role := range []string{"consumer", "other"} {
			f.post(role, final, old, 403)
		}
		blocked := respond(ready, domain.AckBlocked, 200)
		read("resolve_block")
		f.post("producer", final, old, 409)
		respond(blocked, domain.AckReady, 409, first)
		latest := respond(blocked, domain.AckReady, 200, sign(blocked))
		next := read("finalize")
		f.post("producer", final, old, 409)
		var result coordinator.ResponseBrief
		f.must(json.Unmarshal([]byte(f.post("producer", final, confirm(next), 200)), &result))
		f.post("producer", final, confirm(next), 409)
		doc, err := coordinator.DecodeReceipt([]byte(f.send("other", "GET", path+"/release", "", 200)))
		f.must(err)
		if result.PublicationReceipt == nil || *result.PublicationReceipt != doc.ReceiptRef || len(result.PublishedContracts) != 1 || result.AcknowledgmentID != "" {
			f.t.Fatal(result)
		}
		d := doc.Document
		if d.FinalizationToken != next || d.AuthenticatedBy == nil || d.AuthenticatedBy.KeyID != f.keys["producer"].ID || len(d.Obligations) != 1 {
			f.t.Fatal(d)
		}
		o := d.Obligations[0]
		if o.Response != domain.AckReady || o.AuthenticatedBy == nil || o.AuthenticatedBy.KeyID != f.keys["consumer"].ID || o.ResponseID != latest || o.PreviousResponseID != blocked || o.ResponseEventID == "" {
			f.t.Fatal(o)
		}
		policy := coordinator.ReleasePolicy{RequireAuthenticated: true, SHA256: doc.SHA256, ContractID: result.PublishedContracts[0].ID, Consumers: []string{dep.ConsumerServiceID},
			TrustedChecks: []coordinator.TrustedCheck{{ConsumerID: dep.ConsumerServiceID, VerificationKey: base64.StdEncoding.EncodeToString(pub), ReportSHA256: report}}}
		f.must(doc.Verify(policy))
		policy.RequireAuthenticated = false
		policy.RequireProducerConfirmation = true
		f.must(doc.Verify(policy))
		policy.TrustedChecks[0].ReportSHA256 = strings.Repeat("c", 64)
		if err := doc.Verify(policy); err == nil {
			f.t.Fatal("accepted wrong report")
		}
	})
}
