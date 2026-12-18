package coordinator

import (
	"context"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// ReaderCoverage explains the recorded assertions for one independently
// supplied set of builds. Only the deployment gate checks the deployer's
// trusted keys, reports and inventory.
type ReaderCoverage struct {
	Publication      ReceiptRef        `json:"publication"`
	ContractID       string            `json:"contract_id"`
	ConsumerID       string            `json:"consumer_id"`
	OwnerTeamID      string            `json:"owner_team_id,omitempty"`
	ReviewSHA256     string            `json:"review_sha256,omitempty"`
	RolloutEventID   string            `json:"rollout_event_id,omitempty"`
	OtherOutstanding int               `json:"other_outstanding,omitempty"`
	Status           string            `json:"status"`
	RequiredChecks   int               `json:"required_checks"`
	Builds           []ReaderBuild     `json:"builds"`
	Artifacts        *ArtifactCoverage `json:"producer_artifacts,omitempty"`
}

// Count complete sets per key. Never combine partial assertions from
// different test jobs into a claim that they tested one build together.
type ArtifactCoverage struct {
	Requested      int    `json:"requested"`
	MatchingChecks int    `json:"matching_checks"`
	MissingKey     string `json:"example_mismatched_key,omitempty"`
	Missing        string `json:"example_missing,omitempty"`
	Unexpected     string `json:"example_unexpected,omitempty"`
	pins           []string
}

type ReaderBuild struct {
	Commit       string `json:"commit"`
	SignedChecks int    `json:"signed_checks"`
	MissingKey   string `json:"example_missing_key,omitempty"`
}

// ReaderCoverage selects the applicable review and verifies the latest
// approval in one snapshot. Never borrow signatures from a publication
// once the producer has opened a direct review, even while it is pending.
func (c *Coordinator) ReaderCoverage(ctx context.Context, contract, consumer string, from DeploymentBaselines, commits []string, artifacts ...string) (*ReaderCoverage, error) {
	if contract == "" || consumer == "" || !from.Specified() || (len(commits) == 0 && len(artifacts) == 0) {
		return nil, domain.InvalidInput("Supply a contract, deployed baselines, consumer ID and consumer commits or producer artifacts.")
	}
	pins, err := ProducerArtifacts(artifacts)
	if err != nil {
		return nil, err
	}
	sorted := slices.Clone(commits)
	slices.Sort(sorted)
	if err := validateConsumerCommits(sorted); err != nil {
		return nil, err
	}
	return readSnapshot(ctx, c, func(tx *Coordinator) (*ReaderCoverage, error) {
		review, err := tx.deploymentReview(ctx, contract, from)
		if err != nil {
			return nil, err
		}
		pub := review.publication
		d := pub.Document
		var r *RolloutReview
		result := &ReaderCoverage{Publication: pub.ReceiptRef, ContractID: contract, ConsumerID: consumer, Status: "no_obligation", Builds: []ReaderBuild{}}
		if len(pins) > 0 {
			result.Artifacts = &ArtifactCoverage{Requested: len(pins), pins: pins}
		}
		for _, sha := range commits {
			result.Builds = append(result.Builds, ReaderBuild{Commit: sha})
		}
		if s := review.rollout; s != nil {
			r = &s.Review
			d = r.Proposal.Document
			result.ReviewSHA256, result.RolloutEventID = s.SHA256, r.EventID()
			if !s.ScopeCurrent {
				result.Status = "stale_rollout"
				return result, nil
			}
			for _, id := range s.Outstanding {
				if id != consumer {
					result.OtherOutstanding++
				}
			}
		} else if !review.status.Current {
			result.Status = "publication_held"
			return result, nil
		}
		for _, o := range d.Obligations {
			if o.ConsumerID != consumer || !o.Blocking {
				continue
			}
			result.OwnerTeamID = o.OwnerTeamID
			result.RequiredChecks = len(requiredKeys(o))
			if r != nil {
				a := r.decision(consumer)
				if a == nil {
					result.Status = "pending"
					return result, nil
				}
				if a.Response == domain.AckBlocked {
					result.Status = "blocked"
					return result, nil
				}
				o, err = r.approvedObligation(o)
				if err != nil {
					return nil, err
				}
			}
			result.countChecks(o.Attestations)
			break
		}
		return result, nil
	})
}

// Each required key must cover each supplied build. A union of all
// commits mentioned across different reports would overstate coverage.
func (r *ReaderCoverage) countChecks(proofs []Attestation) {
	if r.RequiredChecks == 0 {
		r.Status = "unsigned"
		return
	}
	r.Status = "all_recorded"
	if a := r.Artifacts; a != nil {
		for _, proof := range proofs {
			a.compare(proof.Statement)
		}
		if a.MatchingChecks != r.RequiredChecks {
			r.Status = "artifact_mismatch"
		}
	}
	for i := range r.Builds {
		build := &r.Builds[i]
		for _, proof := range proofs {
			msg := proof.Statement
			if slices.Contains(msg.ConsumerCommits, build.Commit) {
				build.SignedChecks++
			} else if build.MissingKey == "" {
				build.MissingKey = msg.VerificationKey
			}
		}
		if build.SignedChecks != r.RequiredChecks {
			r.Status = "missing_commits"
		}
	}
}

func (a *ArtifactCoverage) compare(msg ConsumerCheck) {
	if slices.Equal(a.pins, msg.ProducerArtifacts) {
		a.MatchingChecks++
		return
	}
	if a.MissingKey != "" {
		return
	}
	a.MissingKey = msg.VerificationKey
	for _, want := range a.pins {
		if !slices.Contains(msg.ProducerArtifacts, want) {
			a.Missing = want
			break
		}
	}
	for _, have := range msg.ProducerArtifacts {
		if !slices.Contains(a.pins, have) {
			a.Unexpected = have
			break
		}
	}
}
