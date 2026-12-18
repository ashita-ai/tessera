package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func writeSigningPair(t *testing.T) {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, kind string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("private.pem", "PRIVATE KEY", key)
	write("public.pem", "PUBLIC KEY", der)
}

func testOfflineSigner(t *testing.T, proposal string) {
	t.Helper()
	r, err := coordinator.DecodeReceipt([]byte(proposal))
	if err != nil {
		t.Fatal(err)
	}
	const result = `<testsuite tests="1"><testcase classname="billing" name="invoice"><system-out>test output stays local</system-out></testcase></testsuite>`
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("draft.json", proposal)
	write("result.txt", result)
	write("empty.txt", "")
	args := []string{"release", "attest", "--file", "draft.json", "--sha256", r.SHA256, "--consumer", "checkout", "--if-response", "none", "--report", "result.txt", "--private-key", "private.pem", "--commit", "abc123"}
	reject := func(extra ...string) {
		t.Helper()
		if out, err := runCLI(t, append(args, extra...)...); err == nil || out != "" {
			t.Errorf("unexpected signature for %v: %v", extra, err)
		}
	}
	reject()
	reject("--junit-test", "billing#other")
	reject("--junit-test", "billing#invoice", "--assert-passed")
	reject("--junit-per-commit", "billing#invoice[{commit}]", "--assert-passed")
	reject("--junit-per-commit", "billing#invoice[{commit}]")
	write("failed.xml", strings.Replace(result, "</testcase>", "<failure/></testcase>", 1))
	reject("--report", "failed.xml", "--junit-test", "billing#invoice")
	write("opaque", "an independently checked report")
	if _, err := runCLI(t, append(args, "--report", "opaque", "--assert-passed")...); err != nil {
		t.Fatal(err)
	}
	args = append(args, "--junit-test", "billing#invoice")
	reject("--from-contract", "skipped")
	args = append(args, "--from-contract", r.Document.Interfaces[0].BaselineContractID)
	reject("--commit", "")
	reject("--commit", "another")
	reject("--spec", "public=result.txt")
	reject("--spec", "other=shop.graphql")
	reject("--spec", "public=shop.graphql", "--spec", "public=shop.graphql")
	reject("--private-key", "public.pem")
	reject("--report", "empty.txt")
	reject("--consumer", "control")
	reject("--sha256", strings.Repeat("0", 64))
	reject("--if-response", "")
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, invalid := range []string{"", "main", "abc123", strings.Repeat("0", 40), strings.Repeat("g", 40), strings.ToUpper(b)} {
		reject("--consumer-commit", invalid)
	}
	reject("--consumer-commit", a, "--consumer-commit", a)
	var requests atomic.Int32
	oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if req.URL.Path != "/api/v1/changesets/"+r.Document.ChangeSetID+"/approve-with-evidence" {
			t.Errorf("unsafe fallback %s", req.URL.Path)
		}
		body, err := io.ReadAll(req.Body)
		if err != nil || strings.Contains(string(body), "test output stays local") || strings.Contains(string(body), "PRIVATE KEY") || !strings.Contains(string(body), "attestations") {
			t.Error("expected only the public statement")
		}
		http.NotFound(w, req)
	}))
	defer oldServer.Close()
	t.Setenv("TESSERA_API_KEY", "")
	out, err := runCLI(t, append(args, "--spec", "public=shop.graphql")...)
	if err != nil || strings.Contains(out, "test output stays local") || strings.Contains(out, "PRIVATE KEY") || !strings.Contains(out, fmt.Sprintf("%x", sha256.Sum256([]byte(result)))) {
		t.Fatal("failed to sign report", err)
	}
	write("proof.json", out)
	verify := []string{"release", "verify-check", "--file", "draft.json", "--sha256", r.SHA256, "--if-response", "none", "--trusted-key", "checkout=public.pem", "--report", "result.txt", "--attestation", "proof.json"}
	verify = append(verify, "--junit-test", "billing#invoice")
	if _, err := runCLI(t, append(verify, "--from-contract", "skipped")...); err == nil {
		t.Fatal("verified another deployment baseline")
	}
	verify = append(verify, "--from-contract", r.Document.Interfaces[0].BaselineContractID)
	if _, err := runCLI(t, append(verify, "--junit-test", "billing#other")...); err == nil {
		t.Fatal("accepted absent test")
	}
	if text, err := runCLI(t, verify...); err != nil || !strings.Contains(text, "No approval submitted") {
		t.Fatalf("verify before approval: %q %v", text, err)
	}
	if !strings.Contains(out, "consumer-check.passed/v1") || strings.Contains(out, "consumer_commits") {
		t.Fatal("unexpected change to original signing format")
	}
	const pin = "--require-consumer-commit"
	if _, err := runCLI(t, append(verify, pin, "checkout="+a)...); err == nil {
		t.Fatal("legacy signature passed a revision requirement")
	}
	multi, err := runCLI(t, append(args, "--consumer-commit", b, "--consumer-commit", a)...)
	if err != nil || !strings.Contains(multi, "consumer-check.passed/v2") || strings.Index(multi, a) > strings.Index(multi, b) {
		t.Fatal("expected canonical consumer revisions", err)
	}
	write("multi.json", multi)
	covered := slices.Clone(verify)
	covered[slices.Index(covered, "proof.json")] = "multi.json"
	if _, err := runCLI(t, append(covered, pin, "checkout="+b, pin, "checkout="+a)...); err != nil {
		t.Fatal(err)
	}
	t.Run("pin the tested producer outputs independently of the commit", func(t *testing.T) {
		const sign, require = "--producer-artifact", "--require-producer-artifact"
		api := "api=sha256:" + strings.Repeat("1", 64)
		worker := "worker=sha256:" + strings.Repeat("2", 64)
		second := "api=sha256:" + strings.Repeat("3", 64)
		reject(sign, api, sign, second)
		reject(sign, "api=latest")
		if _, err := runCLI(t, append(slices.Clone(covered), require, api)...); err == nil {
			t.Fatal("old signed statement carried no producer outputs")
		}
		reject(sign, api)
		measured := []string{"--report", "outputs.xml", "--junit-test", "billing#ran {artifact:api} {artifact:worker}"}
		write("outputs.xml", `<testsuite><testcase classname="billing" name="invoice"/><testcase classname="billing" name="ran `+api+" "+worker+`"/></testsuite>`)
		signArgs := append(slices.Clone(args), measured...)
		if _, err := runCLI(t, append(slices.Clone(signArgs), sign, worker, sign, second)...); err == nil || !strings.Contains(err.Error(), "expected exactly one passing case") {
			t.Fatal("relabeled old report", err)
		}
		signed, err := runCLI(t, append(signArgs, sign, worker, sign, api, "--consumer-commit", a)...)
		if err != nil || !strings.Contains(signed, "tessera.consumer-check.passed/v3") || strings.Index(signed, api) > strings.Index(signed, worker) {
			t.Fatal(err, signed)
		}
		write("artifact.json", signed)
		check := slices.Clone(verify)
		check[slices.Index(check, "proof.json")] = "artifact.json"
		check[slices.Index(check, "result.txt")] = "outputs.xml"
		check = append(check, measured[2:]...)
		check = append(check, pin, "checkout="+a)
		test := func(more ...string) (string, error) { return runCLI(t, append(slices.Clone(check), more...)...) }
		for _, extra := range [][]string{nil, {require, api}, {require, worker, require, second}, {require, api, require, api}} {
			if _, err := test(extra...); err == nil {
				t.Fatal("wrong build accepted", extra)
			}
		}
		if out, err := test(require, worker, require, api, "-f", "json"); err != nil || !strings.Contains(out, "checked_producer_artifacts") || !strings.Contains(out, api) || !strings.Contains(out, worker) {
			t.Fatal(err, out)
		}
		write("artifact.json", strings.Replace(signed, api, second, 1))
		if _, err := test(require, worker, require, api); err == nil {
			t.Fatal("substituted signed digest accepted")
		}
	})
	// A single generic pass can cover a signed assertion for both builds.
	// A deployment can independently require case evidence for each one.
	const option = "--junit-per-commit"
	const selector = "billing#decode[{commit}]"
	if _, err := runCLI(t, append(covered, pin, "checkout="+a, pin, "checkout="+b, option, selector)...); err == nil {
		t.Fatal("accepted generic report under build policy")
	}
	caseFor := func(sha string) string { return `<testcase classname="billing" name="decode[` + sha + `]"/>` }
	report := func(cases string) string {
		return `<testsuite><testcase classname="billing" name="invoice"/>` + cases + `</testsuite>`
	}
	matrix := append(slices.Clone(args), "--report", "both.xml", option, selector, "--consumer-commit", a, "--consumer-commit", b)
	for _, cases := range []string{caseFor(a), caseFor(b), caseFor(a) + caseFor(b) + caseFor(b)} {
		write("both.xml", report(cases))
		if text, err := runCLI(t, matrix...); err == nil || text != "" {
			t.Fatal("signed incomplete or duplicate matrix", text, err)
		}
	}
	write("both.xml", report(caseFor(a)+caseFor(b)))
	proof, err := runCLI(t, matrix...)
	if err != nil {
		t.Fatal(err)
	}
	write("both.json", proof)
	checked := append(slices.Clone(verify), pin, "checkout="+b, pin, "checkout="+a, option, selector)
	checked[slices.Index(checked, "proof.json")] = "both.json"
	checked[slices.Index(checked, "result.txt")] = "both.xml"
	if _, err := runCLI(t, checked...); err != nil {
		t.Fatal(err)
	}
	write("both.xml", report(caseFor(b)+caseFor(a)))
	if _, err := runCLI(t, checked...); err == nil {
		t.Fatal("accepted changed report with matching cases")
	}
	for _, bad := range []string{"other=" + a, a, "checkout=", "checkout=" + strings.Repeat("f", 40)} {
		if _, err := runCLI(t, append(covered, pin, "checkout="+a, pin, bad)...); err == nil {
			t.Fatal("accepted unverified consumer commit", bad)
		}
	}
	for _, changed := range [][]string{{"--sha256", strings.Repeat("0", 64)}, {"--if-response", "other"}, {"--report", "empty.txt"}} {
		if _, err := runCLI(t, append(verify, changed...)...); err == nil {
			t.Errorf("accepted changed argument %v", changed)
		}
	}
	write("bad.json", strings.Replace(out, "{", `{"unexpected":"data",`, 1))
	for _, file := range []string{"bad.json", "private.pem", "result.txt", "proof.json"} {
		if _, err := runCLI(t, "changeset", "ack", r.Document.ChangeSetID, "--consumer", "checkout", "--response", "approved", "--if-response", "none", "--attestation", file, "--server", oldServer.URL); err == nil {
			t.Fatal("unexpected legacy acceptance", file)
		} else if file == "proof.json" && !strings.Contains(err.Error(), "SIGNED_APPROVAL_UNAVAILABLE") {
			t.Fatalf("expected upgrade guidance, got %v", err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("got %d requests, expected one public statement", requests.Load())
	}
}

func TestProposalSourcesAreAtomic(t *testing.T) {
	t.Chdir(t.TempDir())
	doc := coordinator.ReleaseDocument{}
	for _, name := range []string{"public", "private"} {
		if err := os.WriteFile(name, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		doc.Interfaces = append(doc.Interfaces, coordinator.ReleaseInterface{Name: name, SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(name)))})
	}
	check := func(specs []string) error {
		sources, err := releaseSourceDigests(t.Context(), doc, specs, "", true)
		if err != nil {
			return err
		}
		return doc.CheckSources(sources)
	}
	if err := check([]string{"private=private", "public=public"}); err != nil {
		t.Fatal(err)
	}
	for _, specs := range [][]string{{"public=public"}, {"public=public", "public=public"}, {"private=public", "public=private"}} {
		if check(specs) == nil {
			t.Errorf("accepted %v", specs)
		}
	}
}
