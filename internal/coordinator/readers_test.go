package coordinator

import "testing"

func TestReaderCoverageCountsDistinctChecksPerCommit(t *testing.T) {
	proof := func(key string, commits ...string) Attestation {
		return Attestation{Statement: ConsumerCheck{VerificationKey: key, ConsumerCommits: commits}}
	}
	check := func(proofs ...Attestation) ReaderCoverage {
		r := ReaderCoverage{RequiredChecks: 2, Builds: []ReaderBuild{{Commit: "old"}, {Commit: "new"}}}
		r.countChecks(proofs)
		return r
	}
	r := check(proof("one", "old"), proof("two", "new"))
	if r.Status != "missing_commits" || r.Builds[0].SignedChecks != 1 || r.Builds[0].MissingKey != "two" || r.Builds[1].SignedChecks != 1 || r.Builds[1].MissingKey != "one" {
		t.Fatal(r)
	}
	r = check(proof("one", "old", "new"), proof("two"))
	if r.Status != "missing_commits" || r.Builds[0].MissingKey != "two" || r.Builds[1].MissingKey != "two" {
		t.Fatal(r)
	}
	r = check(proof("one", "old", "new"), proof("two", "new", "old", "extra"))
	if r.Status != "all_recorded" || r.Builds[0].SignedChecks != 2 || r.Builds[1].SignedChecks != 2 {
		t.Fatal(r)
	}
}

func TestArtifactCoverageRequiresEachCompleteSet(t *testing.T) {
	proof := func(key string, artifacts ...string) Attestation {
		return Attestation{Statement: ConsumerCheck{VerificationKey: key, ProducerArtifacts: artifacts}}
	}
	check := func(proofs ...Attestation) ReaderCoverage {
		r := ReaderCoverage{RequiredChecks: 2, Artifacts: &ArtifactCoverage{pins: []string{"api", "web"}}}
		r.countChecks(proofs)
		return r
	}
	r := check(proof("one", "api"), proof("two", "web"))
	if r.Status != "artifact_mismatch" || r.Artifacts.MatchingChecks != 0 || r.Artifacts.MissingKey != "one" || r.Artifacts.Missing != "web" {
		t.Fatal(r.Status, r.Artifacts)
	}
	r = check(proof("one", "api", "web"), proof("two", "api", "old"))
	if r.Status != "artifact_mismatch" || r.Artifacts.MatchingChecks != 1 || r.Artifacts.MissingKey != "two" || r.Artifacts.Unexpected != "old" {
		t.Fatal(r.Status, r.Artifacts)
	}
	r = check(proof("one", "api", "web"), proof("two", "api", "web"))
	if r.Status != "all_recorded" || r.Artifacts.MatchingChecks != 2 || r.Artifacts.MissingKey != "" {
		t.Fatal(r.Status, r.Artifacts)
	}
}
