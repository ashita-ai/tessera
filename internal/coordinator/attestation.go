package coordinator

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// ConsumerCheck is the exact statement signed by the consumer's test job.
// The CI job retains the report. Only its digest travels to Tessera.
// Keep the version, JSON tags and field order stable.
type ConsumerCheck struct {
	Type               string   `json:"type"`
	ChangeSetID        string   `json:"changeset_id,omitempty"`
	RolloutID          string   `json:"rollout_id,omitempty"`
	ConsumerID         string   `json:"consumer_id"`
	PreviousResponseID string   `json:"previous_response_id"`
	ProposalSHA256     string   `json:"proposal_sha256"`
	SubmissionSHA256   string   `json:"submission_sha256"`
	ReportSHA256       string   `json:"report_sha256"`
	VerificationKey    string   `json:"verification_key"`
	ConsumerCommits    []string `json:"consumer_commits,omitempty"`
	ProducerArtifacts  []string `json:"producer_artifacts,omitempty"`
}

type Attestation struct {
	Statement ConsumerCheck `json:"statement"`
	Signature string        `json:"signature"`
}

// Bind the signed assertion to the complete atomic submission. Strip IDs
// allocated only at publication. Exclude traffic counters and response
// metadata, which can change between the proposal and publication.
func submissionDigest(d ReleaseDocument, o Obligation) (string, error) {
	interfaces := slices.Clone(d.Interfaces)
	for i := range interfaces {
		interfaces[i].ContractID = ""
		if interfaces[i].BaselineContractID == "" {
			interfaces[i].ID = ""
		}
	}
	b, err := json.Marshal(struct {
		ServiceID, Environment, OwnerTeamID, CommitSHA, ConsumerTeamID string
		Interfaces                                                     []ReleaseInterface
		Requirements                                                   []domain.ReviewRequirement
	}{d.ServiceID, d.Environment, d.OwnerTeamID, d.CommitSHA, o.OwnerTeamID, interfaces, o.Requirements})
	if err != nil {
		return "", err
	}
	return checksum(b), nil
}

func requiredKeys(o Obligation) map[string]bool {
	keys := map[string]bool{}
	for _, req := range o.Requirements {
		if req.Trigger.Signed() {
			keys[req.VerificationKey] = true
		}
	}
	return keys
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(b) == s
}

// A consumer can have multiple versions deployed during a rollout. Keep
// the signed set bounded and canonical, and reject Git's null object ID.
func validateConsumerCommits(commits []string) error {
	if len(commits) > 32 {
		return domain.InvalidInput("at most 32 consumer commits may be attested together")
	}
	for i, sha := range commits {
		if len(sha) != 40 && len(sha) != 64 || strings.Trim(sha, "0") == "" {
			return domain.InvalidInput("provide a full nonzero Git hash for each consumer commit")
		}
		if _, err := hex.DecodeString(sha); err != nil || strings.ToLower(sha) != sha {
			return domain.InvalidInput("consumer commits must be lowercase hexadecimal")
		}
		if i > 0 && sha <= commits[i-1] {
			return domain.InvalidInput("signed consumer commits must be distinct and sorted")
		}
	}
	return nil
}

func consumerCheck(d ReleaseDocument, o Obligation, previous, proposal, report, key string, commits, artifacts []string) (ConsumerCheck, error) {
	if (d.ChangeSetID == "") != (d.Rollout != nil) || o.ConsumerID == "" || previous == "" || !validDigest(proposal) || !validDigest(report) || domain.VerificationKey(key) == nil {
		return ConsumerCheck{}, domain.InvalidInput("incomplete signed consumer check")
	}
	kind := "tessera.consumer-check.passed/v1"
	if len(commits) != 0 {
		if err := validateConsumerCommits(commits); err != nil {
			return ConsumerCheck{}, err
		}
		kind = "tessera.consumer-check.passed/v2"
	}
	var rollout string
	if d.Rollout != nil {
		kind, rollout = "tessera.rollout-check.passed/v1", d.ID
	}
	pins, err := ProducerArtifacts(artifacts)
	if err != nil {
		return ConsumerCheck{}, err
	}
	if len(pins) > 0 {
		kind = "tessera.consumer-check.passed/v3"
		if d.Rollout != nil {
			kind = "tessera.rollout-check.passed/v2"
		}
	}
	digest, err := submissionDigest(d, o)
	if err != nil {
		return ConsumerCheck{}, err
	}
	return ConsumerCheck{Type: kind, ConsumerCommits: commits, ProducerArtifacts: pins, ChangeSetID: d.ChangeSetID, RolloutID: rollout, ConsumerID: o.ConsumerID,
		PreviousResponseID: previous, ProposalSHA256: proposal, SubmissionSHA256: digest, ReportSHA256: report, VerificationKey: key}, nil
}

func (r ReleaseReceipt) proposalObligation(expected, consumer string) (Obligation, error) {
	raw, err := json.Marshal(r.Document)
	proposed := r.Document.Phase == "proposed" && r.Document.Rollout == nil || r.Document.Phase == "rollout" && r.Document.Rollout != nil
	if err != nil || r.Document.Version != 1 || r.ID == "" || r.Document.ID != r.ID || r.SHA256 != expected || checksum(raw) != expected || !proposed || r.Document.Decision != "pending" {
		return Obligation{}, fmt.Errorf("expected the original proposal and its independently retained digest")
	}
	for _, o := range r.Document.Obligations {
		if o.ConsumerID == consumer && o.Blocking && len(requiredKeys(o)) > 0 {
			return o, nil
		}
	}
	return Obligation{}, fmt.Errorf("the selected consumer has no signed condition for this proposal")
}

