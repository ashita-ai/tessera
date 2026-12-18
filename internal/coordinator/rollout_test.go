package coordinator_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/google/uuid"
)

func rolloutService(t *testing.T, st *sqlstore.SQLStore) (string, context.Context) {
	t.Helper()
	ctx := t.Context()
	team := &domain.Team{Name: uuid.NewString()}
	requireOK(t, st.CreateTeam(ctx, team))
	svc := &domain.Service{Name: uuid.NewString(), OwnerTeamID: team.ID}
	requireOK(t, st.CreateService(ctx, svc))
	key := &domain.APIKey{TeamID: team.ID, KeyHash: uuid.NewString(), Scopes: []string{"read", "write"}}
	requireOK(t, st.CreateAPIKey(ctx, key))
	return svc.ID, domain.WithPrincipal(ctx, domain.Principal{TeamID: team.ID, KeyID: key.ID})
}

type rollbackRollout struct{ store.Store }

func (s rollbackRollout) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	return s.Store.WithServiceTx(ctx, id, func(tx store.Store) error { return fn(rollbackRollout{tx}) })
}
func (s rollbackRollout) AppendRollout(ctx context.Context, r store.RolloutRecord) error {
	if err := s.Store.AppendRollout(ctx, r); err != nil {
		return err
	}
	return errors.New("failed after rollout insert")
}

