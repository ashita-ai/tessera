package coordinator_test

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestStandingAgreement(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(st, reg, nil, false)
			producer, reader, other := impactService(t, st), impactService(t, st), impactService(t, st)
			base, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			iface := base.Contracts[0].InterfaceID
			dep := &domain.ServiceDependency{ConsumerServiceID: reader, ProducerServiceID: producer, InterfaceID: iface, OperationKey: "GET /orders/{id}", Source: domain.SourceDeclared, UsedFields: []string{"currency", "amount", "currency"}}
			requireOK(t, st.UpsertDependency(ctx, dep))
			id := dep.ID
			inspect := func() *coordinator.StandingAgreement {
				t.Helper()
				a, err := c.Agreement(ctx, id)
				requireOK(t, err)
				if !a.Valid(id) || a.Valid("wrong") || len(a.SHA256) != 64 {
					t.Fatal(a)
				}
				return a
			}
			first := inspect()
			if !slices.Equal(first.Terms.UsedFields, []string{"amount", "currency"}) || first.Terms.Condition != nil || first.Terms.ProducerID != producer || first.Terms.ConsumerID != reader || first.Terms.InterfaceID != iface {
				t.Fatal(first)
			}
			dep.UsedFields = []string{"amount", "currency"}
			dep.CallCount = 21
			requireOK(t, st.UpsertDependency(ctx, dep))
			if inspect().SHA256 != first.SHA256 {
				t.Fatal("field order, duplicates or traffic invalidated agreement")
			}
			dep.UsedFields = []string{}
			requireOK(t, st.UpsertDependency(ctx, dep))
			full := inspect()
			if full.SHA256 == first.SHA256 || len(full.Terms.UsedFields) > 0 {
				t.Fatal(full)
			}
			condition := func(trigger domain.ReleaseTrigger, key string) string {
				t.Helper()
				old, err := st.GetDependency(ctx, id)
				requireOK(t, err)
				rule := &domain.ReleaseCondition{ID: uuid.NewString(), Trigger: trigger, VerificationKey: key}
				_, err = st.SetReleaseCondition(ctx, id, old.UpdatedAt, rule)
				requireOK(t, err)
				return inspect().SHA256
			}
			operation := condition(domain.ReviewOperation, "")
			signed := condition(domain.SignedOperation, base64.StdEncoding.EncodeToString(make([]byte, 32)))
			replaced := condition(domain.SignedOperation, base64.StdEncoding.EncodeToString(make([]byte, 32)))
			if operation == full.SHA256 || signed == operation || replaced == signed {
				t.Fatal("did not detect new terms")
			}
			for _, owner := range []string{reader, producer} {
				svc, err := st.GetService(ctx, owner)
				requireOK(t, err)
				team := &domain.Team{Name: uuid.NewString(), Slug: uuid.NewString()}
				requireOK(t, st.CreateTeam(ctx, team))
				svc.OwnerTeamID = team.ID
				before := inspect().SHA256
				requireOK(t, st.UpdateService(ctx, svc))
				if inspect().SHA256 == before {
					t.Fatal("missed transfer", owner)
				}
			}
			for _, d := range []domain.ServiceDependency{
				{Source: domain.SourceDeclared, OperationKey: "*", InterfaceID: iface},
				{Source: domain.SourceDeclared, OperationKey: "GET /orders/{id}"},
				{Source: domain.SourceDeclared, OperationKey: "GET /absent", InterfaceID: iface},
				{Source: domain.SourceStatic, OperationKey: "GET /orders/{id}", InterfaceID: iface},
				{Source: domain.SourceOTLP, OperationKey: "GET /orders/{id}", InterfaceID: iface},
				{Source: domain.SourceDeclared, Status: domain.DepRejected, OperationKey: "GET /orders/{id}", InterfaceID: iface},
			} {
				d.ConsumerServiceID, d.ProducerServiceID = other, producer
				requireOK(t, st.UpsertDependency(ctx, &d))
				if a, err := c.Agreement(ctx, d.ID); err == nil || a != nil {
					t.Fatal("unexpected agreement", d, a)
				}
			}
		})
	}
}

func TestAgreementSnapshotAtGate(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			reader, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer reader.Close()
			writer, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer writer.Close()
			reg := engine.NewRegistry(openapi.New())
			c := coordinator.New(writer, reg, nil, false)
			producer, buyer := impactService(t, writer), impactService(t, writer)
			version, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			id := version.Contracts[0].ID
			dep := &domain.ServiceDependency{ConsumerServiceID: buyer, ProducerServiceID: producer, InterfaceID: version.Contracts[0].InterfaceID, OperationKey: "GET /orders/{id}", Source: domain.SourceDeclared}
			requireOK(t, writer.UpsertDependency(ctx, dep))
			old, err := c.Agreement(ctx, dep.ID)
			requireOK(t, err)
			from := coordinator.DeploymentBaselines{}
			overlap := coordinator.New(afterReceiptRead{reader, func() error {
				return writer.DeleteDependency(ctx, dep.ID)
			}}, reg, nil, false)
			status, err := overlap.ReleaseStatusFrom(ctx, id, from, dep.ID)
			requireOK(t, err)
			if status.AgreementDigests[dep.ID] != old.SHA256 {
				t.Fatal("mixed revisions", status)
			}
			if s, err := c.ReleaseStatusFrom(ctx, id, from, dep.ID); err == nil || s != nil || !strings.Contains(err.Error(), "declaration") {
				t.Fatal("lost agreement", s, err)
			}
			status, err = c.ReleaseStatus(ctx, id)
			requireOK(t, err)
			if !status.Current || status.AgreementDigests != nil {
				t.Fatal(status)
			}
		})
	}
}

// An upgrade must keep existing v1 pins usable. Compute this fixture using
// the literal compact JSON, independent of the Go encoder and registry.
func TestStandingAgreementWireFormat(t *testing.T) {
	const terms = `{"version":1,"declaration_id":"standing","producer_id":"orders","producer_team_id":"supply","producer_environment":"production","consumer_id":"mobile","consumer_team_id":"shop","consumer_environment":"sandbox","interface_id":"public","protocol":"openapi","operation":"GET /orders/{id}","used_fields":["amount","currency"],"pinned_version":"2","release_condition":{"id":"rule","trigger":"operation_change"}}`
	a := coordinator.StandingAgreement{SHA256: "b721b187a29a80d11b9eae936a0bb2902e874efc7483750ac364c4175e00d46d"}
	requireOK(t, json.Unmarshal([]byte(terms), &a.Terms))
	if !a.Valid("standing") {
		t.Fatal("lost previously saved agreement")
	}
	a.Terms.Condition.ID = "other"
	if a.Valid("standing") {
		t.Fatal("accepted altered review condition")
	}
	a.Terms.Condition.ID = "rule"
	a.Terms.UsedFields = nil
	if a.Valid("standing") {
		t.Fatal("accepted missing field scope")
	}
}
