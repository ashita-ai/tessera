package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestReleasePlanAgainstDeployedReaders(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("TESSERA_SERVER", "http://127.0.0.1:1")
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	const selector = "orders#paid {commit} on {serving} after {producer} {artifact:api}"
	digest := writePolicyInput(t, "terms.json", fmt.Sprintf(`{"version":1,"service_id":"orders","environment":"prod","checks":[
 {"consumer_id":"billing","verification_key":%q,"junit_per_commit":[%q]},
 {"consumer_id":"audit","verification_key":%q,"junit_per_commit":[%q]}]}`, key, selector, key, selector))
	const file = "terms.json"
	build := func(s string) string { return strings.Repeat(s, 40) }
	head, live, a, b := build("a"), build("b"), build("c"), build("d")
	artifact := "api=sha256:" + strings.Repeat("9", 64)
	args := []string{"--policy-sha256", digest, "--commit", head, "--serving-commit", live,
		"--require-consumer-commit", "billing=" + a, "--require-consumer-commit", "billing=" + b,
		"--require-consumer-commit", "audit=" + a, "--require-producer-artifact", artifact}
	run := func(more ...string) (releasePlan, error) {
		t.Helper()
		var buf bytes.Buffer
		cmd := newReleaseCmd()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetOut(&buf)
		cmd.SetArgs(append(append([]string{"plan", file, "-f", "json"}, args...), more...))
		err := cmd.Execute()
		var got releasePlan
		if buf.Len() > 0 {
			if strings.Contains(buf.String(), "DO_NOT_ECHO") || strings.Contains(buf.String(), key) {
				t.Fatal("leaked unrelated XML or public key")
			}
			if e := json.Unmarshal(buf.Bytes(), &got); e != nil {
				t.Fatal(e, buf.String())
			}
		}
		return got, err
	}
	first, err := run("--limit", "4")
	if err != nil || first.Required != 6 || first.Status != "planned" || first.Next != 4 || len(first.Cases) != 4 || first.Cases[3].Report != 1 || first.Cases[3].Consumer != "billing" || first.Cases[3].Name != "paid "+b+" on "+live+" after "+head+" "+artifact {
		t.Fatalf("first page %+v %v", first, err)
	}
	last, err := run("--offset", "4")
	if err != nil || last.Required != 6 || last.Next != 0 || len(last.Cases) != 2 || last.Cases[0].Consumer != "audit" || last.Cases[0].Report != 2 {
		t.Fatal(last, err)
	}
	write := func(path string, rows ...plannedCase) {
		t.Helper()
		xml := "<testsuite>"
		for _, c := range rows {
			xml += fmt.Sprintf(`<testcase classname="%s" name="%s"/>`, c.Class, c.Name)
		}
		xml += "<system-out>DO_NOT_ECHO</system-out></testsuite>"
		if err := os.WriteFile(path, []byte(xml), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const billing = "billing.xml"
	const audit = "audit.xml"
	reports := []string{"--report", billing, "--report", audit}
	write(billing, first.Cases[0], first.Cases[0], first.Cases[1], first.Cases[2])
	write(audit, last.Cases...)
	short, err := run(append(reports, "--limit", "1")...)
	if err == nil || short.Status != "incomplete" || short.Matched != 4 || short.Missing != 1 || short.Duplicate != 1 || short.Next != 1 || len(short.Cases) != 1 || short.Cases[0].Status != "duplicate" {
		t.Fatal(short, err)
	}
	short, err = run(append(reports, "--offset", "1")...)
	if err == nil || len(short.Cases) != 1 || short.Cases[0].Status != "missing" || short.Cases[0].Name != first.Cases[3].Name {
		t.Fatal(short, err)
	}
	write(billing, first.Cases...)
	good, err := run(reports...)
	if err != nil || good.Status != "reports_match" || len(good.Cases) != 0 || good.Matched != 6 || good.PolicySHA256 != digest || !strings.Contains(good.Scope, "unchecked") {
		t.Fatal(good, err)
	}
	for _, bad := range [][]string{{"--limit", "0"}, {"--limit", "51"}, {"--offset", "-1"}, {"--policy-sha256", strings.Repeat("0", 64)}, {"--report", billing}, {"--commit", "HEAD"}, {"--require-consumer-commit", "other=" + b}} {
		if _, err := run(bad...); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	for _, invalid := range []string{"<failure>DO_NOT_ECHO</failure>", "<skipped/>", "<error/>", "<system-out>DO_NOT_ECHO"} {
		writePolicyInput(t, audit, "<testsuite>"+invalid+"</testsuite>")
		r, err := run(reports...)
		if err == nil || r.Status != "" || strings.Contains(err.Error(), "DO_NOT_ECHO") {
			t.Fatalf("invalid XML returned %+v %v", r, err)
		}
	}
}

func TestCollidingJUnitNames(t *testing.T) {
	sha := strings.Repeat("b", 40)
	rules := policyCheck{Consumer: "orders", Tests: []string{"ci#reads " + sha}, PerCommit: []string{"ci#reads {commit}"}}
	pins := buildPins{checks: []policyCheck{rules}, commits: []string{"orders=" + sha}}
	if _, err := planCases(pins, "", nil, 0, 8); err == nil || !strings.Contains(err.Error(), "same JUnit case") {
		t.Fatalf("colliding plan: %v", err)
	}
	if _, err := pins.trustedChecks(nil, []string{"missing.xml"}, nil, nil, ""); err == nil || !strings.Contains(err.Error(), "same JUnit case") {
		t.Fatalf("verification drift: %v", err)
	}
	// An ad-hoc request may repeat the same selector but the XML still
	// has to contain exactly one corresponding execution.
	const xml = `<testsuite><testcase classname="a" name="b"/></testsuite>`
	if err := checkJUnit(strings.NewReader(xml), []junitCase{{"a", "b"}, {"a", "b"}}); err != nil {
		t.Fatal(err)
	}
}
