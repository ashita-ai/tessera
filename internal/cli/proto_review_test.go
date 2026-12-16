package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/localreview"
)

const protoOrders = `syntax="proto3"; package shop;
import "messages.proto";
message Key { string id=1; }
service Orders { rpc Find(Key) returns (Order); }`
const protoMessages = `syntax="proto3"; package shop;
message Order { string currency=1; string id=2; }`

func TestReviewChangedProtoImport(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", args, err, data)
		}
	}
	git("init", "-q")
	dir := filepath.Join(root, "nested files")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, source string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("orders.proto", protoOrders)
	write("messages.proto", protoMessages)
	write("unrelated.proto", `syntax="proto3"; message Unrelated {}`)
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	write("messages.proto", strings.Replace(protoMessages, "string currency=1;", "", 1))
	for _, scope := range []string{root, dir} {
		report, err := localreview.Review(t.Context(), scope, localreview.Options{Base: "HEAD"})
		if err != nil || report.Invalid != 0 || len(report.Files) != 2 {
			t.Fatalf("review: %+v, %v", report, err)
		}
		f := report.Files[1]
		if !strings.HasSuffix(f.Path, "orders.proto") || f.Diff.BreakingCount != 1 || !slices.Equal(f.Diff.Changes[0].AffectedOperations, []string{"shop.Orders/Find"}) {
			t.Fatalf("missing imported impact: %+v", f.Diff)
		}
	}
	write("orders.proto", protoOrders+"\n// changed too\n")
	out, err := runCLI(t, "review", root)
	if !errors.Is(err, ErrBreaking) || !strings.Contains(out, "orders.proto") {
		t.Fatalf("review of two edits: %v %s", err, out)
	}
	if err := os.Remove(filepath.Join(dir, "messages.proto")); err != nil {
		t.Fatal(err)
	}
	report, err := localreview.Review(t.Context(), dir, localreview.Options{Base: "HEAD"})
	if err != nil || report.Invalid != 1 || report.Breaking != 1 || !strings.Contains(report.Files[1].Error, "messages.proto") {
		t.Fatalf("missing import: %+v, %v", report, err)
	}
}

func TestLocalProtoDiffAndSubmission(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"before", "after"} {
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
		types := protoMessages
		if name == "after" {
			types = strings.Replace(types, "string currency=1;", "", 1)
		}
		for path, body := range map[string]string{"orders.proto": protoOrders, "messages.proto": types} {
			if err := os.WriteFile(filepath.Join(name, path), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	out, err := runCLI(t, "diff", "before/orders.proto", "after/orders.proto")
	if !errors.Is(err, ErrBreaking) || !strings.Contains(out, "currency") {
		t.Fatalf("diff: %v, %s", err, out)
	}
	source, err := submissionSource(domain.ProtocolGRPC, "before/orders.proto", []byte(protoOrders))
	if err != nil {
		t.Fatal(err)
	}
	path, body, imports, err := grpcengine.DecodeBundle(source)
	if err != nil || path != "before/orders.proto" || body != protoOrders || len(imports) != 1 || imports["messages.proto"] != protoMessages {
		t.Fatalf("incorrect submission: %s %v", source, err)
	}
}

// Adding a second matching root can invalidate a service that did not edit
// its own source or any previously reachable message.
func TestReviewNewProtoImportAmbiguity(t *testing.T) {
	p := newRangeFixture(t)
	p.write("orders.proto", strings.Replace(protoOrders, "messages.proto", "public/messages.proto", 1))
	p.write("v1/public/messages.proto", protoMessages)
	p.write("unrelated.proto", strings.Replace(protoOrders, "messages.proto", "missing.proto", 1))
	p.save()
	p.write("v2/public/messages.proto", protoMessages)
	p.git("add", "v2")
	check := func(flags ...string) {
		t.Helper()
		r, err := p.read(flags...)
		if err == nil || r.Invalid != 1 || len(r.Files) != 2 || r.Files[0].Path != "orders.proto" || !strings.Contains(r.Files[0].Error, "ambiguous import") {
			t.Fatalf("untracked resolution change: %v %+v", err, r.Files)
		}
	}
	check()
	head := p.save()
	check("--head", head)
	h, err := localreview.RecentHistory(t.Context(), p.dir, head)
	if err != nil || h.Incomplete != 1 || len(h.Entries) != 1 || h.Entries[0].Invalid != 1 || h.Entries[0].Contracts != 2 {
		t.Fatalf("history missed import ambiguity: %v %+v", err, h)
	}
}
