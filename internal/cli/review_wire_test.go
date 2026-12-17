package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/localreview"
)

type rangeFixture struct {
	t   *testing.T
	dir string
}

func newRangeFixture(t *testing.T) rangeFixture {
	fixture := rangeFixture{t, t.TempDir()}
	fixture.git("init", "-q", "-b", "main")
	return fixture
}

func (p rangeFixture) git(args ...string) string {
	p.t.Helper()
	command := exec.CommandContext(p.t.Context(), "git", append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=.disabled", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
	command.Dir = p.dir
	out, err := command.CombinedOutput()
	if err != nil {
		p.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (p rangeFixture) write(name, body string) {
	p.t.Helper()
	target := filepath.Join(p.dir, name)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(body), 0600); err != nil {
		p.t.Fatal(err)
	}
}

func (p rangeFixture) save() string {
	p.git("add", ".")
	p.git("commit", "-qm", "revision")
	return p.git("rev-parse", "HEAD")
}

func (p rangeFixture) read(flags ...string) (localreview.Report, error) {
	p.t.Helper()
	out, err := runCLI(p.t, append([]string{"review", p.dir, "-f", "json"}, flags...)...)
	var report localreview.Report
	if e := json.Unmarshal([]byte(out), &report); e != nil {
		p.t.Fatalf("review output %q: %v (%v)", out, e, err)
	}
	return report, err
}

func TestReviewWireInGit(t *testing.T) {
	p := newRangeFixture(t)
	const message = "package msg\ntype Packet struct { Entries []string `json:\"entries,omitempty\"` }"
	const next = "package msg\ntype Packet struct { Values []string `json:\"values,omitempty\"` }"
	p.write("go.mod", "module example.net/demo\n")
	p.write("msg/message.go", message)
	p.write("msg/status.go", strings.Replace(message, "Packet", "Status", 1))
	p.write("reader/client.go", `package client
import "example.net/demo/msg"
import "encoding/json"
func read(input []byte) {
 var item msg.Packet
 json.Unmarshal(input,&item)
 print(item.Entries)
}
`)
	p.write("sidecar/unused.go", `package sidecar
type Record struct { Entries []string }
func read(v Record){print(v.Entries)}`)
	base := p.save()
	p.write("msg/message.go", next)
	p.write("msg/status.go", strings.Replace(next, "Packet", "Status", 1))
	p.write("msg/helper.go", "package msg\nfunc (*Packet) UnmarshalJSON([]byte) error { return nil }")
	p.write("reader/client.go", "package client")
	r, err := p.read()
	if err != nil || r.Invalid != 0 || r.Breaking != 0 || r.WireScan == nil || r.WireScan.Packages != 2 || len(r.WireScan.Groups) != 1 || len(r.WireScan.Issues) > 0 {
		t.Fatalf("advisory: %+v %v", r.WireScan, err)
	}
	g := r.WireScan.Groups[0]
	if !g.Candidate || g.Before != "entries" || g.After != "values" || len(g.Changes) != 2 {
		t.Fatalf("group: %+v", g)
	}
	var found bool
	for _, s := range g.Changes {
		if s.Type == "Packet" {
			found = true
			if len(s.Uses) != 2 || s.Uses[0].Kind != "JSON decode" || s.Uses[0].Location != "reader/client.go:6" || s.Uses[1].Location != "reader/client.go:7" {
				t.Fatalf("wrong evidence: %+v", s.Uses)
			}
		}
	}
	if !found {
		t.Fatal("lost Packet evidence")
	}
	if _, err := p.read("--fail-on-wire"); err == nil || errors.Is(err, ErrBreaking) {
		t.Fatalf("wrong strict exit: %v", err)
	}
	if err := os.Remove(filepath.Join(p.dir, "msg/helper.go")); err != nil {
		t.Fatal(err)
	}
	p.git("mv", "msg/message.go", "msg/renamed.go")
	head := p.save()
	p.write("msg/renamed.go", "invalid go")
	p.write("msg/status.go", strings.Replace(message, "Packet", "Status", 1))
	p.save()
	p.write("msg/renamed.go", message)
	before := p.git("status", "--porcelain")
	history, err := p.read("--head", head)
	if err != nil || history.BaseCommit != base || history.HeadCommit != head || history.WireScan == nil || len(history.WireScan.Groups) != 1 || len(history.WireScan.Groups[0].Changes) != 2 {
		t.Fatalf("history: %+v %v", history.WireScan, err)
	}
	if got := p.git("status", "--porcelain"); got != before {
		t.Fatalf("changed checkout: %s", got)
	}
	text, err := runCLI(t, "review", p.dir, "--base", base, "--head", head)
	if err != nil || !strings.Contains(text, "msg/renamed.go:2") || !strings.Contains(text, "reader/client.go:6") || strings.Contains(text, "No tracked contract changes") {
		t.Fatalf("source locations: %v %s", err, text)
	}
	p.write("msg/renamed.go", "package msg\nfunc invalid(")
	incomplete, err := p.read("--base", head, "--fail-on-wire")
	if err == nil || incomplete.WireScan == nil || len(incomplete.WireScan.Issues) == 0 {
		t.Fatalf("incomplete: %v %+v", err, incomplete.WireScan)
	}
}

func TestReviewHistoryPinsImportedMessagesAndRoutes(t *testing.T) {
	p := newRangeFixture(t)
	const routes = "project/services/catalog/routes.ts"
	const call = "project/services/reader/app.ts"
	const message = "project/services/catalog/messages.proto"
	p.write("project/services/catalog/openapi.yaml", callerSpec)
	p.write("project/services/catalog/orders.proto", protoOrders)
	p.write(message, protoMessages)
	p.write(routes, "router.get('/books/:id', read)\nrouter.delete('/books/:id', remove)\n")
	p.write(call, "fetch('/books/42')\n")
	base := p.save()
	p.write(message, strings.Replace(protoMessages, "string currency=1;", "", 1))
	p.write(routes, "router.delete('/books/:id', remove)\n")
	p.write(call, "")
	head := p.save()
	p.write(routes, "router.get('/books/:id', read)\n")
	p.write("project/services/catalog/orders.proto", "broken")
	p.write(message, protoMessages)
	p.save()
	scope := rangeFixture{t, filepath.Join(p.dir, "project")}
	r, err := scope.read("--head", head, "--routes")
	if !errors.Is(err, ErrBreaking) || r.BaseCommit != base || r.Invalid != 0 || r.Breaking == 0 || len(r.Files) != 2 || r.RouteScan == nil || r.RouteScan.Error != "" || len(r.RouteScan.Removed) != 1 {
		t.Fatalf("mixed revisions: %v %+v %+v", err, r, r.RouteScan)
	}
	if route := r.RouteScan.Removed[0]; !strings.Contains(route.Route, "/books/") || len(route.Callers) != 1 {
		t.Fatalf("caller: %+v", route)
	}
}

func TestExploreHistoricalMapAndReview(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", "services:\n  store: {image: store}\n")
	p.write("services/store/msg.go", "package store\ntype Record struct { Cost string `json:\"cost\"` }")
	base := p.save()
	p.write("services/store/msg.go", "package store\ntype Record struct { Cost string `json:\"price\"` }")
	head := p.save()
	p.write("compose.yaml", "services:\n  unrelated: {image: unrelated}\n")
	p.write("services/store/msg.go", "package store")
	p.save()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"explore", p.dir, "--head", "HEAD~1"})
	reader, writer := io.Pipe()
	defer reader.Close()
	cmd.SetOut(writer)
	done := make(chan error, 1)
	go func() { err := cmd.ExecuteContext(ctx); writer.CloseWithError(err); done <- err }()
	var first, url string
	if _, err := fmt.Fscan(reader, &first, &url); err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, reader)
	if first != "Open" || !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatal(url)
	}
	var health struct {
		Explore config.ExploreInfo `json:"explore"`
	}
	request := func(method, path string, dst any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if method == "POST" {
			req.Header.Set("X-Tessera-Session", health.Explore.SessionID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s %d %v", path, resp.StatusCode, err)
		}
	}
	request("GET", "healthz", &health)
	if health.Explore.ReviewHead != head || health.Explore.ReviewBase != base {
		t.Fatalf("not pinned: %+v", health)
	}
	var scan struct{ Services []struct{ Name string } }
	request("GET", "api/v1/explore/scan", &scan)
	if len(scan.Services) != 1 || scan.Services[0].Name != "store" {
		t.Fatalf("wrong revision: %+v", scan)
	}
	p.write("services/store/msg.go", "broken")
	p.save()
	var r localreview.Report
	request("POST", "api/v1/explore/review", &r)
	if r.BaseCommit != base || r.HeadCommit != head || r.WireScan == nil || len(r.WireScan.Groups) != 1 || r.WireScan.Groups[0].After != "price" {
		t.Fatalf("review moved: %+v", r)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReviewInvalidHead(t *testing.T) {
	for _, cmd := range []string{"review", "explore"} {
		for _, rev := range []string{"", "--help", "unavailable-commit"} {
			if _, err := runCLI(t, cmd, t.TempDir(), "--head="+rev); err == nil {
				t.Fatalf("%s accepted %q", cmd, rev)
			}
		}
	}
}

func TestReviewMovedOutOfDiscovery(t *testing.T) {
	for name, body := range map[string]string{"api.yaml": callerSpec, "schema.graphql": "type Query { ping: String }", "orders.proto": protoMessages} {
		t.Run(name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write(name, body)
			p.save()
			p.git("mv", name, "retired.txt")
			head := p.save()
			r, err := p.read("--head", head)
			if !errors.Is(err, ErrBreaking) || len(r.Files) != 1 || r.Files[0].Path != name || r.Files[0].Diff.Changes[0].Code != "CONTRACT_REMOVED" {
				t.Fatalf("missed removal: %+v %v", r, err)
			}
		})
	}
}

func TestQuotedJSONStringsAreVisibleToCIAndHistory(t *testing.T) {
	p := newRangeFixture(t)
	const plain = "package model\ntype Result struct { Title string `json:\"title\"` }"
	p.write("result.go", plain)
	p.save()
	p.write("result.go", strings.Replace(plain, "title", "title,string", 1))
	head := p.save()
	r, err := p.read("--head", head, "--fail-on-wire")
	if err == nil || errors.Is(err, ErrBreaking) || r.Breaking != 0 || r.WireScan == nil || len(r.WireScan.Groups) != 1 {
		t.Fatalf("expected opted-in gate failure: %v %+v", err, r.WireScan)
	}
	g := r.WireScan.Groups[0]
	if g.Kind != "shape_changed" || g.Before != "title" || g.Example != nil {
		t.Fatalf("expected shape advisory without generic decoding example: %+v", g)
	}
	h, err := localreview.RecentHistory(t.Context(), p.dir, head)
	if err != nil || len(h.Entries) != 1 || h.Entries[0].Groups != 1 || h.Entries[0].Breaking != 0 {
		t.Fatalf("history disagrees: %v %+v", err, h)
	}
}

func TestCodecOnlyReview(t *testing.T) {
	p := newRangeFixture(t)
	p.write("model.go", "package catalog\ntype Item struct { ID int `json:\"id\"` }")
	const method = "package catalog\nfunc (b Item) MarshalJSON() ([]byte,error) { return encode(b.ID,\"id\") }"
	p.write("codec.go", method)
	p.save()
	p.write("codec.go", strings.Replace(method, "id", "number", 1))
	for _, args := range [][]string{{"preflight", "--local", p.dir, "-f", "text", "codec.go:2"}, {"review", p.dir}} {
		out, err := runCLI(t, args...)
		if err != nil || !strings.Contains(out, "MarshalJSON changed") || !strings.Contains(out, "base codec.go:2") || !strings.Contains(out, "target codec.go:2") || strings.Contains(out, "number") {
			t.Fatalf("command %s %v %s", args[0], err, out)
		}
	}
	md, err := runCLI(t, "review", p.dir, "-f", "markdown")
	if err != nil || !strings.Contains(md, "Changed custom method") || !strings.Contains(md, "codec.go:2") {
		t.Fatalf("missing method %s, %v", md, err)
	}
	r, err := p.read("--fail-on-wire")
	if err == nil || r.Breaking != 0 || r.WireScan == nil || len(r.WireScan.Issues) != 1 {
		t.Fatalf("expected strict failure %v %+v", err, r.WireScan)
	}
}
