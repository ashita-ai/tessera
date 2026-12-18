package coordinator_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestSignedAtomicSubmission(t *testing.T) {
	// Two independent jobs cover three conditions. One proof per key,
	// including when two conditions share the same CI job.
	keys := make([]ed25519.PrivateKey, 2)
	trust := make([]coordinator.TrustedCheck, 2)
	for i := range keys {
		pub, private, err := ed25519.GenerateKey(rand.Reader)
		requireOK(t, err)
		keys[i] = private
		trust[i] = coordinator.TrustedCheck{ConsumerID: "checkout", VerificationKey: base64.StdEncoding.EncodeToString(pub), ReportSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte{byte(i)}))}
	}
	o := coordinator.Obligation{ConsumerID: "checkout", OwnerTeamID: "buyers", Blocking: true}
	for i, op := range []string{"Query.book", "Query.price", "Query.cover"} {
		o.Requirements = append(o.Requirements, domain.ReviewRequirement{
			ReleaseCondition: domain.ReleaseCondition{Trigger: domain.SignedOperation, ID: op, VerificationKey: trust[i%2].VerificationKey},
			Operation:        op, InterfaceID: "public",
		})
	}
	seal := func(d coordinator.ReleaseDocument) coordinator.ReleaseReceipt {
		t.Helper()
		b, err := json.Marshal(d)
		requireOK(t, err)
		return coordinator.ReleaseReceipt{ReceiptRef: coordinator.ReceiptRef{ID: d.ID, SHA256: fmt.Sprintf("%x", sha256.Sum256(b))}, Document: d}
	}
	proposal := seal(coordinator.ReleaseDocument{
		Version: 1, ID: "proposal", ChangeSetID: "review", Decision: "pending", Phase: "proposed", ServiceID: "catalog", OwnerTeamID: "library", Environment: "test", CommitSHA: "v2",
		Interfaces: []coordinator.ReleaseInterface{
			{ID: "public", Name: "catalog", Version: "1.1.0", BaselineContractID: "v1", BaselineVersion: "1.0.0", SourceSHA256: strings.Repeat("1", 64)},
			{Name: "secondary", Version: "1.0.0", SourceSHA256: strings.Repeat("2", 64)},
		},
		Obligations: []coordinator.Obligation{o},
	})
	proofs := make([]coordinator.Attestation, len(keys))
	for i, key := range keys {
		proof, err := proposal.Attest(proposal.SHA256, "checkout", "blocked", trust[i].ReportSHA256, key)
		requireOK(t, err)
		proofs[i] = *proof
	}
	requireOK(t, proposal.VerifyChecks(proposal.SHA256, "blocked", trust, proofs))
	t.Run("each trusted key must cover the deployed readers", func(t *testing.T) {
		a, b := strings.Repeat("1", 40), strings.Repeat("2", 40)
		pins := append([]coordinator.TrustedCheck(nil), trust...)
		signed := append([]coordinator.Attestation(nil), proofs...)
		sign := func(i int, commits ...string) {
			proof, err := proposal.Attest(proposal.SHA256, "checkout", "blocked", pins[i].ReportSHA256, keys[i], commits...)
			requireOK(t, err)
			signed[i] = *proof
		}
		check := func() error { return proposal.VerifyChecks(proposal.SHA256, "blocked", pins, signed) }
		pins[0].ConsumerCommits, pins[1].ConsumerCommits = []string{a, b}, []string{a}
		sign(0, b, a)
		sign(1, a)
		requireOK(t, check())
		pins[1].ConsumerCommits = []string{a, b}
		if check() == nil {
			t.Fatal("another key covered the untested commit")
		}
		sign(1, a, b)
		requireOK(t, check())
		signed[1].Statement.ConsumerCommits = []string{b, a}
		if check() == nil {
			t.Fatal("accepted noncanonical consumer commits")
		}
		if _, err := proposal.Attest(proposal.SHA256, "checkout", "blocked", pins[0].ReportSHA256, keys[0], make([]string, 33)...); err == nil || !strings.Contains(err.Error(), "32") {
			t.Fatalf("expected commit limit, got %v", err)
		}
	})
	for _, bad := range [][]coordinator.Attestation{nil, proofs[:1], {proofs[0], proofs[0]}, {proofs[1], proofs[0]}} {
		if proposal.VerifyChecks(proposal.SHA256, "blocked", trust[:len(bad)], bad) == nil {
			t.Fatal("accepted missing, duplicate or mispaired signature")
		}
	}
	// Publication assigns IDs to contracts and the new interface. Observed
	// traffic may also change without a change in the required approvals.
	p := proposal.Document
	p.ID, p.Phase, p.Decision, p.Proposal = "publication", "published", "approved", &proposal.ReceiptRef
	p.Interfaces[0].ContractID = "contract"
	p.Interfaces[1].ID, p.Interfaces[1].ContractID = "new", "secondary"
	p.Evidence.HasObservedTraffic = true
	o.Response, o.Satisfied, o.ResponseID, o.ResponseEventID = domain.AckApproved, true, "approval", "record"
	o.PreviousResponseID, o.Attestations = "blocked", proofs
	p.Obligations = []coordinator.Obligation{o}
	published := seal(p)
	policy := coordinator.ReleasePolicy{ContractID: "contract", SHA256: published.SHA256, TrustedChecks: trust}
	requireOK(t, published.Verify(policy))
	raw, err := json.Marshal(published)
	requireOK(t, err)
	for name, edit := range map[string]func(*coordinator.ReleaseDocument){
		"owner":               func(d *coordinator.ReleaseDocument) { d.OwnerTeamID = "another" },
		"consumer team":       func(d *coordinator.ReleaseDocument) { d.Obligations[0].OwnerTeamID = "another" },
		"service":             func(d *coordinator.ReleaseDocument) { d.ServiceID = "another" },
		"commit":              func(d *coordinator.ReleaseDocument) { d.CommitSHA = "v3" },
		"environment":         func(d *coordinator.ReleaseDocument) { d.Environment = "production" },
		"secondary interface": func(d *coordinator.ReleaseDocument) { d.Interfaces[1].SourceSHA256 = strings.Repeat("3", 64) },
		"prior baseline":      func(d *coordinator.ReleaseDocument) { d.Interfaces[0].BaselineContractID = "replacement" },
		"condition":           func(d *coordinator.ReleaseDocument) { d.Obligations[0].Requirements[0].Operation = "Query.other" },
		"earlier response":    func(d *coordinator.ReleaseDocument) { d.Obligations[0].PreviousResponseID = "none" },
		"signature":           func(d *coordinator.ReleaseDocument) { d.Obligations[0].Attestations[1].Signature = "invalid" },
		"deleted proofs": func(d *coordinator.ReleaseDocument) {
			d.Obligations[0].Attestations = nil
			d.Obligations[0].Requirements = nil
		},
		"override": func(d *coordinator.ReleaseDocument) { d.Decision = "overridden" },
	} {
		t.Run(name, func(t *testing.T) {
			r, err := coordinator.DecodeReceipt(raw)
			requireOK(t, err)
			edit(&r.Document)
			// Even supplying the altered document's matching checksum
			// must not satisfy the independently pinned key and report.
			changed := seal(r.Document)
			recalculated := policy
			recalculated.SHA256 = changed.SHA256
			if err := changed.Verify(recalculated); err == nil {
				t.Fatal("accepted changed release")
			}
		})
	}
}
