package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func buildCandidate(commit string) string {
	return fmt.Sprintf(`{"review_build":true,"commit_sha":%q,`, commit) + releaseSchema(initialFields)[1:]
}

func TestBuildReviewWithUnchangedContract(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t := f.t
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		f.must(err)
		dep := f.protect(f.declareOrder(), "signed_operation_change", pub)
		base := "services/" + dep.ProducerServiceID
		first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
		for _, bad := range []string{"", first[:12], strings.ToUpper(first), strings.Repeat("0", 40)} {
			f.post("producer", base+"/check", buildCandidate(bad), 400)
		}
		f.post("producer", base+"/check", strings.Replace(buildCandidate(first), `"api"`, `"new"`, 1), 400)
		normal := strings.Replace(buildCandidate(first), `"review_build":true,`, "", 1)
		if got := f.post("producer", base+"/publish", normal, 200); !strings.Contains(got, "no_change") {
			t.Fatal(got)
		}
		var checked coordinator.CheckResult
		f.must(json.Unmarshal([]byte(f.post("producer", base+"/check", buildCandidate(first), 200)), &checked))
		if checked.SafeToShip || !checked.RequiresProposal || checked.ReviewedCommit != first || checked.CheckToken == "" || len(checked.AffectedServices) != 1 || checked.AffectedServices[0].ServiceID != dep.ConsumerServiceID || checked.ChangeType != domain.ChangePatch {
			t.Fatal(checked)
		}
		ch := checked.Changes[0]
		if ch.Diff.IsBreaking || ch.Diff.InfoCount != 1 || ch.Diff.Changes[0].Code != "IMPLEMENTATION_REVIEW" || ch.Diff.Changes[0].NewValue != first || ch.CurrentVersion == ch.ProposedVersion {
			t.Fatal(ch)
		}
		pinned := func(s string) string { return fmt.Sprintf(`{"check_token":%q,`, checked.CheckToken) + s[1:] }
		for _, changed := range []string{normal, buildCandidate(second)} {
			if out := f.post("producer", base+"/publish", pinned(changed), 409); !strings.Contains(out, "CHECK_STALE") {
				t.Fatal(out)
			}
		}
		open := func(payload string) (string, *coordinator.ReleaseReceipt) {
			t.Helper()
			var r coordinator.PublishResult
			f.must(json.Unmarshal([]byte(f.post("producer", base+"/publish", payload, 202)), &r))
			path := "changesets/" + r.ChangeSet.ID
			draft, err := coordinator.DecodeReceipt([]byte(f.send("consumer", "GET", path+"/release?phase=proposed", "", 200)))
			f.must(err)
			if !draft.Document.Interfaces[0].ReviewBuild || len(draft.Document.Obligations) != 1 {
				t.Fatal(draft.Document)
			}
			return path, draft
		}
		path, draft := open(pinned(buildCandidate(first)))
		if out := f.post("producer", base+"/publish", pinned(buildCandidate(first)), 200); !strings.Contains(out, "proposal_existing") {
			t.Fatal(out)
		}
		other, otherDraft := open(buildCandidate(second))
		if draft.Document.CommitSHA != first || otherDraft.Document.CommitSHA != second || path == other {
			t.Fatal("different builds reused the same review")
		}
		proof, err := draft.Attest(draft.SHA256, dep.ConsumerServiceID, "none", strings.Repeat("c", 64), key)
		f.must(err)
		previous := "none"
		body, err := json.Marshal(coordinator.ConsumerResponse{ConsumerServiceID: dep.ConsumerServiceID, ExpectedAcknowledgmentID: &previous, Response: domain.AckReady, Attestations: []coordinator.Attestation{*proof}})
		f.must(err)
		if out := f.post("consumer", other+"/approve-with-evidence", string(body), 409); !strings.Contains(out, "ATTESTATION_STALE") {
			t.Fatal(out)
		}
		f.post("consumer", path+"/approve-with-evidence", string(body), 200)
		var review coordinator.Review
		f.must(json.Unmarshal([]byte(f.send("producer", "GET", path, "", 200)), &review))
		if review.NextAction.Kind != "finalize" {
			t.Fatal(review.NextAction)
		}
		f.post("producer", path+"/finalize", fmt.Sprintf(`{"finalization_token":%q}`, review.NextAction.FinalizationToken), 200)
		final, err := coordinator.DecodeReceipt([]byte(f.send("consumer", "GET", path+"/release", "", 200)))
		f.must(err)
		v := final.Document.Interfaces[0]
		if !v.ReviewBuild || final.Document.CommitSHA != first || v.SourceSHA256 != checked.CheckedInterfaces[0].BaselineSourceSHA256 {
			t.Fatal(v)
		}
		policy := coordinator.ReleasePolicy{SHA256: final.SHA256, ContractID: v.ContractID, RequireBuildReview: true, RequireProducerConfirmation: true}
		if err := final.Verify(policy); err == nil {
			t.Fatal("missing producer pin")
		}
		policy.CommitSHA = second
		if err := final.Verify(policy); err == nil {
			t.Fatal("wrong producer pin")
		}
		policy.CommitSHA = first
		f.must(final.Verify(policy))
		var live coordinator.ReleaseStatus
		f.must(json.Unmarshal([]byte(f.send("producer", "GET", "contracts/"+v.ContractID+"/release-status", "", 200)), &live))
		if !live.Current || !live.Reassessed || live.Required != 1 || len(live.Holds) != 0 {
			t.Fatal(live)
		}
		if out := f.post("producer", base+"/publish", buildCandidate(first), 200); !strings.Contains(out, "no_change") {
			t.Fatal(out)
		}
		if out := f.post("producer", other+"/rebase/preview", "{}", 409); !strings.Contains(out, "BUILD_REVIEW_STALE") {
			t.Fatal(out)
		}
	})
}

func TestBuildReviewMCP(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		dep := f.condition(f.declareOrder(), "operation_change")
		commit := strings.Repeat("e", 64)
		payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_check_contract","arguments":{"service":%q,"interface_name":"api","protocol":"graphql","raw_spec":"type Query { %s }","review_commit":%q,"summary_only":true}}}`, dep.ProducerServiceID, initialFields, commit)
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(payload))
		req.Header.Set("X-API-Key", f.secret+"consumer")
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		var reply struct {
			Result struct {
				Structured coordinator.CheckBrief `json:"structuredContent"`
			} `json:"result"`
		}
		f.must(json.Unmarshal(rec.Body.Bytes(), &reply))
		b := reply.Result.Structured
		if !b.Proposal || b.Safe || b.ReviewedCommit != commit || b.Token == "" || strings.Contains(rec.Body.String(), "type Query") {
			f.t.Fatal(rec.Body.String())
		}
	})
}
