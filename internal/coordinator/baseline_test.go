package coordinator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestUnreadableBaselineNeedsFullReview(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name+"/force without known callers", func(t *testing.T) { testBaselineRepair(t, dsn, false) })
		t.Run(name+"/consumer review", func(t *testing.T) { testBaselineRepair(t, dsn, true) })
	}
}

func testBaselineRepair(t *testing.T, dsn string, approve bool) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, dsn)
	requireOK(t, err)
	defer st.Close()
	c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
	producer, consumer := uuid.NewString(), uuid.NewString()
	requireOK(t, st.CreateService(ctx, &domain.Service{ID: producer, Name: producer}))
	iface := &domain.ServiceInterface{ServiceID: producer, Name: "public", Protocol: domain.ProtocolOpenAPI}
	requireOK(t, st.CreateInterface(ctx, iface))
	// An earlier parser accepted an external reference without resolving it.
	const legacy = `openapi: 3.0.3
info: {title: Orders, version: "1"}
paths:
  /orders:
    get:
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema: {$ref: "./types.yaml#/Order"}
`
	old := &domain.Contract{InterfaceID: iface.ID, ServiceID: producer, Version: "1.0.0", Protocol: iface.Protocol, RawSpec: legacy, SpecHash: engine.HashSpec(legacy)}
	requireOK(t, st.CreateContract(ctx, old))
	iface.ActiveContractID = old.ID
	requireOK(t, st.UpdateInterface(ctx, iface))
	if approve {
		requireOK(t, st.CreateService(ctx, &domain.Service{ID: consumer, Name: consumer}))
		requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: consumer, ProducerServiceID: producer, OperationKey: "GET /orders", UsedFields: []string{"keep"}}))
	}
	invalid := submission(producer, legacy)
	invalid.Force, invalid.ForceReason = true, "attempt repair"
	if _, err := c.Publish(ctx, invalid); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid candidate accepted: %v", err)
	}
	in := submission(producer, ordersHTTPv1)
	in.Interfaces[0].CompatibilityMode = domain.CompatNone
	check, err := c.Check(ctx, in)
	requireOK(t, err)
	if check.SafeToShip || !check.RequiresProposal || check.ChangeType != domain.ChangeMajor || !strings.Contains(check.Summary, "unreadable") {
		t.Fatalf("unsafe repair verdict: %+v", check)
	}
	in.CheckToken = check.CheckToken
	result, err := c.Publish(ctx, in)
	requireOK(t, err)
	if result.ChangeSet == nil || result.ChangeSet.Changes[0].Diff.Changes[0].Code != "BASELINE_UNREADABLE" {
		t.Fatal("unsafe replacement")
	}
	active, err := st.GetActiveContract(ctx, iface.ID)
	requireOK(t, err)
	if active.ID != old.ID {
		t.Fatal("overwrote baseline before approval")
	}
	// Finish the review after a restart, using only the persisted proposal.
	requireOK(t, st.Close())
	st, err = sqlstore.Open(ctx, dsn)
	requireOK(t, err)
	defer st.Close()
	c = coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
	var contracts []domain.Contract
	id := result.ChangeSet.ID
	if approve {
		if len(result.ChangeSet.AffectedServices) != 1 {
			t.Fatal("missed consumer")
		}
		_, contracts, err = c.Acknowledge(ctx, id, consumer, domain.AckApproved, consumer, "tested replacement", nil)
	} else {
		_, contracts, err = c.ForcePublishChangeSet(ctx, id, "admin", "verified legacy baseline independently")
	}
	requireOK(t, err)
	if len(contracts) != 1 || contracts[0].Version != "2.0.0" {
		t.Fatal(contracts)
	}
	historic, err := st.GetContract(ctx, old.ID)
	requireOK(t, err)
	if historic.RawSpec != legacy || historic.Status != domain.ContractDeprecated {
		t.Fatal("lost original version")
	}
	events, err := st.ListAuditEvents(ctx, store.AuditFilter{EntityID: id})
	requireOK(t, err)
	if len(events) == 0 {
		t.Fatal("missing publication audit")
	}
	ids, _ := events[0].Payload["replaced_baselines"].(map[string]any)
	if ids["public"] != old.ID {
		t.Fatal("missing baseline in audit history")
	}
}
