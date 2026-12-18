package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func (f *releaseFixture) protect(dep domain.ServiceDependency, trigger string, key ed25519.PublicKey) domain.ServiceDependency {
	f.t.Helper()
	var id string
	if dep.ReleaseCondition != nil {
		id = dep.ReleaseCondition.ID
	}
	body := fmt.Sprintf(`{"trigger":%q,"verification_key":%q,"expected_updated_at":%q,"expected_condition_id":%q}`, trigger, base64.StdEncoding.EncodeToString(key), dep.UpdatedAt.Format(time.RFC3339Nano), id)
	var updated domain.ServiceDependency
	f.must(json.Unmarshal([]byte(f.post("consumer", "dependencies/"+dep.ID+"/release-condition", body, 200)), &updated))
	return updated
}

func TestUnsignedApprovalCannotSatisfySignedCondition(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		key, _, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		dep := f.protect(f.declareOrder(), "signed_operation_change", key)
		var proposal coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", "services/"+dep.ProducerServiceID+"/publish", releaseSchema("order(currency: String): String id: ID"), 202)), &proposal))
		path := "changesets/" + proposal.ChangeSet.ID + "/acknowledge"
		ack := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved","expected_acknowledgment_id":"none"}`, dep.ConsumerServiceID)
		f.post("consumer", path, ack, 400)
		acks, err := f.store.ListAcknowledgments(f.t.Context(), proposal.ChangeSet.ID)
		f.must(err)
		if len(acks) > 0 {
			f.t.Fatal("unsigned approval saved")
		}
	})
}

func TestProtectSignedConditionFromDowngrade(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		key, _, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		dep := f.declareOrder()
		path := "dependencies/" + dep.ID + "/release-condition"
		payload := func(trigger, expected, public string) string {
			return fmt.Sprintf(`{"trigger":%q,"expected_condition_id":%q,"expected_updated_at":%q,"verification_key":%q}`, trigger, expected, dep.UpdatedAt.Format(time.RFC3339Nano), public)
		}
		encoded := base64.StdEncoding.EncodeToString(key)
		f.post("consumer", path, payload("operation_change", "", encoded), 400)
		for _, invalid := range []string{"", "not-base64", encoded[:len(encoded)-4], encoded + "="} {
			f.post("consumer", path, payload("signed_operation_change", "", invalid), 400)
		}
		dep = f.protect(dep, "signed_operation_change", key)
		for _, trigger := range []string{"off", "operation_change"} {
			f.post("consumer", path, payload(trigger, "", ""), 409)
			f.post("consumer", path, payload(trigger, "stale", ""), 409)
		}
		f.post("producer", path, payload("off", dep.ReleaseCondition.ID, ""), 403)
		f.post("consumer", path, payload("off", dep.ReleaseCondition.ID, ""), 200)
	})
}

