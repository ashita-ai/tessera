package coordinator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// DecodeReceipt accepts Tessera's exported JSON with optional formatting.
// Reject duplicate keys, aliases, unknown fields and reordering instead of
// silently normalizing an ambiguous export before checking its digest.
func DecodeReceipt(raw []byte) (*ReleaseReceipt, error) {
	var compact bytes.Buffer
	var r ReleaseReceipt
	if json.Compact(&compact, raw) != nil || json.Unmarshal(raw, &r) != nil || r.Document.Version != 1 {
		return nil, fmt.Errorf("expected a complete version 1 release receipt")
	}
	encoded, err := json.Marshal(r)
	if err != nil || !bytes.Equal(compact.Bytes(), encoded) {
		return nil, fmt.Errorf("unexpected receipt encoding. Use the original JSON from Tessera")
	}
	b, err := json.Marshal(r.Document)
	if err != nil || r.ID == "" || r.ID != r.Document.ID || checksum(b) != r.SHA256 {
		return nil, fmt.Errorf("receipt identity or document checksum mismatch")
	}
	return &r, nil
}

// TrustedCheck pins a consumer key independently of the recorded condition.
type TrustedCheck struct {
	ConsumerID, VerificationKey, ReportSHA256 string
	ConsumerCommits                           []string
	ProducerArtifacts                         []string
}

// The signer may have tested more versions than are currently deployed.
// Every requested revision must appear under this particular key.
// The named outputs, in contrast, identify a single candidate build.
func (t TrustedCheck) checkBuilds(msg ConsumerCheck) error {
	pins, err := ProducerArtifacts(t.ProducerArtifacts)
	if err != nil {
		return err
	}
	if !slices.Equal(pins, msg.ProducerArtifacts) {
		return fmt.Errorf("producer artifacts for %q differ from the signed check. Supply the exact tested set with --require-producer-artifact", t.ConsumerID)
	}
	for _, sha := range t.ConsumerCommits {
		if !slices.Contains(msg.ConsumerCommits, sha) {
			return fmt.Errorf("signed check for %q does not cover consumer commit %q", t.ConsumerID, sha)
		}
	}
	return nil
}

// ReleasePolicy pins a deployment to an independently retained checksum.
// A receipt alone cannot establish the trustworthiness of its own issuer.
type ReleasePolicy struct {
	TrustedChecks                         []TrustedCheck
	SHA256, ContractID, CommitSHA         string
	Sources                               map[string]string
	RequireBaseline, RequireAuthenticated bool
	RequireProducerConfirmation           bool
	RequireBuildReview                    bool
	Consumers                             []string
	Deployment                            DeploymentBaselines
}

// A single receipt covers one atomic group. When the deployer supplies
// source digests, every member must match independently of argument order.
func (d ReleaseDocument) CheckSources(sources map[string]string) error {
	if sources == nil {
		return nil
	}
	if len(sources) == 0 || len(sources) != len(d.Interfaces) {
		return fmt.Errorf("expected a source digest for every interface")
	}
	seen := make(map[string]bool, len(sources))
	for _, i := range d.Interfaces {
		if i.Name == "" || seen[i.Name] || i.SourceSHA256 == "" || sources[i.Name] != i.SourceSHA256 {
			return fmt.Errorf("specification differs from the submitted input for %q", i.Name)
		}
		seen[i.Name] = true
	}
	return nil
}

// DeploymentBaselines comes from the deployer, independently of the registry.
type DeploymentBaselines struct {
	ContractIDs, InitialInterfaces []string
}

func (b DeploymentBaselines) Specified() bool {
	return len(b.ContractIDs)+len(b.InitialInterfaces) != 0
}

// CheckBaselines binds a review to the actual rollout step. A registry may
// have published several versions since the last successful deployment.
// Contract IDs are unique across interfaces. Never accept a partial set.
func (d ReleaseDocument) CheckBaselines(b DeploymentBaselines) error {
	ids := b.ContractIDs
	if !b.Specified() || len(ids)+len(b.InitialInterfaces) != len(d.Interfaces) {
		return fmt.Errorf("provide the deployed contract ID or initial interface name for every reviewed interface")
	}
	initial := make(map[string]bool, len(b.InitialInterfaces))
	for _, name := range b.InitialInterfaces {
		if name == "" || initial[name] {
			return fmt.Errorf("initial interface names must be nonempty and distinct")
		}
		initial[name] = true
	}
	deployed := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || deployed[id] {
			return fmt.Errorf("deployed contract IDs must be nonempty and distinct")
		}
		deployed[id] = true
	}
	if len(d.Evidence.UnreadableBaselines) > 0 {
		return fmt.Errorf("the review replaces an unreadable baseline")
	}
	for _, i := range d.Interfaces {
		if i.BaselineContractID == "" && i.BaselineVersion == "" && initial[i.Name] {
			delete(initial, i.Name)
			continue
		}
		if i.BaselineVersion == "" || !deployed[i.BaselineContractID] {
			return fmt.Errorf("review baseline for %q does not match the deployed contracts. Review the transition from the deployed version", i.Name)
		}
		delete(deployed, i.BaselineContractID)
	}
	return nil
}

