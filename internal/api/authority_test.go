package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/google/uuid"
)

type releaseFixture struct {
	t        *testing.T
	store    store.Store
	handler  http.Handler
	keys     map[string]*domain.APIKey
	services map[string]string
	secret   string
}

func testReleases(t *testing.T, run func(*releaseFixture)) {
	t.Helper()
	databases := map[string]string{"sqlite": "sqlite://:memory:"}
	if dsn := os.Getenv("TESSERA_TEST_POSTGRES"); dsn != "" {
		databases["postgres"] = dsn
	}
	for name, dsn := range databases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlstore.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			f := &releaseFixture{t: t, store: st, keys: map[string]*domain.APIKey{}, services: map[string]string{}, secret: uuid.NewString()}
			for _, role := range []string{"producer", "consumer", "other", "admin"} {
				key := &domain.APIKey{KeyHash: sha256Hex(f.secret + role), KeyPrefix: "private-prefix", Scopes: []string{"write"}}
				if role == "admin" {
					key.TeamID = f.keys["producer"].TeamID
					key.Scopes = []string{"admin"}
				} else {
					team := &domain.Team{Name: uuid.NewString()}
					f.must(st.CreateTeam(ctx, team))
					key.TeamID = team.ID
					svc := &domain.Service{Name: uuid.NewString(), OwnerTeamID: team.ID}
					f.must(st.CreateService(ctx, svc))
					f.services[role] = svc.ID
				}
				if role == "consumer" {
					key.AgentName = "reviewer"
				}
				f.must(st.CreateAPIKey(ctx, key))
				f.keys[role] = key
			}
			f.start(st)
			run(f)
		})
	}
}

func (f *releaseFixture) start(st store.Store) {
	reg := engine.NewRegistry(graphqlengine.New())
	c := coordinator.New(st, reg, nil, false)
	f.handler = NewServer(config.Config{}, st, reg, c, nil, mcp.NewServer(st, c, time.Hour), nil, nil)
}

func (f *releaseFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *releaseFixture) send(role, method, route, body string, status int) string {
	f.t.Helper()
	req := httptest.NewRequest(method, "/api/v1/"+route, strings.NewReader(body))
	req.Header.Set("X-API-Key", f.secret+role)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != status {
		f.t.Fatalf("%s %s as %s got %d want %d: %s", method, route, role, rec.Code, status, rec.Body.String())
	}
	return rec.Body.String()
}

func (f *releaseFixture) post(role, route, body string, status int) string {
	f.t.Helper()
	return f.send(role, http.MethodPost, route, body, status)
}

func releaseSchema(fields string) string {
	return `{"actor":"unverified","actor_type":"system","interfaces":[{"interface_name":"api","protocol":"graphql","raw_spec":"type Query { ` + fields + ` }"}]}`
}

