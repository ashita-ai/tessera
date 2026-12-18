package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func TestConsumerReviewHTTP(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		dep := f.declareOrder()
		f.condition(dep, "interface_change")
		var p coordinator.PublishResult
		f.must(json.Unmarshal([]byte(f.post("producer", "services/"+f.services["producer"]+"/publish", releaseSchema("id: ID"), 202)), &p))
		id := p.ChangeSet.ID
		service := f.services["consumer"]
		inbox := "services/" + service + "/pending-reviews"
		path := "changesets/" + id + "/consumers/"
		for _, route := range []string{inbox, path + service} {
			f.send("unknown", "GET", route, "", 401)
		}
		for _, q := range []string{"?limit=0", "?limit=bad", "?limit=201", "?after_id=missing", "?offset=1", "?limit=1&limit=2"} {
			f.send("consumer", "GET", inbox+q, "", 400)
		}
		f.send("consumer", "GET", path+"missing", "", 404)
		f.send("consumer", "GET", "services/missing/pending-reviews", "", 404)
		var page coordinator.ConsumerInbox
		f.must(json.Unmarshal([]byte(f.send("consumer", "GET", inbox+"?limit=1", "", 200)), &page))
		if len(page.Items) != 1 || page.Items[0].ID != id || !page.Items[0].Consumer.Required {
			f.t.Fatal(page)
		}
		read := func(s string) coordinator.ConsumerReview {
			text := f.send("consumer", "GET", path+s, "", 200)
			if strings.Contains(text, "raw_spec") || strings.Contains(text, "acknowledgments") {
				f.t.Fatal(text)
			}
			var review coordinator.ConsumerReview
			f.must(json.Unmarshal([]byte(text), &review))
			return review
		}
		if r := read(service); r.State != "required" || r.Proposal == nil || !r.FinalApproval || len(r.Impact.Requirements) != 1 || r.Impact.Requirements[0].DependencyID != dep.ID {
			f.t.Fatal(r)
		}
		if r := read(f.services["other"]); r.State != "outside_scope" || r.Impact != nil || r.FinalApproval || r.PreviousID != "" {
			f.t.Fatal(r)
		}
		for _, bad := range []string{"?view=notes", "?view=editor&view=editor"} {
			f.send("consumer", "GET", path+service+bad, "", 400)
		}
		body := fmt.Sprintf(`{"consumer_service_id":%q,"response":"blocked","notes":"waiting on test","expected_acknowledgment_id":"none"}`, service)
		f.post("consumer", "changesets/"+id+"/acknowledge", body, 200)
		for _, route := range []string{path + service, path + f.services["other"] + "?view=editor"} {
			if text := f.send("consumer", "GET", route, "", 200); strings.Contains(text, "waiting on test") || strings.Contains(text, "saved_response") {
				f.t.Fatal(text)
			}
		}
		text := f.send("consumer", "GET", path+service+"?view=editor", "", 200)
		var editor struct {
			coordinator.ConsumerReview
			Saved struct{ ID, Notes string } `json:"saved_response"`
		}
		f.must(json.Unmarshal([]byte(text), &editor))
		if editor.Saved.Notes != "waiting on test" || editor.Saved.ID != editor.PreviousID || editor.NextAction.Path != "/changesets/"+id+"?consumer_id="+service {
			f.t.Fatal(text)
		}
	})
}
