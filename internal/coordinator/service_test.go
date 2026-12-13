package coordinator_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

const ordersHTTPv1 = `
openapi: 3.0.3
info:
  title: Orders HTTP
  version: "1.0.0"
paths:
  /orders/{id}:
    get:
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id, currency, amount]
                properties:
                  id:
                    type: string
                  currency:
                    type: string
                  amount:
                    type: integer
`

const ordersHTTPv2BreakCurrency = `
openapi: 3.0.3
info:
  title: Orders HTTP
  version: "2.0.0"
paths:
  /orders/{id}:
    get:
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id, amount]
                properties:
                  id:
                    type: string
                  amount:
                    type: integer
`

func TestCoordinatorFieldAwareImpactAndAtomicChangeSet(t *testing.T) {
	ctx := context.Background()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	var webhookHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Tessera-Signature") == "" {
			t.Errorf("missing webhook signature header")
		}
		webhookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	team := &domain.Team{Name: "Core Commerce"}
	_ = st.CreateTeam(ctx, team)
	_ = st.CreateWebhook(ctx, &domain.WebhookConfig{
		TeamID:  team.ID,
		Kind:    "webhook",
		URL:     srv.URL,
		Secret:  "test-secret",
		Enabled: true,
	})

	orders := &domain.Service{Name: "orders-api", OwnerTeamID: team.ID}
	billing := &domain.Service{Name: "billing-svc", OwnerTeamID: team.ID}
	analytics := &domain.Service{Name: "analytics-svc", OwnerTeamID: team.ID}
	_ = st.CreateService(ctx, orders)
	_ = st.CreateService(ctx, billing)
	_ = st.CreateService(ctx, analytics)

	// billing-svc uses id + currency; analytics-svc only uses id!
	_ = st.UpsertDependency(ctx, &domain.ServiceDependency{
		ConsumerServiceID: billing.ID,
		ProducerServiceID: orders.ID,
		OperationKey:      "GET /orders/{id}",
		UsedFields:        []string{"id", "currency"},
		Source:            domain.SourceDeclared,
		CallCount:         5000,
	})
	_ = st.UpsertDependency(ctx, &domain.ServiceDependency{
		ConsumerServiceID: analytics.ID,
		ProducerServiceID: orders.ID,
		OperationKey:      "GET /orders/{id}",
		UsedFields:        []string{"id"},
		Source:            domain.SourceDeclared,
		CallCount:         9000,
	})

	reg := engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
	disp := notify.NewDispatcher(st, "test-secret", nil, true)
	coord := coordinator.New(st, reg, disp, false)

	// 1. Initial publish -> auto-publishes v1.0.0
	res1, err := coord.Publish(ctx, coordinator.PublishInput{
		ServiceID: orders.ID,
		Actor:     "evan",
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "http",
			Protocol:      domain.ProtocolOpenAPI,
			RawSpec:       ordersHTTPv1,
		}},
	})
	if err != nil || res1.Action != "published" || len(res1.Contracts) != 1 || res1.Contracts[0].Version != "1.0.0" {
		t.Fatalf("unexpected initial publish: %+v err=%v", res1, err)
	}

	// 2. Remove `currency` response field -> should ONLY impact billing-svc, NOT analytics-svc!
	check, err := coord.Check(ctx, coordinator.PublishInput{
		ServiceID: orders.ID,
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "http",
			Protocol:      domain.ProtocolOpenAPI,
			RawSpec:       ordersHTTPv2BreakCurrency,
		}},
	})
	if err != nil {
		t.Fatalf("check breaking: %v", err)
	}
	if check.SafeToShip || !check.RequiresProposal {
		t.Fatalf("expected breaking check requiring proposal: %+v", check)
	}
	if len(check.AffectedServices) != 1 || check.AffectedServices[0].ServiceName != "billing-svc" {
		t.Fatalf("expected ONLY billing-svc affected (analytics-svc doesn't use currency), got: %+v", check.AffectedServices)
	}

	// 3. Publish breaking change -> creates 1 atomic ChangeSet
	res2, err := coord.Publish(ctx, coordinator.PublishInput{
		ServiceID: orders.ID,
		Title:     "Drop currency field",
		SourceRef: "PR#42",
		Actor:     "evan",
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "http",
			Protocol:      domain.ProtocolOpenAPI,
			RawSpec:       ordersHTTPv2BreakCurrency,
		}},
	})
	if err != nil || res2.Action != "proposal_created" || res2.ChangeSet == nil {
		t.Fatalf("expected proposal_created, got %+v err=%v", res2, err)
	}

	// 4. billing-svc approves -> ChangeSet automatically publishes v2.0.0!
	cs, published, err := coord.Acknowledge(ctx, res2.ChangeSet.ID, billing.ID, domain.AckApproved, "bob", "migrated to minor units", nil)
	if err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	if cs.Status != domain.ChangeSetPublished || len(published) != 1 || published[0].Version != "2.0.0" {
		t.Fatalf("expected auto-published v2.0.0, got cs=%+v contracts=%+v", cs, published)
	}
}
