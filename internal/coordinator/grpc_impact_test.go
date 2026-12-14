package coordinator_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

// The same message is written by the provider of Read and the client of Save.
// The reviewed consumers should follow the risky direction in each rollout.
func TestIntegerWideningReview(t *testing.T) {
	const spec = `syntax="proto3"; package shop;
	message Empty {}
	message Price { int32 cents = 1; string currency = 2; }
	service Prices { rpc Read(Empty) returns (Price); rpc Save(Price) returns (Empty); }`
	for _, tc := range []struct {
		mode                        domain.CompatibilityMode
		consumer, operation, advice string
	}{
		{domain.CompatBackward, "billing", "shop.Prices/Read", "Regenerate"},
		{domain.CompatForward, "admin", "shop.Prices/Save", "old 32-bit range"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, "sqlite://:memory:")
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(grpcengine.New()), nil, false)
			for _, id := range []string{"prices", "billing", "admin", "locale"} {
				requireOK(t, st.CreateService(ctx, &domain.Service{ID: id, Name: id}))
			}
			in := coordinator.PublishInput{ServiceID: "prices", Interfaces: []coordinator.InterfaceSubmission{{
				InterfaceName: "prices-grpc", Protocol: domain.ProtocolGRPC, CompatibilityMode: tc.mode, RawSpec: spec,
			}}}
			first, err := c.Publish(ctx, in)
			requireOK(t, err)
			for _, dep := range []struct{ id, method, field string }{
				{"billing", "Read", "cents"}, {"admin", "Save", "currency"}, {"locale", "Read", "currency"},
			} {
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
					ConsumerServiceID: dep.id, ProducerServiceID: "prices", OperationKey: "shop.Prices/" + dep.method,
					Source: domain.SourceDeclared, UsedFields: []string{dep.field},
				}))
			}
			in.Interfaces[0].RawSpec = strings.Replace(spec, "int32", "int64", 1)
			result, err := c.Publish(ctx, in)
			requireOK(t, err)
			if result.Action != "proposal_created" || result.ChangeSet == nil {
				t.Fatalf("widening bypassed review: %+v", result)
			}
			affected := result.ChangeSet.AffectedServices
			if len(affected) != 1 || affected[0].ServiceID != tc.consumer || !affected[0].Blocking {
				t.Fatalf("wrong review scope: %+v", affected)
			}
			steps := affected[0].MigrationSteps
			if len(steps) != 1 || steps[0].Operation != tc.operation || steps[0].Code != "GRPC_FIELD_INTEGER_WIDENED" || !strings.Contains(steps[0].Action, tc.advice) {
				t.Fatalf("wrong migration: %+v", steps)
			}
			active, err := st.GetActiveContract(ctx, first.Contracts[0].InterfaceID)
			requireOK(t, err)
			if active.RawSpec != spec {
				t.Fatal("wider integers were published without approval")
			}
		})
	}
}