// Attest is offline. It signs a consumer's assertion of success, never
// submits an acknowledgment and never accepts a private key via HTTP.
func (r ReleaseReceipt) Attest(expected, consumer, previous, report string, key ed25519.PrivateKey, tested ...string) (*Attestation, error) {
	return r.AttestBuild(expected, consumer, previous, report, key, tested, nil)
}

// AttestBuild also binds the producer build outputs tested by the consumer.
// The signer obtains them from the test run, independently of the deployer.
func (r ReleaseReceipt) AttestBuild(expected, consumer, previous, report string, key ed25519.PrivateKey, tested, artifacts []string) (*Attestation, error) {
	o, err := r.proposalObligation(expected, consumer)
	if err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("expected an Ed25519 private key")
	}
	public := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	if !requiredKeys(o)[public] {
		return nil, fmt.Errorf("the selected consumer has no condition for this signing key")
	}
	commits := slices.Clone(tested)
	slices.Sort(commits)
	msg, err := consumerCheck(r.Document, o, previous, r.SHA256, report, public, commits, artifacts)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return &Attestation{Statement: msg, Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))}, nil
}

// VerifyChecks lets an owner verify every required signature offline
// before sending an approval that might immediately publish the change.
func (r ReleaseReceipt) VerifyChecks(expected, previous string, trusted []TrustedCheck, proofs []Attestation) error {
	if len(trusted) == 0 || len(trusted) != len(proofs) {
		return fmt.Errorf("provide a trusted key and report for each signed check")
	}
	o, err := r.proposalObligation(expected, trusted[0].ConsumerID)
	if err != nil {
		return err
	}
	if err := verifyChecks(r.Document, o, previous, expected, proofs); err != nil {
		return err
	}
	for i, pinned := range trusted {
		msg := proofs[i].Statement
		if pinned.ConsumerID != o.ConsumerID || pinned.VerificationKey != msg.VerificationKey || pinned.ReportSHA256 != msg.ReportSHA256 {
			return fmt.Errorf("check %d does not match the trusted consumer, key and report", i+1)
		}
		if err := pinned.checkBuilds(msg); err != nil {
			return err
		}
	}
	return nil
}

// Require exactly one assertion per distinct required key. An assertion on
// another revision, consumer, approval attempt or report cannot be reused.
func verifyChecks(d ReleaseDocument, o Obligation, previous, proposal string, proofs []Attestation) error {
	keys := requiredKeys(o)
	if len(keys) != len(proofs) {
		return domain.InvalidInput("approval requires one signed consumer check per required key")
	}
	for _, proof := range proofs {
		msg := proof.Statement
		if !keys[msg.VerificationKey] {
			return domain.InvalidInput("duplicate or unrecognized consumer verification key")
		}
		delete(keys, msg.VerificationKey)
		expected, err := consumerCheck(d, o, previous, proposal, msg.ReportSHA256, msg.VerificationKey, msg.ConsumerCommits, msg.ProducerArtifacts)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(msg, expected) {
			return domain.Conflict("ATTESTATION_STALE", "The signed check does not cover this proposal, consumer or previous response. Recheck the current review.")
		}
		payload, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		sig, err := base64.StdEncoding.Strict().DecodeString(proof.Signature)
		if err != nil || base64.StdEncoding.EncodeToString(sig) != proof.Signature || !ed25519.Verify(domain.VerificationKey(msg.VerificationKey), payload, sig) {
			return domain.InvalidInput("invalid consumer check signature")
		}
	}
	return nil
}

func (c *Coordinator) verifyResponse(ctx context.Context, cs *domain.ChangeSet, affected domain.AffectedService, previous string, proofs []Attestation) error {
	signed := slices.ContainsFunc(affected.Requirements, func(r domain.ReviewRequirement) bool { return r.Trigger.Signed() })
	if !signed && len(proofs) == 0 {
		return nil
	}
	if !signed {
		return domain.InvalidInput("this consumer does not require signed checks")
	}
	receipt, err := c.GetReceipt(ctx, store.ReleaseLookup{ChangeSetID: cs.ID, Phase: "proposed"})
	if err != nil {
		return err
	}
	for _, o := range receipt.Document.Obligations {
		if o.ConsumerID != affected.ServiceID {
			continue
		}
		if o.OwnerTeamID != affected.OwnerTeamID || !sameRequirements(o.Requirements, affected.Requirements) {
			break
		}
		return verifyChecks(receipt.Document, o, previous, receipt.SHA256, proofs)
	}
	return domain.Conflict("ATTESTATION_STALE", "The recorded proposal does not match the consumer's current obligations.")
}

func (d ReleaseDocument) verifyRecordedChecks(o Obligation) error {
	if len(o.Attestations) == 0 && len(requiredKeys(o)) == 0 {
		return nil
	}
	if d.Proposal == nil || o.ResponseEventID == "" || o.PreviousResponseID == "" {
		return domain.InvalidInput("missing signed consumer approval record")
	}
	return verifyChecks(d, o, o.PreviousResponseID, d.Proposal.SHA256, o.Attestations)
}
