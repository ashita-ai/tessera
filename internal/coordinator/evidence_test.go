package coordinator_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestReleaseEvidenceExplainsExclusionsAndTraffic(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer, reader, control := impactService(t, st), impactService(t, st), impactService(t, st)
			initial, err := c.Publish(ctx, submission(producer, ordersHTTPv1))
			requireOK(t, err)
			const op = "GET /orders/{id}"
			iface := initial.Contracts[0].InterfaceID
			add := func(customer string, source domain.DependencySource, operation string, fields ...string) string {
				d := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: customer, OperationKey: operation, Source: source, UsedFields: fields}
				if source == domain.SourceStatic {
					d.CallSite = "client.go:32"
				}
				if source == domain.SourceDeclared {
					d.InterfaceID = iface
				}
				if source == domain.SourceOTLP {
					d.CallCount = 8
					d.LinkedServerSpans = 3
				}
				requireOK(t, st.UpsertDependency(ctx, d))
				return d.ID
			}
			add(reader, domain.SourceDeclared, op, "currency")
			add(reader, domain.SourceStatic, op)
			id := add(control, domain.SourceDeclared, op, "id")
			add(control, domain.SourceStatic, "*")
			add(control, domain.SourceOTLP, "GET /orders/private-id")
			for _, key := range []string{"GET /orders/private-id", "GET /orders/another-id", "GET /unmatched/private-id"} {
				requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: key, CallCount: 11}))
			}
			in := submission(producer, ordersHTTPv2BreakCurrency)
			compact, err := c.Check(ctx, in)
			requireOK(t, err)
			if compact.Evidence != nil {
				t.Fatal("unexpected evidence in default check")
			}
			in.IncludeEvidence = true
			check, err := c.Check(ctx, in)
			requireOK(t, err)
			if check.CheckToken != compact.CheckToken || len(check.AffectedServices) != 1 || check.AffectedServices[0].ServiceID != reader {
				t.Fatal("evidence changed the decision")
			}
			basis := check.Evidence
			if basis == nil || basis.Dependencies != 5 || len(basis.Rows) != 6 || basis.UnmatchedObservations != 1 || basis.OutsideScope != 0 {
				t.Fatalf("invalid basis %+v", basis)
			}
			raw, err := json.Marshal(basis)
			requireOK(t, err)
			if strings.Contains(string(raw), "private-id") || strings.Contains(string(raw), "another-id") {
				t.Fatal("concrete URLs leaked into evidence")
			}
			got := map[string]int{}
			for _, r := range basis.Rows {
				got[r.Disposition]++
				if r.Match != "unknown_operation" && (r.InterfaceID != iface || r.Operation != op) {
					t.Fatal(r)
				}
				switch r.Source {
				case "otlp":
					if r.LinkedServerSpans != 3 || r.UnconfirmedServerSpans != 0 {
						t.Fatal(r)
					}
					if r.Disposition != "projection_excluded" || r.DeclarationID != id || r.ObservedCalls != 8 || r.Match != "route_template" || !slices.Equal(r.ExcludedFields, []string{"currency"}) || !slices.Equal(r.UsedFields, []string{"id"}) {
						t.Fatal(r)
					}
				case "server":
					if r.LinkedServerSpans != 3 || r.UnconfirmedServerSpans != 19 {
						t.Fatal(r)
					}
					if r.Consumer != "" || r.ConsumerID != "" || r.ObservedCalls != 22 || r.LastObservedAt == nil || r.Disposition != "candidate_callers" {
						t.Fatal(r)
					}
				case "static":
					if r.CallSite != "client.go:32" || r.ObservedCalls != 0 {
						t.Fatal(r)
					}
				}
			}
			if got["narrowed_by_declaration"] != 1 || got["projection_excluded"] != 2 || got["review_required"] != 2 || got["candidate_callers"] != 1 {
				t.Fatal(got)
			}
			// The only prior release inputs that changed are live counters.
			add(control, domain.SourceOTLP, "GET /orders/private-id")
			in.CheckToken = check.CheckToken
			_, err = c.Publish(ctx, in)
			requireOK(t, err)
		})
	}
}
