package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

const initialFields = "order: String id: ID"

func (f *releaseFixture) declareOrder() domain.ServiceDependency {
	f.t.Helper()
	var result coordinator.PublishResult
	f.must(json.Unmarshal([]byte(f.post("producer", "services/"+f.services["producer"]+"/publish", releaseSchema(initialFields), 201)), &result))
	if len(result.Contracts) != 1 {
		f.t.Fatal(result)
	}
	decl := fmt.Sprintf(`{"producer_service_id":%q,"consumer_service_id":%q,"interface_id":%q,"operation_key":"Query.order"}`,
		f.services["producer"], f.services["consumer"], result.Contracts[0].InterfaceID)
	var dep domain.ServiceDependency
	f.must(json.Unmarshal([]byte(f.post("consumer", "dependencies", decl, 201)), &dep))
	return dep
}

func (f *releaseFixture) condition(dep domain.ServiceDependency, trigger string) domain.ServiceDependency {
	f.t.Helper()
	var updated domain.ServiceDependency
	body := fmt.Sprintf(`{"trigger":%q,"expected_updated_at":%q}`, trigger, dep.UpdatedAt.Format(time.RFC3339Nano))
	f.must(json.Unmarshal([]byte(f.post("consumer", "dependencies/"+dep.ID+"/release-condition", body, 200)), &updated))
	if (trigger == "off") != (updated.ReleaseCondition == nil) {
		f.t.Fatalf("unexpected release condition %+v", updated.ReleaseCondition)
	}
	return updated
}

func TestConsumerReleaseCondition(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		dep := f.declareOrder()
		base := "services/" + f.services["producer"]
		candidate := releaseSchema("order(currency: String): String id: ID")
		check := func(body string) coordinator.CheckResult {
			t.Helper()
			var check coordinator.CheckResult
			f.must(json.Unmarshal([]byte(f.post("producer", base+"/check", body, 200)), &check))
			return check
		}
		before := check(candidate)
		if !before.SafeToShip || before.RequiresProposal {
			t.Fatal(before)
		}
		path := "dependencies/" + dep.ID + "/release-condition"
		body := fmt.Sprintf(`{"trigger":"operation_change","expected_updated_at":%q}`, dep.UpdatedAt.Format(time.RFC3339Nano))
		for _, role := range []string{"producer", "other", "admin"} {
			f.post(role, path, body, 403)
		}
		f.post("consumer", path, "{}", 400)
		f.post("consumer", path, strings.Replace(body, "operation_change", "other", 1), 400)
		dep = f.condition(dep, "operation_change")
		if dep.ReleaseCondition.ID == "" {
			t.Fatal("missing condition ID")
		}
		f.post("consumer", path, body, 409)
		f.send("consumer", "DELETE", "dependencies/"+dep.ID, "", 409)
		same := f.condition(dep, "operation_change")
		if same.ReleaseCondition.ID != dep.ReleaseCondition.ID || !same.UpdatedAt.Equal(dep.UpdatedAt) {
			t.Fatal("retry replaced condition")
		}
		// Routine imports cannot remove the condition or cause a new review.
		same.ReleaseCondition = nil
		f.must(f.store.UpsertDependency(ctx, &same))
		if same.ReleaseCondition == nil || same.ReleaseCondition.ID != dep.ReleaseCondition.ID {
			t.Fatal("lost condition during import")
		}
		stale := strings.TrimSuffix(candidate, "}") + fmt.Sprintf(`,"check_token":%q}`, before.CheckToken)
		if text := f.post("producer", base+"/publish", stale, 409); !strings.Contains(text, "CHECK_STALE") {
			t.Fatal(text)
		}
		unrelated := releaseSchema("order: String id(format: String): ID")
		for _, control := range []string{releaseSchema(initialFields), unrelated, strings.Replace(candidate, `"interface_name":"api"`, `"interface_name":"internal"`, 1)} {
			if got := check(control); !got.SafeToShip || got.RequiresProposal || len(got.AffectedServices) > 0 {
				t.Errorf("control %s unexpectedly gated: %+v", control, got)
			}
		}
		result := check(candidate)
		if result.SafeToShip || !result.RequiresProposal || result.Changes[0].Diff.IsBreaking || len(result.AffectedServices) != 1 || !strings.Contains(result.Summary, "Release conditions") {
			t.Fatal(result)
		}
		consumer := result.AffectedServices[0]
		if len(consumer.Requirements) != 1 || consumer.Requirements[0].ID != dep.ReleaseCondition.ID || consumer.Requirements[0].InterfaceID != dep.InterfaceID || consumer.ServiceID != dep.ConsumerServiceID {
			t.Fatal(consumer)
		}
		var proposal coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", base+"/publish", candidate, 202)), &proposal))
		if proposal.ChangeSet == nil || strings.Contains(proposal.ChangeSet.Title, "Breaking") {
			t.Fatal(proposal)
		}
		review := "changesets/" + proposal.ChangeSet.ID
		f.post("consumer", review+"/acknowledge", fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved"}`, dep.ConsumerServiceID), 400)
		action := f.send("other", "GET", review, "", 200)
		if !strings.Contains(action, "consumer_review") || !strings.Contains(action, dep.ReleaseCondition.ID) {
			t.Fatal(action)
		}
		// Replacing a rule with another requiring the same consumer still
		// invalidates the reviewed revision and its approval request.
		newer := f.condition(same, "interface_change")
		if newer.ReleaseCondition.ID == dep.ReleaseCondition.ID || !check(unrelated).RequiresProposal {
			t.Fatal("missing interface review")
		}
		approval := fmt.Sprintf(`{"consumer_service_id":%q,"response":"approved","expected_acknowledgment_id":"none"}`, dep.ConsumerServiceID)
		if text := f.post("consumer", review+"/acknowledge", approval, 409); !strings.Contains(text, "CHANGESET_IMPACT_CHANGED") {
			t.Fatal(text)
		}
		var refreshed struct {
			ChangeSet domain.ChangeSet `json:"changeset"`
		}
		f.must(json.Unmarshal([]byte(f.post("producer", review+"/refresh", "{}", 201)), &refreshed))
		if refreshed.ChangeSet.AffectedServices[0].Requirements[0].ID != newer.ReleaseCondition.ID {
			t.Fatal("old rule survived refresh")
		}
		var outcome coordinator.ResponseResult
		f.must(json.Unmarshal([]byte(f.post("consumer", "changesets/"+refreshed.ChangeSet.ID+"/acknowledge", approval, 200)), &outcome))
		if len(outcome.PublishedContracts) != 1 || outcome.ChangeSet.Status != domain.ChangeSetPublished {
			t.Fatal(outcome)
		}
		off := f.condition(newer, "off")
		f.send("consumer", "DELETE", "dependencies/"+off.ID, "", 204)
		events, err := f.store.ListAuditEvents(ctx, store.AuditFilter{EntityID: dep.ID, Action: "dependency.release_condition_changed"})
		f.must(err)
		if len(events) != 3 {
			t.Fatal(events)
		}
	})
}

