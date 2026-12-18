package coordinator_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestPreviewAgainstFullCheck(t *testing.T) {
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, false)
			producer := impactService(t, st)
			pub, err := c.Publish(ctx, submission(producer, ordersHTTPv1, ordersHTTPv1))
			requireOK(t, err)
			rest, mirror := pub.Contracts[0], pub.Contracts[1]
			const op = "GET /orders/{id}"
			preview := func(field string) *coordinator.OperationPreview {
				t.Helper()
				p, err := c.PreviewOperation(ctx, producer, rest.InterfaceID, op, field, rest.ID)
				requireOK(t, err)
				return p
			}
			for _, q := range [][4]string{
				{"", op, "", ""}, {rest.InterfaceID, op, "", mirror.ID}, {rest.InterfaceID, "GET /orders/one", "", ""},
				{rest.InterfaceID, op, "Currency", ""}, {rest.InterfaceID, op, "curency", ""}, {rest.InterfaceID, "*", "", ""},
			} {
				if _, err := c.PreviewOperation(ctx, producer, q[0], q[1], q[2], q[3]); err == nil {
					t.Fatalf("accepted %v", q)
				}
			}
			before := preview("")
			if !before.Evidence.UnknownCallers || len(before.Affected) != 0 {
				t.Fatalf("missing gap: %+v", before)
			}
			declare := func(iface, name string) string {
				t.Helper()
				id := impactService(t, st)
				requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: id, InterfaceID: iface, Source: domain.SourceDeclared, OperationKey: op, UsedFields: []string{name}}))
				return id
			}
			declare(mirror.InterfaceID, "currency")
			requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/sensitive", CallCount: 18}))
			if p := preview("currency"); !slices.Equal(p.Gaps, []string{op}) || len(p.Affected) != 0 || len(p.Evidence.Rows) != 1 || p.Evidence.Rows[0].Match != "ambiguous_route" {
				t.Fatalf("wrong scope: %+v", p)
			}
			currency, id, typo := declare(rest.InterfaceID, "currency"), declare(rest.InterfaceID, "id"), declare(rest.InterfaceID, "cuurency")
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: id, InterfaceID: rest.InterfaceID, Source: domain.SourceOTLP, OperationKey: "GET /orders/sensitive", CallCount: 4}))
			ids := func(rows []domain.AffectedService) []string {
				var out []string
				for _, a := range rows {
					out = append(out, a.ServiceID)
				}
				slices.Sort(out)
				return out
			}
			check := func(spec string, field string, want ...string) {
				t.Helper()
				p := preview(field)
				edit := submission(producer, spec)
				edit.IncludeEvidence = true
				actual, err := c.Check(ctx, edit)
				requireOK(t, err)
				slices.Sort(want)
				if !slices.Equal(ids(p.Affected), want) || !slices.Equal(ids(actual.AffectedServices), want) || len(p.Gaps) > 0 || !slices.Equal(p.Gaps, actual.CoverageGaps) {
					t.Fatalf("preview %v full %v want %v", ids(p.Affected), ids(actual.AffectedServices), want)
				}
				if len(actual.Evidence.Rows) != len(p.Evidence.Rows) {
					t.Fatalf("evidence %v vs %v", p.Evidence.Rows, actual.Evidence.Rows)
				}
				for i, row := range p.Evidence.Rows {
					other := actual.Evidence.Rows[i]
					if row.Disposition != other.Disposition || row.DependencyID != other.DependencyID || row.Operation != op || row.ObservedCalls != other.ObservedCalls {
						t.Fatalf("row %v vs %v", row, other)
					}
				}
			}
			check(ordersHTTPv2BreakCurrency, "currency", currency, typo)
			check(strings.Replace(ordersHTTPv1, "/orders/{id}", "/new/{id}", 1), "", currency, id, typo)
		})
	}
}