func TestSignedApprovalLifecycle(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t := f.t
		key, private, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		otherKey, otherPrivate, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		const report = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		const alternative = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		dep := f.protect(f.declareOrder(), "signed_operation_change", key)
		if dep.ReleaseCondition == nil || dep.ReleaseCondition.VerificationKey != base64.StdEncoding.EncodeToString(key) {
			t.Fatal(dep)
		}
		rulePath := "dependencies/" + dep.ID + "/release-condition"
		for _, payload := range []string{
			`{"trigger":"signed_operation_change"}`,
			`{"trigger":"signed_operation_change","verification_key":"not-a-public-key"}`,
			`{"trigger":"interface_change","verification_key":"ignored"}`,
		} {
			body := fmt.Sprintf(`{"expected_updated_at":%q,%s`, dep.UpdatedAt.Format(time.RFC3339Nano), payload[1:])
			f.post("consumer", rulePath, body, 400)
		}
		f.post("consumer", rulePath, fmt.Sprintf(`{"trigger":"off","expected_updated_at":%q}`, dep.UpdatedAt.Format(time.RFC3339Nano)), 409)
		var proposal coordinator.PublishResult
		publish := "services/" + dep.ProducerServiceID + "/publish"
		candidate := releaseSchema("order(currency: String): String id: ID")
		f.must(json.Unmarshal([]byte(f.post("producer", publish, candidate, 202)), &proposal))
		path := "changesets/" + proposal.ChangeSet.ID
		fetch := func(endpoint string) *coordinator.ReleaseReceipt {
			t.Helper()
			r, err := coordinator.DecodeReceipt([]byte(f.send("other", "GET", endpoint, "", 200)))
			f.must(err)
			return r
		}
		draft := fetch(path + "/release?phase=proposed")
		checkAction := func(previous string) {
			t.Helper()
			payload := fmt.Sprintf(`{"jsonrpc":"2.0","method":"tools/call","id":1,"params":{"name":"tessera_get_changeset","arguments":{"action_only":true,"changeset_id":%q}}}`, proposal.ChangeSet.ID)
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(payload))
			req.Header.Set("X-API-Key", f.secret+"consumer")
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			var response struct {
				Result struct {
					Structured struct {
						Next coordinator.ReviewAction `json:"next_action"`
					} `json:"structuredContent"`
				} `json:"result"`
			}
			f.must(json.Unmarshal(rec.Body.Bytes(), &response))
			a := response.Result.Structured.Next
			check := a.SignedCheck
			if a.Kind != "verify_signed_check" || a.ServiceID != dep.ConsumerServiceID || check == nil || check.Proposal == nil ||
				*check.Proposal != draft.ReceiptRef || check.PreviousResponseID != previous || len(check.VerificationKeys) != 1 || check.VerificationKeys[0] != dep.ReleaseCondition.VerificationKey {
				t.Fatalf("missing signing inputs: %+v", a)
			}
		}
		checkAction("none")
		sign := func(previous string) *coordinator.Attestation {
			t.Helper()
			a, err := draft.Attest(draft.SHA256, dep.ConsumerServiceID, previous, report, private)
			f.must(err)
			return a
		}
		for _, invalid := range []struct {
			digest, consumer, report string
			key                      ed25519.PrivateKey
		}{
			{draft.SHA256, dep.ConsumerServiceID, report, otherPrivate},
			{draft.SHA256, dep.ProducerServiceID, report, private},
			{draft.SHA256, dep.ConsumerServiceID, "", private},
			{alternative, dep.ConsumerServiceID, report, private},
		} {
			if _, err := draft.Attest(invalid.digest, invalid.consumer, "none", invalid.report, invalid.key); err == nil {
				t.Fatal("invalid signing input accepted")
			}
		}
		ack := func(role, previous string, response domain.AckResponse, status int, proofs ...coordinator.Attestation) string {
			t.Helper()
			in := coordinator.ConsumerResponse{ConsumerServiceID: dep.ConsumerServiceID, Response: response, ExpectedAcknowledgmentID: &previous, Attestations: proofs}
			b, err := json.Marshal(in)
			f.must(err)
			return f.post(role, path+"/acknowledge", string(b), status)
		}
		first := *sign("none")
		for _, role := range []string{"producer", "other", "admin"} {
			ack(role, "none", domain.AckApproved, 403, first)
		}
		ack("consumer", "none", domain.AckApproved, 400, first, first)
		ack("consumer", "none", domain.AckBlocked, 400, first)
		bad := first
		bad.Statement.ReportSHA256 = alternative
		ack("consumer", "none", domain.AckApproved, 400, bad)
		bad = first
		bad.Statement.VerificationKey = base64.StdEncoding.EncodeToString(otherKey)
		ack("consumer", "none", domain.AckApproved, 400, bad)
		bad = first
		bad.Statement.ConsumerID = "other"
		ack("consumer", "none", domain.AckApproved, 409, bad)
		bad = first
		bad.Statement.ChangeSetID = "other"
		ack("consumer", "none", domain.AckApproved, 409, bad)
		var migration, blocked coordinator.ResponseResult
		f.must(json.Unmarshal([]byte(ack("consumer", "none", domain.AckMigrating, 200)), &migration))
		checkAction(migration.AcknowledgmentID)
		f.must(json.Unmarshal([]byte(ack("consumer", migration.AcknowledgmentID, domain.AckBlocked, 200)), &blocked))
		previous := blocked.AcknowledgmentID
		ack("consumer", previous, domain.AckApproved, 409, first)
		sha := strings.Repeat("e", 40)
		signed, err := draft.Attest(draft.SHA256, dep.ConsumerServiceID, previous, report, private, sha)
		f.must(err)
		fresh := *signed
		bad = fresh
		bad.Statement.ConsumerCommits = []string{strings.Repeat("d", 40)}
		ack("consumer", previous, domain.AckApproved, 400, bad)
		bad.Statement.ConsumerCommits = nil
		ack("consumer", previous, domain.AckApproved, 409, bad)
		bad.Statement.Type = first.Statement.Type
		ack("consumer", previous, domain.AckApproved, 400, bad)
		var out coordinator.ResponseResult
		f.must(json.Unmarshal([]byte(ack("consumer", previous, domain.AckApproved, 200, fresh)), &out))
		if len(out.PublishedContracts) != 1 {
			t.Fatal("approval did not publish")
		}
		final := fetch(path + "/release")
		o := final.Document.Obligations[0]
		if len(o.Attestations) != 1 || !reflect.DeepEqual(o.Attestations[0], fresh) || o.PreviousResponseID != previous || !o.Satisfied {
			t.Fatal("missing signed evidence")
		}
		policy := coordinator.ReleasePolicy{SHA256: final.SHA256, ContractID: out.PublishedContracts[0].ID, RequireAuthenticated: true,
			TrustedChecks: []coordinator.TrustedCheck{{ConsumerID: o.ConsumerID, VerificationKey: dep.ReleaseCondition.VerificationKey, ReportSHA256: report}}}
		f.must(final.Verify(policy))
		policy.TrustedChecks[0].ConsumerCommits = []string{sha, strings.Repeat("a", 40)}
		if err := final.Verify(policy); err == nil || !strings.Contains(err.Error(), "does not cover consumer commit") {
			t.Fatalf("expected a hold while an untested revision is deployed: %v", err)
		}
		policy.TrustedChecks[0].ConsumerCommits = []string{sha}
		f.must(final.Verify(policy))
		policy.TrustedChecks[0].ReportSHA256 = alternative
		if final.Verify(policy) == nil {
			t.Fatal("wrong report accepted")
		}
		policy.TrustedChecks[0].ReportSHA256 = ""
		policy.TrustedChecks[0].VerificationKey = base64.StdEncoding.EncodeToString(otherKey)
		if final.Verify(policy) == nil {
			t.Fatal("wrong pinned public key accepted")
		}
	})
}

