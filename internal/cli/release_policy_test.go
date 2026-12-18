package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func writePolicyInput(t *testing.T, file, body string) string {
	t.Helper()
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
}

func TestDeploymentPolicyOffline(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("TESSERA_SERVER", "http://127.0.0.1:1")
	const good = `{"version":1,"service_id":"orders","environment":"prod","require":["build_review","spec","freeze_callers"]}`
	digest := writePolicyInput(t, "terms.json", good+"\n")
	var buf bytes.Buffer
	cmd := newReleaseCmd()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"policy", "terms.json", "-f", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Policy deploymentPolicy `json:"policy"`
		Digest string           `json:"policy_sha256"`
	}
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil || result.Digest != digest || result.Policy.Service != "orders" {
		t.Fatal(err, buf.String())
	}
	var p coordinator.ReleasePolicy
	c := callerPolicy{breaking: true}
	if result.Policy.enforce(&p, &c, nil, "") == nil {
		t.Fatal("missing spec accepted")
	}
	if err := result.Policy.enforce(&p, &c, []string{"orders.yaml"}, ""); err != nil || !p.RequireBuildReview || !c.freeze || !c.breaking {
		t.Fatal(err, p, c)
	}
	writePolicyInput(t, "terms.json", good)
	for _, test := range []struct {
		flags  []string
		reason string
	}{
		{[]string{"--policy", "terms.json"}, "provide --policy"},
		{[]string{"--policy-sha256", digest}, "provide --policy"},
		{[]string{"--policy", "terms.json", "--policy-sha256", digest}, "differ from the approved digest"},
	} {
		cmd := newReleaseCmd()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs(append([]string{"gate"}, test.flags...))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), test.reason) {
			t.Errorf("%v: %v", test.flags, err)
		}
	}
}

func TestDeploymentPolicyStrictJSON(t *testing.T) {
	t.Chdir(t.TempDir())
	const prefix = `{"version":1,"service_id":"orders","environment":"prod",`
	const valid = `"require":["authenticated"]}`
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	check := `{"consumer_id":"reader","verification_key":"` + key + `","junit_per_commit":["test#v {commit}"]}`
	for _, v := range []string{
		prefix + valid, prefix + `"checks":[` + check + `]}`,
	} {
		writePolicyInput(t, "terms", v)
		if _, _, err := readDeploymentPolicy("terms"); err != nil {
			t.Fatal(err)
		}
	}
	for i, v := range []string{
		"null", "{}", prefix + valid + "{}", prefix + valid + "!", prefix + valid + "\xff",
		prefix + valid + strings.Repeat(" ", 256<<10),
		strings.Replace(prefix+valid, `"prod"`, `"pro\u001bd"`, 1),
		strings.Replace(prefix+valid, "1", "2", 1),
		prefix + `"service_id":"other",` + valid,
		prefix + `"service_\u0069d":"other",` + valid,
		prefix + `"Service_id":"other",` + valid,
		prefix + `"server":"https://wrong",` + valid,
		prefix + `"require":[]}`, prefix + `"require":["unknown"]}`, prefix + `"require":["spec","spec"]}`,
		prefix + `"agreements":["id=oops"]}`, prefix + `"require":null}`, prefix + `"require":[null]}`,
		prefix + `"checks":[null]}`, prefix + `"checks":[` + check + "," + check + `]}`,
		prefix + `"checks":[` + strings.Replace(check, key, "file.pem", 1) + `]}`,
		prefix + `"checks":[` + strings.Replace(check, "{", `{"Consumer_id":"other",`, 1) + `]}`,
		prefix + `"checks":[` + strings.Replace(check, "{", `{"verification_key":"bad",`, 1) + `]}`,
		prefix + `"checks":[` + strings.Replace(check, "{", `{"report":"a.xml",`, 1) + `]}`,
		prefix + `"checks":[` + strings.Replace(check, "junit_per_commit", "junit_test", 1) + `]}`,
		prefix + `"checks":[` + strings.Replace(check, "{commit}", "{commit} {serving}", 1) + `]}`,
		prefix + `"checks":[` + strings.Replace(check, "{commit}", "{producer}", 1) + `]}`,
	} {
		writePolicyInput(t, "terms", v)
		if _, _, err := readDeploymentPolicy("terms"); err == nil {
			t.Errorf("accepted invalid policy %d", i)
		}
	}
}

func TestDeploymentPolicyReports(t *testing.T) {
	t.Chdir(t.TempDir())
	build := strings.Repeat("d", 40)
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	pins := buildPins{commits: []string{"mobile=" + build}, checks: []policyCheck{
		{Consumer: "mobile", Key: key, PerCommit: []string{"test#reads {commit}"}},
		{Consumer: "billing", Key: key, Tests: []string{"test#bills"}},
	}}
	report := func(file, name string) string {
		return writePolicyInput(t, file, `<testsuite tests="1"><testcase classname="test" name="`+name+`"/></testsuite>`)
	}
	first := report("first", "reads "+build)
	second := report("second", "bills")
	files := []string{"first", "second"}
	checks, err := pins.trustedChecks(nil, files, nil, nil, "")
	if err != nil || len(checks) != 2 || checks[0].ConsumerID != "mobile" || checks[0].ReportSHA256 != first || checks[1].ReportSHA256 != second {
		t.Fatal(checks, err)
	}
	for _, bad := range [][]string{nil, {"first"}, {"second", "first"}, {"first", "first"}} {
		if _, err := pins.trustedChecks(nil, bad, nil, nil, ""); err == nil {
			t.Errorf("accepted reports %q", bad)
		}
	}
	if _, err := pins.trustedChecks([]string{"mobile=key.pem"}, files, nil, nil, ""); err == nil || !strings.Contains(err.Error(), "already specify") {
		t.Fatal(err)
	}
	if _, err := pins.trustedChecks(nil, files, []string{"test#bills"}, nil, ""); err == nil {
		t.Fatal("replaced policy selector")
	}
}

func TestProtectedTraceWindow(t *testing.T) {
	t.Chdir(t.TempDir())
	const body = `{"version":1,"service_id":"orders","environment":"prod","max_breaking_trace_age":%s}`
	for _, bad := range []string{`""`, `0`, `null`, `"0"`, `"-1h"`, `"120"`, `"never"`} {
		writePolicyInput(t, "trace.json", fmt.Sprintf(body, bad))
		if _, _, err := readDeploymentPolicy("trace.json"); err == nil {
			t.Fatal(bad)
		}
	}
	writePolicyInput(t, "trace.json", fmt.Sprintf(body, `"24h"`))
	p, _, err := readDeploymentPolicy("trace.json")
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[time.Duration]time.Duration{0: 24 * time.Hour, time.Hour: time.Hour, 72 * time.Hour: 24 * time.Hour} {
		c := callerPolicy{traceAge: in}
		if err := p.enforce(&coordinator.ReleasePolicy{}, &c, nil, ""); err != nil || !c.traces || c.traceAge != want {
			t.Fatal(c, err)
		}
	}
}