func (r ReleaseReceipt) Verify(p ReleasePolicy) error {
	d := r.Document
	b, err := json.Marshal(d)
	if err != nil || d.Version != 1 || r.ID == "" || d.ID != r.ID || r.SHA256 != p.SHA256 || checksum(b) != p.SHA256 {
		return fmt.Errorf("release does not match the pinned receipt")
	}
	if d.Rollout != nil || d.Phase != "published" || (d.Decision != "automatic" && d.Decision != "approved") {
		return fmt.Errorf("expected a publication without override, got %s", d.Decision)
	}
	if p.RequireBuildReview {
		if !domain.FullGitCommit(p.CommitSHA) {
			return fmt.Errorf("build review requires --head or a full lowercase --commit")
		}
		p.RequireAuthenticated = true
		p.RequireBaseline = true
	}
	if p.CommitSHA != "" && p.CommitSHA != d.CommitSHA {
		return fmt.Errorf("publication does not match the expected commit")
	}
	if err := d.CheckSources(p.Sources); err != nil {
		return err
	}
	if len(d.CoverageGaps) > 0 || d.Evidence.UnknownCallers || d.Evidence.OmittedRows > 0 {
		return fmt.Errorf("publication has unresolved coverage gaps")
	}
	if p.RequireBaseline && len(d.Evidence.UnreadableBaselines) > 0 {
		return fmt.Errorf("publication replaces an unreadable baseline")
	}
	if p.Deployment.Specified() {
		if err := d.CheckBaselines(p.Deployment); err != nil {
			return err
		}
	}
	if p.RequireProducerConfirmation {
		if d.FinalizationToken == "" {
			return fmt.Errorf("publication lacks a separate producer confirmation")
		}
		p.RequireAuthenticated = true
	}
	if p.RequireAuthenticated {
		author := d.AuthenticatedBy
		if author == nil || author.KeyID == "" || author.TeamID == "" {
			return fmt.Errorf("missing authenticated publication")
		}
		if d.Decision == "approved" {
			author = d.ProposedBy
			if d.Proposal == nil || author == nil || author.KeyID == "" || author.TeamID == "" {
				return fmt.Errorf("missing authenticated proposal")
			}
		}
		if !author.Admin && (author.TeamID != d.OwnerTeamID || d.OwnerTeamID == "") {
			return fmt.Errorf("proposal does not match the producer team credential")
		}
	}
	found := false
	for _, i := range d.Interfaces {
		if p.RequireBaseline && (i.BaselineVersion == "" || i.BaselineContractID == "") {
			return fmt.Errorf("publication includes an initial contract")
		}
		if p.ContractID != "" && i.ContractID == p.ContractID {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("expected contract is absent from publication")
	}
	approved := []string{}
	held := false
	for _, o := range d.Obligations {
		if !o.Satisfied || !o.Response.Consents() || o.ResponseID == "" {
			if o.Blocking {
				return fmt.Errorf("consumer approval missing for %s", o.ConsumerID)
			}
			continue
		}
		if o.Response == domain.AckReady {
			if !o.Blocking || d.Decision != "approved" || d.FinalizationToken == "" {
				return fmt.Errorf("missing producer confirmation for %s", o.ConsumerID)
			}
			if p.RequireAuthenticated && (d.OwnerTeamID == "" || d.AuthenticatedBy.TeamID != d.OwnerTeamID) {
				return fmt.Errorf("publication does not match the producer team credential")
			}
			held = true
		}
		if p.RequireAuthenticated && (o.ResponseEventID == "" || o.AuthenticatedBy == nil || o.AuthenticatedBy.KeyID == "" || o.OwnerTeamID == "" || o.AuthenticatedBy.TeamID != o.OwnerTeamID) {
			return fmt.Errorf("missing consumer team credential for %s", o.ConsumerID)
		}
		if err := d.verifyRecordedChecks(o); err != nil {
			return err
		}
		approved = append(approved, o.ConsumerID)
	}
	if d.FinalizationToken != "" && !held {
		return fmt.Errorf("producer confirmation has no matching consumer request")
	}
	if p.RequireBuildReview {
		if err := d.verifyBuildReview(d.Obligations); err != nil {
			return err
		}
	}
	for _, trusted := range p.TrustedChecks {
		if err := trusted.verifyApproval(d.Obligations); err != nil {
			return err
		}
	}
	for _, id := range p.Consumers {
		if id == "" || !slices.Contains(approved, id) {
			return fmt.Errorf("required consumer %q did not approve this publication", id)
		}
	}
	return nil
}

// Call only after checking credentials and consent. A same-team service,
// inferred caller or approval for a sibling interface cannot stand in for
// a downstream team with its own condition on this interface.
func (d ReleaseDocument) verifyBuildReview(obligations []Obligation) error {
	covered := make(map[string]bool)
	for _, o := range obligations {
		if !o.Blocking || !o.Satisfied || !o.Response.Consents() || o.OwnerTeamID == "" || o.OwnerTeamID == d.OwnerTeamID {
			continue
		}
		for _, req := range o.Requirements {
			covered[req.InterfaceID] = true
		}
	}
	for _, i := range d.Interfaces {
		if !i.ReviewBuild {
			return fmt.Errorf("no implementation review requested for %q", i.Name)
		}
		if i.ID == "" || !covered[i.ID] {
			return fmt.Errorf("missing independent consumer approval of a build condition for %q", i.Name)
		}
	}
	return nil
}

func (t TrustedCheck) verifyApproval(obligations []Obligation) error {
	for _, o := range obligations {
		if o.ConsumerID != t.ConsumerID || !o.Satisfied || !o.Response.Consents() || o.ResponseID == "" {
			continue
		}
		for _, a := range o.Attestations {
			msg := a.Statement
			if msg.VerificationKey == t.VerificationKey && (t.ReportSHA256 == "" || msg.ReportSHA256 == t.ReportSHA256) {
				return t.checkBuilds(msg)
			}
		}
	}
	return fmt.Errorf("missing trusted consumer check for %q", t.ConsumerID)
}