func TestRolloutDirectReview(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(st, reg, nil, false)
			producer, p := rolloutService(t, st)
			billing, b := rolloutService(t, st)
			late, l := rolloutService(t, st)
			control, u := rolloutService(t, st)
			base, err := c.Publish(p, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			public, internal := base.Contracts[0], base.Contracts[1]
			declare := func(id, field string) *domain.ServiceDependency {
				t.Helper()
				dep := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: id, InterfaceID: public.InterfaceID, OperationKey: "GET /orders/{id}", Source: domain.SourceDeclared, UsedFields: []string{field}}
				requireOK(t, st.UpsertDependency(ctx, dep))
				return dep
			}
			declare(billing, "currency")
			declare(control, "id")
			mid, err := c.Publish(p, submission(producer, ordersHTTPv2BreakCurrency))
			requireOK(t, err)
			_, step, err := c.Acknowledge(b, mid.ChangeSet.ID, billing, domain.AckApproved, "billing", "", nil)
			requireOK(t, err)
			next, err := c.Publish(p, submission(producer, ordersHTTPv2BreakCurrency+"\nx-build: 3\n", ordersHTTPv1+"\nx-build: 3\n"))
			requireOK(t, err)
			id := next.Contracts[0].ID
			publication, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: id})
			requireOK(t, err)
			pins := coordinator.DeploymentBaselines{ContractIDs: []string{public.ID, internal.ID}}
			policy := coordinator.ReleasePolicy{SHA256: publication.SHA256, ContractID: id, Deployment: pins, Consumers: []string{billing}}
			if publication.Verify(policy) == nil {
				t.Fatal("ordinary receipt covered a skipped version")
			}
			preview, err := c.DeploymentTransition(ctx, id, pins)
			requireOK(t, err)
			request := coordinator.RolloutRequest{PublicationSHA256: publication.SHA256, ScopeSHA256: preview.ScopeSHA256, ExpectedReview: "none", From: pins.ContractIDs}
			for _, caller := range []context.Context{ctx, b, u} {
				if _, err := c.ProposeRollout(caller, id, request); !errors.Is(err, domain.ErrForbidden) {
					t.Fatalf("unexpected authority %v", err)
				}
			}
			review, err := c.ProposeRollout(p, id, request)
			requireOK(t, err)
			// Even an otherwise clean registry step must not bypass an
			// open direct review by omitting its pin on a sibling.
			checkRelease(t, c, next.Contracts[1].ID, "rollout_required")
			if len(review.Outstanding) != 1 || review.Outstanding[0] != billing || !review.ScopeCurrent || review.Verify(publication, policy, review.SHA256) == nil {
				t.Fatalf("reused earlier approval or required unrelated reader %+v", review)
			}
			if _, err := c.ProposeRollout(p, id, request); !errors.Is(err, domain.ErrConflict) {
				t.Fatal(err)
			}
			approve := coordinator.RolloutResponse{ProposalSHA256: review.Review.Proposal.SHA256, ConsumerID: billing, Previous: "none", Response: domain.AckApproved}
			admin, _ := domain.Caller(p)
			admin.Admin = true
			for _, caller := range []context.Context{ctx, p, l, domain.WithPrincipal(p, admin)} {
				if _, err := c.RespondRollout(caller, id, approve); !errors.Is(err, domain.ErrForbidden) {
					t.Fatalf("unexpected consumer authority %v", err)
				}
			}
			broken := coordinator.New(rollbackRollout{st}, reg, nil, false)
			if _, err := broken.RespondRollout(b, id, approve); err == nil || err.Error() != "failed after rollout insert" {
				t.Fatal(err)
			}
			events := func() int {
				all, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityType: "rollout", EntityID: review.Review.Proposal.ID, Limit: 100})
				requireOK(t, err)
				return len(all)
			}
			if events() != 1 {
				t.Fatal("transaction left audit event behind")
			}
			results := make(chan error, 2)
			for range 2 {
				go func() { _, err := c.RespondRollout(b, id, approve); results <- err }()
			}
			e1, e2 := <-results, <-results
			if e1 != nil {
				e1, e2 = e2, e1
			}
			if e1 != nil || !errors.Is(e2, domain.ErrConflict) || events() != 2 {
				t.Fatalf("concurrent approvals %v, %v", e1, e2)
			}
			live, err := c.CurrentRollout(ctx, next.Contracts[1].ID)
			requireOK(t, err)
			requireOK(t, live.Verify(publication, policy, live.SHA256))
			checked := policy
			checked.Sources = make(map[string]string)
			for _, iface := range publication.Document.Interfaces {
				checked.Sources[iface.Name] = iface.SourceSHA256
			}
			requireOK(t, live.Verify(publication, checked, live.SHA256))
			sibling := publication.Document.Interfaces[1].Name
			checked.Sources[sibling] = "changed"
			if live.Verify(publication, checked, live.SHA256) == nil {
				t.Fatal("accepted a changed sibling in the rollout")
			}
			delete(checked.Sources, sibling)
			if live.Review.Verify(publication, checked, live.SHA256) == nil {
				t.Fatal("accepted partial source verification in the saved review")
			}
			early, earlyDigest := live.Review.EventID(), live.SHA256
			wrong := policy
			wrong.Deployment.ContractIDs = []string{step[0].ID, internal.ID}
			if live.Verify(publication, wrong, live.SHA256) == nil || live.Verify(publication, policy, review.SHA256) == nil {
				t.Fatal("mismatched deployment or review")
			}
			block := approve
			block.Previous = live.Review.Decisions[0].ID
			block.Response = domain.AckBlocked
			live, err = c.RespondRollout(b, id, block)
			requireOK(t, err)
			checkRelease(t, c, id, "rollout_required")
			if len(live.Outstanding) != 1 || live.Verify(publication, policy, live.SHA256) == nil {
				t.Fatal("latest block ignored")
			}
			dep := declare(late, "currency")
			publicKey, private, err := ed25519.GenerateKey(rand.Reader)
			requireOK(t, err)
			key := base64.StdEncoding.EncodeToString(publicKey)
			_, err = st.SetReleaseCondition(ctx, dep.ID, dep.UpdatedAt, &domain.ReleaseCondition{ID: uuid.NewString(), Trigger: domain.SignedOperation, VerificationKey: key})
			requireOK(t, err)
			approve.Previous = live.Review.Decisions[0].ID
			if _, err := c.RespondRollout(b, id, approve); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("scope changed %v", err)
			}
			stale, err := c.CurrentRollout(ctx, id)
			requireOK(t, err)
			if stale.CallerChanges.Stable() || stale.CallerChanges.NewLinks != 1 || stale.CallerChanges.Example.ConsumerID != late {
				t.Fatal(stale.CallerChanges)
			}
			if stale.ScopeCurrent || stale.SHA256 != live.SHA256 || events() != 3 {
				t.Fatal("failed response changed the review")
			}
			sha := strings.Repeat("a", 40)
			other := strings.Repeat("9", 64)
			builds := []string{sha, other}
			coverage, err := c.ReaderCoverage(ctx, id, late, pins, builds)
			requireOK(t, err)
			if coverage.Status != "stale_rollout" || coverage.ReviewSHA256 != stale.SHA256 {
				t.Fatalf("stale scope credited: %+v", coverage)
			}
			request.ExpectedReview = live.SHA256
			if _, err := c.ProposeRollout(p, id, request); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("stale preview %v", err)
			}
			preview, err = c.DeploymentTransition(ctx, id, pins)
			requireOK(t, err)
			request.ScopeSHA256 = preview.ScopeSHA256
			replacement, err := c.ProposeRollout(p, id, request)
			requireOK(t, err)
			proposal := replacement.Review.Proposal
			if len(replacement.Outstanding) != 2 || len(replacement.Review.Decisions) != 0 {
				t.Fatal("old approvals survived")
			}
			if _, err := c.RespondRollout(b, id, approve); !errors.Is(err, domain.ErrConflict) {
				t.Fatal(err)
			}
			approve.ProposalSHA256 = proposal.SHA256
			approve.Previous = "none"
			_, err = c.RespondRollout(b, id, approve)
			requireOK(t, err)
			approve.ConsumerID = late
			if _, err := c.RespondRollout(l, id, approve); err == nil {
				t.Fatal("missing signed proof accepted")
			}
			coverage, err = c.ReaderCoverage(ctx, id, late, pins, builds)
			requireOK(t, err)
			if coverage.Status != "pending" || coverage.RequiredChecks != 1 || coverage.Builds[0].SignedChecks != 0 {
				t.Fatal(coverage)
			}
			report := strings.Repeat("9", 64)
			legacy, err := proposal.Attest(proposal.SHA256, late, "none", report, private, sha)
			requireOK(t, err)
			if legacy.Statement.Type != "tessera.rollout-check.passed/v1" {
				t.Fatal(legacy.Statement.Type)
			}
			artifacts := []string{"api=sha256:" + strings.Repeat("5", 64)}
			proof, err := proposal.AttestBuild(proposal.SHA256, late, "none", report, private, []string{sha}, artifacts)
			requireOK(t, err)
			if proof.Statement.Type != "tessera.rollout-check.passed/v2" || proof.Statement.RolloutID != proposal.ID || proof.Statement.ChangeSetID != "" {
				t.Fatal("signed for publication")
			}
			approve.Attestations = []coordinator.Attestation{*proof}
			final, err := c.RespondRollout(l, id, approve)
			requireOK(t, err)
			policy.TrustedChecks = []coordinator.TrustedCheck{{ConsumerID: late, VerificationKey: key, ReportSHA256: report, ConsumerCommits: []string{sha}, ProducerArtifacts: []string{"api=sha256:" + strings.Repeat("4", 64)}}}
			if err := final.Verify(publication, policy, final.SHA256); err == nil {
				t.Fatal("rollout verified for another image")
			}
			policy.TrustedChecks[0].ProducerArtifacts = artifacts
			requireOK(t, final.Verify(publication, policy, final.SHA256))
			coverage, err = c.ReaderCoverage(ctx, next.Contracts[1].ID, late, pins, builds)
			requireOK(t, err)
			if coverage.Status != "missing_commits" || coverage.ReviewSHA256 != final.SHA256 ||
				coverage.RolloutEventID != final.Review.EventID() || coverage.RequiredChecks != 1 ||
				coverage.Builds[0] != (coordinator.ReaderBuild{Commit: sha, SignedChecks: 1}) ||
				coverage.Builds[1] != (coordinator.ReaderBuild{Commit: other, MissingKey: key}) || builds[0] != sha {
				t.Fatal(coverage)
			}
			// The stream contains two proposals, an approval, a block and
			// a new round of responses. Resolve by exact event position.
			archive, err := c.RolloutAt(ctx, id, early)
			requireOK(t, err)
			if archive.SHA256 != earlyDigest || archive.EventID != early || len(archive.Review.Decisions) != 1 {
				t.Fatal("later decision appeared in archive")
			}
			initialPolicy := policy
			initialPolicy.TrustedChecks = nil
			requireOK(t, archive.Review.Verify(publication, initialPolicy, earlyDigest))
			if archive.Review.Verify(publication, policy, earlyDigest) == nil {
				t.Fatal("later signature attributed to earlier proposal")
			}
			for _, v := range []*coordinator.RolloutStatus{review, live, replacement, final} {
				at, err := c.RolloutAt(ctx, next.Contracts[1].ID, v.Review.EventID())
				requireOK(t, err)
				if at.SHA256 != v.SHA256 {
					t.Fatal("archive digest changed")
				}
				if ok := at.Review.Verify(publication, policy, at.SHA256) == nil; ok != (v == final) {
					t.Fatal("wrong historical decision")
				}
			}
			if _, err := c.RolloutAt(ctx, public.ID, early); !errors.Is(err, domain.ErrNotFound) {
				t.Fatal("cross-publication archive", err)
			}
			if _, err := c.RolloutAt(ctx, id, ""); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatal("accepted empty event", err)
			}
			raw, err := json.MarshalIndent(archive, "", "  ")
			requireOK(t, err)
			_, err = coordinator.DecodeRolloutArchive(raw)
			requireOK(t, err)
			for _, bad := range []string{
				strings.Replace(string(raw), early, "wrong-event", 1),
				strings.Replace(string(raw), "approved", "blocked", 1),
				strings.Replace(string(raw), "review_sha256", "REVIEW_SHA256", 1),
				`{"event_id":"extra",` + string(raw)[1:],
				`{"current":true,` + string(raw)[1:],
			} {
				if _, err := coordinator.DecodeRolloutArchive([]byte(bad)); err == nil {
					t.Fatal("ambiguous archive accepted")
				}
			}
			policy.TrustedChecks[0].ConsumerCommits = []string{strings.Repeat("b", 40)}
			if final.Verify(publication, policy, final.SHA256) == nil {
				t.Fatal("wrong reader revision")
			}
			original, err := c.GetReceipt(ctx, store.ReleaseLookup{ContractID: id})
			requireOK(t, err)
			if original.ReceiptRef != publication.ReceiptRef {
				t.Fatal("publication changed")
			}
			svc, err := st.GetService(ctx, late)
			requireOK(t, err)
			svc.OwnerTeamID = admin.TeamID
			requireOK(t, st.UpdateService(ctx, svc))
			moved, err := c.CurrentRollout(ctx, id)
			requireOK(t, err)
			if moved.ScopeCurrent {
				t.Fatal("transferred consumer kept approval")
			}
		})
	}
}