// The endpoint must never leave a policy change without a matching event.
type noConditionAudit struct{ store.Store }

func (s noConditionAudit) WithServiceTx(ctx context.Context, id string, fn func(store.Store) error) error {
	return s.Store.WithServiceTx(ctx, id, func(st store.Store) error { return fn(noConditionAudit{st}) })
}

func (s noConditionAudit) AppendAuditEvent(context.Context, *domain.AuditEvent) error {
	return errors.New("audit unavailable")
}

func TestReleaseConditionRollback(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		dep := f.declareOrder()
		for _, trigger := range []string{"operation_change", "off"} {
			if trigger == "off" {
				dep = f.condition(dep, "operation_change")
			}
			f.start(noConditionAudit{f.store})
			path := "dependencies/" + dep.ID + "/release-condition"
			body := fmt.Sprintf(`{"trigger":%q,"expected_updated_at":%q}`, trigger, dep.UpdatedAt.Format(time.RFC3339Nano))
			f.post("consumer", path, body, 500)
			f.start(f.store)
			after, err := f.store.GetDependency(ctx, dep.ID)
			f.must(err)
			if !after.UpdatedAt.Equal(dep.UpdatedAt) || !reflect.DeepEqual(after.ReleaseCondition, dep.ReleaseCondition) {
				t.Fatal("unaudited condition persisted")
			}
		}
	})
}

func TestReleaseConditionScope(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		dep := f.declareOrder()
		for _, d := range []domain.ServiceDependency{
			{Source: domain.SourceStatic, OperationKey: dep.OperationKey, InterfaceID: dep.InterfaceID},
			{OperationKey: "*", InterfaceID: dep.InterfaceID},
			{OperationKey: dep.OperationKey},
			{OperationKey: "Query.unknown", InterfaceID: dep.InterfaceID},
		} {
			d.ConsumerServiceID, d.ProducerServiceID = dep.ConsumerServiceID, dep.ProducerServiceID
			f.must(f.store.UpsertDependency(ctx, &d))
			body := fmt.Sprintf(`{"trigger":"operation_change","expected_updated_at":%q}`, d.UpdatedAt.Format(time.RFC3339Nano))
			f.post("consumer", "dependencies/"+d.ID+"/release-condition", body, 400)
		}
		// Publish a sibling with the same operation. Its known edits and
		// interface-wide changes are independent of the first declaration.
		internal := func(fields string) string {
			return strings.Replace(releaseSchema(fields), `"interface_name":"api"`, `"interface_name":"internal"`, 1)
		}
		path := "services/" + dep.ProducerServiceID + "/publish"
		f.post("producer", path, internal(initialFields), 201)
		f.condition(dep, "interface_change")
		f.post("producer", path, internal("order(currency: String): String id: ID"), 201)
		if text := f.post("producer", path, releaseSchema(initialFields), 200); !strings.Contains(text, "no_change") {
			t.Fatal(text)
		}
		body := strings.Replace(releaseSchema(initialFields), `"protocol":"graphql"`, `"protocol":"graphql","compatibility_mode":"none"`, 1)
		if text := f.post("producer", path, body, 202); !strings.Contains(text, "CONSUMER_REVIEW") {
			t.Fatal(text)
		}
	})
}