func TestIndependentReleaseAuthority(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		base := "services/" + f.services["producer"]
		publish := base + "/publish"
		initial := releaseSchema("order: String id: ID")
		f.post("consumer", publish, initial, 403)
		f.post("producer", publish, initial, 201)
		f.post("other", base+"/interfaces", `{"protocol":"graphql","name":"extra"}`, 403)
		f.send("other", "PATCH", base, `{"display_name":"new"}`, 403)
		f.send("producer", "PATCH", base, `{"owner_team_id":""}`, 403)
		f.send("producer", "PATCH", base, `{"display_name":"new"}`, 200)
		declaration := fmt.Sprintf(`{"consumer_service_id":%q,"producer_service_id":%q,"operation_key":"Query.order"}`, f.services["consumer"], f.services["producer"])
		for _, role := range []string{"producer", "other", "admin"} {
			f.post(role, "dependencies", declaration, 403)
			f.post(role, "discover/promote-edge", declaration, 403)
		}
		for _, source := range []string{"static", "otlp"} {
			f.post("producer", "dependencies", strings.TrimSuffix(declaration, "}")+`,"source":"`+source+`"}`, 403)
		}
		var dep domain.ServiceDependency
		f.must(json.Unmarshal([]byte(f.post("consumer", "dependencies", declaration, 201)), &dep))
		f.send("admin", "DELETE", "dependencies/"+dep.ID, "", 403)
		var result coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", publish, releaseSchema("id: ID"), 202)), &result))
		cs := result.ChangeSet
		if cs == nil || cs.ProposedByActor != "api-key/"+f.keys["producer"].ID {
			t.Fatalf("bad proposal %+v", cs)
		}
		path := "changesets/" + cs.ID + "/acknowledge"
		body := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved","actor":"unverified"}`, f.services["consumer"])
		for _, role := range []string{"producer", "other", "admin"} {
			f.post(role, path, body, 403)
		}
		f.post("consumer", path, body, 200)
		acks, err := f.store.ListAcknowledgments(ctx, cs.ID)
		f.must(err)
		key := f.keys["consumer"]
		if len(acks) != 1 || acks[0].Actor != "api-key/"+key.ID || acks[0].ConsumerTeamID != key.TeamID {
			t.Fatalf("bad credential record %+v", acks)
		}
		events, err := f.store.ListAuditEvents(ctx, store.AuditFilter{EntityType: "changeset", EntityID: cs.ID})
		f.must(err)
		if len(events) != 3 {
			t.Fatalf("events %+v", events)
		}
		for _, ev := range events {
			b, err := json.Marshal(ev)
			f.must(err)
			for _, secret := range []string{f.secret, "unverified", "private-prefix", key.KeyHash} {
				if strings.Contains(string(b), secret) {
					t.Fatalf("unexpected metadata %s", b)
				}
			}
			p, ok := ev.Payload["authenticated_by"].(map[string]any)
			if !ok {
				t.Fatalf("missing attribution: %s", b)
			}
			switch ev.Action {
			case "changeset.acknowledged":
				if ev.ActorType != "agent" || ev.Actor != acks[0].Actor || p["key_id"] != key.ID || p["team_id"] != key.TeamID {
					t.Fatal(string(b))
				}
			case "changeset.created":
				if ev.ActorType != "api_key" || ev.Actor != cs.ProposedByActor {
					t.Fatal(string(b))
				}
			case "changeset.published":
				if ev.ActorType != "system" || p["key_id"] != key.ID {
					t.Fatal(string(b))
				}
			default:
				t.Fatal(string(b))
			}
		}
	})
}

// Run a concurrent change after middleware authentication but before a
// service transaction acquires its locks.
type beforeReleaseTx struct {
	store.Store
	change func()
}

func (s beforeReleaseTx) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	s.change()
	return s.Store.WithServiceTx(ctx, id, fn)
}

func TestReleaseRechecksCredentialAndOwner(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		ctx := f.t.Context()
		publish := "services/" + f.services["producer"] + "/publish"
		body := releaseSchema("order: String")
		f.start(beforeReleaseTx{f.store, func() {
			svc, err := f.store.GetService(ctx, f.services["producer"])
			f.must(err)
			svc.OwnerTeamID = f.keys["other"].TeamID
			f.must(f.store.UpdateService(ctx, svc))
		}})
		f.post("producer", publish, body, 403)
		f.start(beforeReleaseTx{f.store, func() { f.must(f.store.RevokeAPIKey(ctx, f.keys["other"].ID)) }})
		f.post("other", publish, body, 401)
		f.start(f.store)
		f.post("admin", publish, body, 201)
	})
}

