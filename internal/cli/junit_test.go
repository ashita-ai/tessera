package cli

import (
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestJUnitReportRequiresNamedCases(t *testing.T) {
	t.Chdir(t.TempDir())
	const one = `<testcase classname="billing.orders" name="test_decode[state=paid]" time="0.01"/>`
	const two = `<testcase classname="billing.orders" name="test_empty" status="run" result="completed"><system-out><![CDATA[<failure/>]]></system-out></testcase>`
	const report = `<?xml version="1.0" encoding="utf-8"?><testsuites tests="2"><testsuite name="pytest" failures="0" errors="0" skipped="0" tests="2"><properties><property name="note" value="local"/></properties>` + one + two + `</testsuite></testsuites>`
	cases := []junitCase{{"billing.orders", "test_decode[state=paid]"}, {"billing.orders", "test_empty"}}
	contents := report + " \n\t"
	if err := os.WriteFile("report.xml", []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := reportDigest("report.xml", cases)
	if err != nil || digest != fmt.Sprintf("%x", sha256.Sum256([]byte(contents))) {
		t.Fatal(digest, err)
	}

	invalid := []string{
		"", `<testsuite/>`, report + report, report + "junk", report[:len(report)-1],
		strings.Replace(report, `tests="2"`, `tests="1"`, 1),
		strings.Replace(report, `tests="2"`, `tests="unknown"`, 1),
		strings.Replace(report, one, two, 1),
		strings.Replace(report, "test_empty", "test_absent", 1),
		strings.Replace(report, "billing.orders", "other", 1),
		strings.Replace(report, `result="completed"`, `result="skipped"`, 1),
		strings.Replace(report, `status="run"`, `status="notrun"`, 1),
		strings.Replace(report, `status="run"`, `status="run" status="run"`, 1),
		strings.Replace(report, `status="run"`, `other:status="run"`, 1),
		strings.Replace(report, `status="run"`, `outcome="failure"`, 1),
		`<testsuite>` + one + one + two + `</testsuite>`,
		`<!DOCTYPE testsuites>` + report,
		strings.Repeat("<testsuite>", 65) + one + two + strings.Repeat("</testsuite>", 65),
		`<testsuite><properties>` + one + two + `</properties></testsuite>`,
		`<testsuite><testcase name="other"><error/></testcase>` + one + two + `</testsuite>`,
		strings.Replace(report, `</testcase>`, `<private-detail>`, 1),
	}
	for _, field := range []string{"skipped", "disabled", "errors", "failures", "retries", "flaky"} {
		invalid = append(invalid, `<testsuite `+field+`="1">`+one+two+`</testsuite>`)
	}
	for _, tag := range []string{"failure", "error", "skipped", "rerunFailure", "flakyError", "rerunError", "flakyFailure", "unknown"} {
		invalid = append(invalid, strings.Replace(report, `</testcase>`, "<"+tag+` message="private-detail"/></testcase>`, 1))
	}
	for i, s := range invalid {
		if err := checkJUnit(strings.NewReader(s), cases); err == nil || strings.Contains(err.Error(), "private-detail") {
			t.Errorf("invalid report %d: %v", i, err)
		}
	}
}

func TestJUnitReportSelection(t *testing.T) {
	files := []string{"alpha.xml", "beta.xml"}
	got, err := junitSelectors(files, []string{"beta.xml=billing#invoice[amount=2]", "alpha.xml=shop#index", "beta.xml=billing#round"})
	if err != nil || !slices.Equal(got[1], []junitCase{{"billing", "invoice[amount=2]"}, {"billing", "round"}}) || !slices.Equal(got[0], []junitCase{{"shop", "index"}}) {
		t.Fatal(got, err)
	}
	for _, files := range [][]string{nil, {"beta.xml", "beta.xml"}, {"other.xml", "alpha.xml"}, {"beta.xml"}} {
		if _, err := junitSelectors(files, []string{"beta.xml=billing#invoice"}); err == nil {
			t.Fatal("unbound test", files)
		}
	}
	for _, selector := range []string{"", "test", "#name", "class#", "   #t"} {
		if _, err := junitSelectors([]string{"report"}, []string{selector}); err == nil {
			t.Fatal("invalid selector", selector)
		}
	}
}

func FuzzJUnit(f *testing.F) {
	f.Add(`<testsuite><testcase classname="billing" name="invoice"/></testsuite>`)
	f.Add(`<testsuite tests="0"><testcase name="invoice"><error/></testcase></testsuite>`)
	f.Fuzz(func(t *testing.T, doc string) {
		if len(doc) > 1<<16 {
			return
		}
		cases := []junitCase{{"billing", "invoice"}}
		if err := checkJUnit(strings.NewReader(doc), cases); err == nil {
			if checkJUnit(strings.NewReader(doc+"<testsuite/>"), cases) == nil {
				t.Fatal("accepted second suite root")
			}
		}
	})
}

func TestJUnitUngroupedNodeCases(t *testing.T) {
	cases := []junitCase{{"test", "invoice"}}
	failed := `<testsuites><testcase name="invoice" classname="test" failure="private-detail"><failure/></testcase></testsuites>`
	if err := checkJUnit(strings.NewReader(failed), cases); err == nil || !strings.Contains(err.Error(), "failed") || strings.Contains(err.Error(), "private-detail") {
		t.Fatal(err)
	}
	for _, body := range []string{"", `<skipped type="todo" message="true"/>`, `<failure type="testCodeFailure"/>`} {
		doc := `<testsuites><testcase name="invoice" time="0.01" classname="test">` + body + `</testcase><!-- tests 1 --></testsuites>`
		if err := checkJUnit(strings.NewReader(doc), cases); (err == nil) != (body == "") {
			t.Fatal(body, err)
		}
	}
}

func TestJUnitRequirementsPerConsumer(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 64)
	reports := []string{"one.xml", "two.xml"}
	builds := [][]string{{a}, {b}}
	got, err := junitRequirements(reports, []string{"one.xml=reader#health"}, []string{"two.xml=reader.{commit}#test", "one.xml=client#decode[{commit}]"}, builds, "")
	if err != nil || !slices.Equal(got[0], []junitCase{{"reader", "health"}, {"client", "decode[" + a + "]"}}) || !slices.Equal(got[1], []junitCase{{"reader." + b, "test"}}) {
		t.Fatal(got, err)
	}
	for _, invalid := range []string{"other.xml=r#n[{commit}]", "one.xml=r#n", "one.xml=r{commit}#n{commit}", "r#n[{commit}]", "one.xml=r{commit}#"} {
		if _, err := junitRequirements(reports, nil, []string{invalid}, builds, ""); err == nil {
			t.Fatal(invalid)
		}
	}
	for _, in := range [][][]string{nil, {{a}, nil}, {{a}, {"main"}}} {
		if _, err := junitRequirements(reports, nil, []string{"two.xml=r#n[{commit}]"}, in, ""); err == nil {
			t.Fatal(in)
		}
	}
}

func TestJUnitReaderAndProducerRevisions(t *testing.T) {
	a, b, p := strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 40)
	const rule = "status.{producer}#reads finished [{commit}]"
	compile := func(producer string, selector string) ([][]junitCase, error) {
		return junitRequirements([]string{"result.xml"}, nil, []string{selector}, [][]string{{a, b}}, producer)
	}
	expected, err := compile(p, rule)
	if err != nil || !slices.Equal(expected[0], []junitCase{{"status." + p, "reads finished [" + a + "]"}, {"status." + p, "reads finished [" + b + "]"}}) {
		t.Fatal(expected, err)
	}
	row := func(sha, reader, scenario string) string {
		return `<testcase classname="status.` + sha + `" name="reads ` + scenario + ` [` + reader + `]"/>`
	}
	for _, test := range []struct {
		name, extra string
		ok          bool
	}{
		{"both", row(p, b, "finished"), true},
		{"old server", row(a, b, "finished"), false},
		{"wrong value", row(p, b, "failing"), false},
		{"swapped", row(b, p, "finished"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			report := "<testsuite>" + row(p, a, "finished") + test.extra + "</testsuite>"
			if err := checkJUnit(strings.NewReader(report), expected[0]); (err == nil) != test.ok {
				t.Fatal(err)
			}
		})
	}
	for _, bad := range []string{"", "main", strings.Repeat("z", 40), strings.Repeat("0", 64), strings.ToUpper(p)} {
		if _, err := compile(bad, rule); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, err := compile(p, rule+"{producer}"); err == nil {
		t.Fatal("ambiguous producer")
	}
}

func TestJUnitServingBuilds(t *testing.T) {
	candidate, prior := strings.Repeat("a", 40), strings.Repeat("b", 64)
	readers := []string{strings.Repeat("c", 40), strings.Repeat("d", 40)}
	const selector = "reader.{commit}#after {producer} served by {serving}"
	expect, err := junitRequirements([]string{"reader.xml"}, nil, []string{selector}, [][]string{readers}, candidate, prior, candidate, prior)
	if err != nil || len(expect[0]) != 4 {
		t.Fatal(expect, err)
	}
	var cases []string
	for _, reader := range readers {
		for _, server := range []string{candidate, prior} {
			cases = append(cases, `<testcase classname="reader.`+reader+`" name="after `+candidate+` served by `+server+`"/>`)
		}
	}
	check := func(rows []string) error {
		return checkJUnit(strings.NewReader("<testsuite>"+strings.Join(rows, "")+"</testsuite>"), expect[0])
	}
	if err := check(cases); err != nil {
		t.Fatal(err)
	}
	for i := range cases {
		short := slices.Delete(slices.Clone(cases), i, i+1)
		if err := check(short); err == nil {
			t.Errorf("accepted missing pair %d", i)
		}
		if err := check(append(slices.Clone(cases), cases[i])); err == nil {
			t.Errorf("accepted duplicate pair %d", i)
		}
		bad := slices.Clone(cases)
		bad[i] = strings.Replace(bad[i], "after "+candidate, "after "+prior, 1)
		if err := check(bad); err == nil {
			t.Errorf("accepted previous migration for pair %d", i)
		}
	}
	for _, params := range []struct {
		serving   []string
		templates []string
	}{
		{nil, []string{selector}},
		{[]string{prior}, nil},
		{[]string{prior}, []string{"reader#case {producer} {commit}"}},
		{[]string{prior}, []string{"reader#case {serving} {commit}"}},
		{[]string{prior}, []string{selector + "{serving}"}},
		{[]string{prior[:8]}, []string{selector}},
		{[]string{strings.Repeat("0", 40)}, []string{selector}},
		{make([]string, 33), []string{selector}},
	} {
		if _, err := junitRequirements([]string{"reader.xml"}, nil, params.templates, [][]string{readers}, candidate, params.serving...); err == nil {
			t.Errorf("accepted %+v", params)
		}
	}
	if _, err := junitRequirements([]string{"one.xml", "two.xml"}, nil, []string{"one.xml=" + selector}, [][]string{readers, readers}, candidate, prior); err == nil {
		t.Fatal("second report missing serving cases")
	}
}

func TestJUnitArtifactNames(t *testing.T) {
	api := "api=sha256:" + strings.Repeat("1", 64)
	worker := "worker=sha256:" + strings.Repeat("2", 64)
	commit := strings.Repeat("a", 40)
	pins := []string{api, worker}
	reports := []string{"one", "two"}
	got, err := junitRequirements(reports, []string{"one=ci#served {artifact:worker}", "two=ci#both {artifact:api} {artifact:worker}"}, []string{"one=ci#read {commit} on {artifact:api}"}, [][]string{{commit}, nil}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := bindJUnitArtifacts(got, pins); err != nil {
		t.Fatal(err)
	}
	if got[0][1].name != "read "+commit+" on "+api || got[0][0].name != "served "+worker || got[1][0].name != "both "+api+" "+worker {
		t.Fatal(got)
	}
	for _, bad := range [][]string{
		{"one=ci#{artifact:api}", "two=ci#{artifact:worker}"},
		{"one=ci#{artifact:api} {artifact:worker}"},
		{"one=ci#{artifact:api} {artifact:worker}", "two=ci#{artifact:api} {artifact:worker} {artifact:unknown}"},
		{"one=ci#{artifact:api} {artifact:api} {artifact:worker}", "two=ci#{artifact:api} {artifact:worker}"},
		{"one={artifact:api}#case {artifact:worker}", "two=ci#{artifact:api} {artifact:worker}"},
	} {
		tests, err := junitSelectors(reports, bad)
		if err != nil {
			t.Fatal(err)
		}
		if err := bindJUnitArtifacts(tests, pins); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}
