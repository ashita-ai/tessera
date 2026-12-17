package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestRepairCLIAndMCP(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet+freezePost)
	base := p.save()
	p.write(freezeRoutes, freezeGet)
	out, err := runCLI(t, "repair", "--local", p.dir, "--snapshot", "--freeze")
	var before localreview.RepairReport
	if err == nil || json.Unmarshal([]byte(out), &before) != nil || before.Snapshot == nil || before.Base != base || before.Gate != "fail" || before.Tasks[0].Rule != "REGISTRATION_MISSING" {
		t.Fatalf("report %s %v", out, err)
	}
	const start = `{"name":"tessera_repair","arguments":{"freeze":true}}`
	var fromMCP localreview.RepairReport
	first := localSession(t, p.dir, []string{start})[0].Result
	if first.Failed || json.Unmarshal(first.Structured, &fromMCP) != nil || fromMCP.Review != before.Review || fromMCP.Snapshot != nil || fromMCP.Recheck == nil {
		t.Fatal(first)
	}
	args, _ := json.Marshal(fromMCP.Recheck)
	again := `{"name":"tessera_repair","arguments":` + string(args) + "}"
	if !localSession(t, p.dir, []string{again})[0].Result.Failed {
		t.Fatal("accepted foreign checkpoint")
	}
	replies := localSession(t, p.dir, []string{start, again})
	if replies[1].Result.Failed || json.Unmarshal(replies[1].Result.Structured, &fromMCP) != nil || fromMCP.Delta.Remaining != 1 {
		t.Fatal(replies[1])
	}
	p.write("prior.json", out)
	p.write(freezeRoutes, freezeGet+freezePost)
	txt, err := runCLI(t, "repair", "--local", p.dir, "--freeze", "--since", p.dir+"/prior.json", "-f", "text")
	if err != nil || !strings.Contains(txt, "Resolved 1") {
		t.Fatalf("%s %v", txt, err)
	}
	p.write("prior.json", strings.ReplaceAll(out, before.Snapshot.Digest, "invalid"))
	if _, err = runCLI(t, "repair", "--local", p.dir, "--freeze", "--since", p.dir+"/prior.json"); err == nil {
		t.Fatal("accepted corrupt snapshot")
	}
}