func TestReleaseTransferAndOverride(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		base := "services/" + f.services["producer"]
		f.post("producer", base+"/publish", releaseSchema("id: ID order: String"), 201)
		declaration := fmt.Sprintf(`{"consumer_service_id":%q,"producer_service_id":%q,"operation_key":"Query.order"}`, f.services["consumer"], f.services["producer"])
		var dep domain.ServiceDependency
		f.must(json.Unmarshal([]byte(f.post("consumer", "dependencies", declaration, 201)), &dep))
		var result coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", base+"/publish", releaseSchema("id: ID"), 202)), &result))
		id := result.ChangeSet.ID
		path := "changesets/" + id
		f.send("admin", "PATCH", base, fmt.Sprintf(`{"owner_team_id":%q}`, f.keys["other"].TeamID), 200)
		body := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved"}`, f.services["consumer"])
		if resp := f.post("consumer", path+"/acknowledge", body, 409); !strings.Contains(resp, "CHANGESET_IMPACT_CHANGED") {
			t.Fatal(resp)
		}
		f.post("producer", path+"/refresh", "{}", 403)
		var fresh struct {
			ChangeSet domain.ChangeSet `json:"changeset"`
		}
		f.must(json.Unmarshal([]byte(f.post("other", path+"/refresh", "{}", 201)), &fresh))
		if fresh.ChangeSet.ProposedByTeamID != f.keys["other"].TeamID || fresh.ChangeSet.ID == id {
			t.Fatal(fresh)
		}
		force := "changesets/" + fresh.ChangeSet.ID + "/force-publish"
		f.post("other", force, `{"reason":"incident"}`, 403)
		f.post("admin", force, `{"reason":"  "}`, 400)
		f.post("admin", force, `{"actor":"unverified","reason":"incident"}`, 200)
		for _, review := range []string{id, fresh.ChangeSet.ID} {
			acks, err := f.store.ListAcknowledgments(ctx, review)
			f.must(err)
			if len(acks) != 0 {
				t.Fatal("override recorded as approval")
			}
		}
		for action, entity := range map[string]string{"service.owner_changed": f.services["producer"], "changeset.force_published": fresh.ChangeSet.ID} {
			events, err := f.store.ListAuditEvents(ctx, store.AuditFilter{EntityID: entity, Action: action})
			f.must(err)
			if len(events) != 1 || events[0].Actor != "api-key/"+f.keys["admin"].ID || events[0].ActorType != "api_key" {
				t.Fatal(events)
			}
		}
		f.send("consumer", "DELETE", "dependencies/"+dep.ID, "", 204)
	})
}

func TestCredentialDelegationTrail(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		team := f.keys["consumer"].TeamID
		for _, path := range []string{"repos", "repos/id/sync", "discover/scan", "discover/k8s", "discover/docker", "discover/relink", "discover/simulate-trace", "teams"} {
			f.post("producer", path, "{}", 403)
		}
		f.send("producer", "PATCH", "teams/"+team, `{"name":"renamed"}`, 403)
		f.post("producer", "services", fmt.Sprintf(`{"name":"wrong","owner_team_id":%q}`, team), 403)
		f.post("producer", "webhooks", `{"url":"https://example.org"}`, 403)
		var issued struct {
			Key   domain.APIKey `json:"api_key"`
			Token string        `json:"token"`
		}
		f.must(json.Unmarshal([]byte(f.post("admin", "api-keys", fmt.Sprintf(`{"name":"private-name","team_id":%q,"scopes":["write"]}`, team), 201)), &issued))
		if issued.Token == "" || issued.Key.ID == "" {
			t.Fatal("no credential")
		}
		f.send("admin", "DELETE", "api-keys/"+issued.Key.ID, "", 204)
		events, err := f.store.ListAuditEvents(ctx, store.AuditFilter{EntityID: issued.Key.ID})
		f.must(err)
		if len(events) != 2 || events[0].Action != "api_key.revoked" || events[1].Action != "api_key.created" {
			t.Fatal("missing delegation trail")
		}
		for _, e := range events {
			if e.Actor != "api-key/"+f.keys["admin"].ID || e.Payload["team_id"] != team {
				t.Fatal("missing attribution")
			}
			encoded, err := json.Marshal(e)
			f.must(err)
			for _, value := range []string{issued.Token, sha256Hex(issued.Token), issued.Key.KeyPrefix, "private-name"} {
				if strings.Contains(string(encoded), value) {
					t.Fatal("sensitive key data in audit trail")
				}
			}
		}
	})
}