func TestSigningKeyRotationRequiresFreshReview(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		key, priv, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		dep := f.protect(f.declareOrder(), "signed_interface_change", key)
		var proposal coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", "services/"+dep.ProducerServiceID+"/publish", releaseSchema("order: String id(format: String): ID"), 202)), &proposal))
		path := "changesets/" + proposal.ChangeSet.ID
		original, err := coordinator.DecodeReceipt([]byte(f.send("consumer", "GET", path+"/release?phase=proposed", "", 200)))
		f.must(err)
		proof, err := original.Attest(original.SHA256, dep.ConsumerServiceID, "none", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", priv)
		f.must(err)
		other, _, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		updated := f.protect(dep, "signed_interface_change", other)
		if dep.ReleaseCondition.ID == updated.ReleaseCondition.ID {
			f.t.Fatal("key rotation reused the policy ID")
		}
		b, err := json.Marshal(map[string]any{"consumer_service_id": dep.ConsumerServiceID, "expected_acknowledgment_id": "none", "response": "approved", "attestations": []*coordinator.Attestation{proof}})
		f.must(err)
		f.post("consumer", path+"/acknowledge", string(b), 409)
		var refreshed struct {
			ChangeSet domain.ChangeSet `json:"changeset"`
		}
		f.must(json.Unmarshal([]byte(f.post("producer", path+"/refresh", "{}", 201)), &refreshed))
		f.post("consumer", "changesets/"+refreshed.ChangeSet.ID+"/acknowledge", string(b), 400)
	})
}
