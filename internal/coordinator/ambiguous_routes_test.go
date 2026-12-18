package coordinator_test

import (
	"slices"
	"strings"
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func TestImpactAmbiguousHTTPTrace(t *testing.T) {
	const first, second = "GET /orders/{id}", "GET /orders/{orderId}"
	rename := func(spec string) string {
		return strings.Replace(spec, "{id}", "{orderId}", 1)
	}
	for name, dsn := range testDatabases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			requireOK(t, err)
			defer st.Close()
			c := coordinator.New(st, engine.NewRegistry(openapi.New()), nil, true)
			producer, consumer := impactService(t, st), impactService(t, st)
			published, err := c.Publish(ctx, submission(producer, ordersHTTPv1, rename(ordersHTTPv1)))
			requireOK(t, err)
			onlySecond := submission(producer, rename(ordersHTTPv2BreakCurrency))
			onlySecond.Interfaces[0].InterfaceName = "internal"
			both := submission(producer, ordersHTTPv2BreakCurrency, rename(ordersHTTPv2BreakCurrency))

			// A declaration on the public route cannot account for server
			// traffic that may be using the internal interface.
			requireOK(t, st.UpsertDependency(ctx, &domain.ServiceDependency{
				ConsumerServiceID: consumer, ProducerServiceID: producer, Source: domain.SourceDeclared,
				InterfaceID: published.Contracts[0].InterfaceID, OperationKey: first,
			}))
			requireOK(t, st.RecordObservedOperation(ctx, &domain.ObservedOperation{
				ServiceID: producer, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /orders/7", CallCount: 1,
			}))
			gap, err := c.Check(ctx, onlySecond)
			requireOK(t, err)
			if gap.SafeToShip || !slices.Equal(gap.CoverageGaps, []string{second}) {
				t.Errorf("unattributed traffic on a tied route escaped review: %+v", gap.CoverageGaps)
			}

			rx := topology.NewOTLPReceiver(st)
			resource := func(id string, span *tracepb.Span) *tracepb.ResourceSpans {
				t.Helper()
				svc, err := st.GetService(ctx, id)
				requireOK(t, err)
				return &tracepb.ResourceSpans{
					Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
						Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: svc.Name}},
					}}},
					ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
				}
			}
			for i, path := range []string{"GET /orders/42", "GET /orders/43"} {
				parent := []byte{1, 2, 3, 4, 5, 6, 7, byte(i)}
				_, err := rx.IngestRequest(ctx, &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{
					resource(consumer, &tracepb.Span{Kind: tracepb.Span_SPAN_KIND_CLIENT, SpanId: parent, Name: "GET"}),
					resource(producer, &tracepb.Span{Kind: tracepb.Span_SPAN_KIND_SERVER, ParentSpanId: parent, SpanId: []byte{2, 2, 3, 4, 5, 6, 7, byte(i)}, Name: path}),
				}})
				requireOK(t, err)
			}
			rows, err := st.ListDependencies(ctx, consumer, producer)
			requireOK(t, err)
			requireOK(t, topology.AnnotateDeclarations(ctx, st, rows))
			if len(rows) != 2 || rows[0].CallCount != 2 || rows[0].OperationKey != "GET /orders/{}" || rows[0].DeclarationID != "" || rows[0].PromotionIssue == "" {
				t.Errorf("expected a single ambiguous call group: %+v", rows)
			}
			for _, op := range []string{first, second} {
				p, err := c.PreviewOperation(ctx, producer, "", op, "currency", "")
				requireOK(t, err)
				if !slices.ContainsFunc(p.Evidence.Rows, func(row coordinator.EvidenceRow) bool {
					return row.Source == "otlp" && row.Match == "ambiguous_route" && row.Operation == op && row.ObservedCalls == 2
				}) {
					t.Fatalf("expected ambiguous client traffic for %s: %+v", op, p.Evidence.Rows)
				}
				blast, err := topology.NewGraphBuilder(st).BlastRadius(ctx, producer, op, 1)
				requireOK(t, err)
				if blast.TotalServices != 1 || blast.TotalObservedCalls != 2 {
					t.Errorf("blast radius for %s: %+v", op, blast)
				}
			}
			check, err := c.Check(ctx, both)
			requireOK(t, err)
			if len(check.AffectedServices) != 1 || check.AffectedServices[0].ObservedCalls != 2 || !slices.Equal(check.AffectedServices[0].AffectedOperations, []string{first, second}) {
				t.Errorf("both routes must be covered without counting calls twice: %+v", check.AffectedServices)
			}
			result, err := c.Publish(ctx, onlySecond)
			requireOK(t, err)
			if result.ChangeSet == nil || len(result.Contracts) != 0 || len(result.AffectedServices) != 1 || result.AffectedServices[0].ObservedCalls != 2 || result.AffectedServices[0].ServiceID != consumer {
				t.Fatal("the second route must require review from the observed consumer")
			}
		})
	}
}
