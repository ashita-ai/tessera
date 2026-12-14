package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

// Allow a second editor to finish while the first request is still arriving.
type delayedPatch struct {
	io.Reader
	onRead func()
}

func (body *delayedPatch) Read(p []byte) (int, error) {
	if body.onRead != nil {
		body.onRead()
		body.onRead = nil
	}
	return body.Reader.Read(p)
}

func TestServicePatchPreservesConcurrentOwnerTransfer(t *testing.T) {
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if url := os.Getenv("TESSERA_TEST_POSTGRES"); url != "" {
		databases["postgres"] = url
	}
	for name, url := range databases {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			st, err := sqlstore.Open(ctx, url)
			must(err)
			defer st.Close()
			reg := engine.NewRegistry(graphqlengine.New())
			c := coordinator.New(st, reg, nil, false)
			srv := NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil)
			a, b := &domain.Team{Name: uuid.NewString()}, &domain.Team{Name: uuid.NewString()}
			must(st.CreateTeam(ctx, a))
			must(st.CreateTeam(ctx, b))
			producer := &domain.Service{Name: uuid.NewString()}
			caller := &domain.Service{Name: uuid.NewString(), OwnerTeamID: a.ID}
			must(st.CreateService(ctx, producer))
			must(st.CreateService(ctx, caller))
			must(st.UpsertDependency(ctx, &domain.ServiceDependency{
				ProducerServiceID: producer.ID, ConsumerServiceID: caller.ID, OperationKey: "Query.price",
			}))
			in := coordinator.PublishInput{ServiceID: producer.ID, Interfaces: []coordinator.InterfaceSubmission{{
				InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { price: Int id: ID }",
			}}}
			_, err = c.Publish(ctx, in)
			must(err)
			in.Interfaces[0].RawSpec = "type Query { id: ID }"
			proposal, err := c.Publish(ctx, in)
			must(err)
			if proposal.ChangeSet == nil {
				t.Fatal("missing consumer review")
			}

			patch := func(body io.Reader) domain.Service {
				t.Helper()
				req := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/api/v1/services/"+caller.ID, body)
				w := httptest.NewRecorder()
				srv.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("PATCH failed: %d %s", w.Code, w.Body)
				}
				var result domain.Service
				must(json.Unmarshal(w.Body.Bytes(), &result))
				return result
			}
			got := patch(&delayedPatch{
				Reader: strings.NewReader(`{"description":"updated"}`),
				onRead: func() {
					transferred := patch(strings.NewReader(`{"owner_team_id":"` + b.Slug + `"}`))
					if transferred.OwnerTeamID != b.ID || transferred.OwnerTeamName != b.Name {
						t.Fatalf("inconsistent transfer response: %+v", transferred)
					}
				},
			})
			if got.OwnerTeamID != b.ID || got.OwnerTeamName != b.Name || got.Description != "updated" {
				t.Fatalf("lost a concurrent edit: %+v", got)
			}

			// A discovery job may also hold a copy loaded before either edit.
			caller.Language = "go"
			var problem *domain.AppError
			if err := st.UpdateService(ctx, caller); !errors.As(err, &problem) || problem.Code != "SERVICE_STALE" {
				t.Fatalf("expected stale update conflict, got %v", err)
			}
			review, err := c.GetReview(ctx, proposal.ChangeSet.ID)
			must(err)
			if review.Conflict == nil || review.Conflict.Code != "CHANGESET_IMPACT_CHANGED" {
				t.Fatal("concurrent edit hid the change in reviewer ownership")
			}
			_, _, err = c.Acknowledge(ctx, proposal.ChangeSet.ID, caller.ID, domain.AckApproved, "old owner", "", nil)
			if !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("expected obsolete review to be blocked, got %v", err)
			}
			if cleared := patch(strings.NewReader(`{"owner_team_id":""}`)); cleared.OwnerTeamID != "" || cleared.OwnerTeamName != "" {
				t.Fatalf("failed to clear owner: %+v", cleared)
			}
		})
	}
}
