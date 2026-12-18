package coordinator

import (
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestBuildReviewIndependentConditions(t *testing.T) {
	d := ReleaseDocument{OwnerTeamID: "producer", Interfaces: []ReleaseInterface{{ID: "external", Name: "api", ReviewBuild: true}}}
	dep := Obligation{OwnerTeamID: "consumer", Blocking: true, Satisfied: true, Response: domain.AckApproved,
		Requirements: []domain.ReviewRequirement{{InterfaceID: "external"}}}
	if err := d.verifyBuildReview([]Obligation{dep}); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Obligation){
		"same team":         func(o *Obligation) { o.OwnerTeamID = "producer" },
		"unknown owner":     func(o *Obligation) { o.OwnerTeamID = "" },
		"no condition":      func(o *Obligation) { o.Requirements = nil },
		"another interface": func(o *Obligation) { o.Requirements = []domain.ReviewRequirement{{InterfaceID: "internal"}} },
		"blocked":           func(o *Obligation) { o.Response = domain.AckBlocked },
		"nonblocking":       func(o *Obligation) { o.Blocking = false },
	} {
		bad := dep
		mutate(&bad)
		if err := d.verifyBuildReview([]Obligation{bad}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	d.Interfaces[0].ReviewBuild = false
	if err := d.verifyBuildReview([]Obligation{dep}); err == nil {
		t.Fatal("ordinary publication counted as implementation review")
	}
	d.Interfaces[0].ReviewBuild = true
	d.Interfaces = append(d.Interfaces, ReleaseInterface{ID: "internal", Name: "private", ReviewBuild: true})
	if err := d.verifyBuildReview([]Obligation{dep}); err == nil {
		t.Fatal("one review covered two interfaces")
	}
}
