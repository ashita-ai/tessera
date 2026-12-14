package coordinator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestUnreadableBaselineNeedsFullReview(t *testing.T) {
	for _, approve := range []bool{false, true} {
		name := "force without known callers"
		if approve {
			name = "consumer review"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
			requireOK(t, st.CreateService(ctx, &domain.Service{ID: "orders", Name: "orders"}))
			iface := &domain.ServiceInterface{ServiceID: "orders", Name: "public", Protocol: domain.ProtocolOpenAPI}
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
			old := &domain.Contract{InterfaceID: iface.ID, ServiceID: "orders", Version: "1.0.0", Protocol: iface.Protocol, RawSpec: legacy, SpecHash: engine.HashSpec(legacy)}
			requireOK(t, st.CreateContract(ctx, old))
			iface.ActiveContractID = old.ID
			requireOK(t, st.UpdateInterface(ctx, iface))
			if approve {
				requireOK(t, st.CreateService(ctx, &domain.Service{ID: "buyer", Name: "buyer"}))
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: "buyer", ProducerServiceID: "orders", OperationKey: "GET /orders", UsedFields: []string{"keep"}}))
			}
			invalid := submission("orders", legacy)
			invalid.Force, invalid.ForceReason = true, "attempt repair"
			if _, err := c.Publish(ctx, invalid); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("invalid candidate accepted: %v", err)
			}
			in := submission("orders", ordersHTTPv1)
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
			var contracts []domain.Contract
			id := result.ChangeSet.ID
			if approve {
				if len(result.ChangeSet.AffectedServices) != 1 {
					t.Fatal("missed consumer")
				}
				_, contracts, err = c.Acknowledge(ctx, id, "buyer", domain.AckApproved, "buyer", "tested replacement", nil)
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
			ids, _ := events[0].Payload["replaced_baselines"].(map[string]any)
			if ids["public"] != old.ID {
				t.Fatal("missing baseline in audit history")
			}
		})
	}
}
