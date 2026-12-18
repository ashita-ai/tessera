package cli

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// JUnit is a family of formats. Accept a small, explicit subset and check
// individual cases as well as suite counters. Never echo report contents:
// even an XML syntax error can contain fragments of application output.
const maxJUnitBytes = 64 << 20
const junitBuildHelp = "Require CLASS#NAME once per pinned consumer revision. Use {commit} for the consumer Git SHA and optionally {producer} for the receipt's producer SHA. Add {serving} for --serving-commit and {artifact:NAME} for pinned outputs. Prefix FILE= with multiple reports (repeatable)"
const junitHelp = "Require a passing JUnit CLASS#NAME. Include {artifact:NAME} for each pinned output. Prefix FILE= with multiple reports (repeatable)"

type junitCase struct{ class, name string }

const servingCommitHelp = "Require JUnit cases with {serving} for this live producer commit and the candidate under the candidate change (repeat per live build)"

type checkedBuilds struct {
	PolicySHA256 string   `json:"policy_sha256,omitempty"`
	Consumers    []string `json:"checked_consumer_commits"`
	Artifacts    []string `json:"checked_producer_artifacts,omitempty"`
	Serving      []string `json:"checked_serving_commits,omitempty"`
}

func (c junitCase) count(token string) int {
	return strings.Count(c.class, token) + strings.Count(c.name, token)
}

func (c junitCase) fill(token, value string) junitCase {
	return junitCase{strings.Replace(c.class, token, value, 1), strings.Replace(c.name, token, value, 1)}
}

// The registry describes the candidate. Only the deployer can supply the
// other builds still serving requests, including a rollback target.
func servingBuilds(producer string, serving []string) []string {
	if len(serving) == 0 {
		return nil
	}
	out := []string{producer}
	for _, rev := range serving {
		if !slices.Contains(out, rev) {
			out = append(out, rev)
		}
	}
	return out
}

// Resolve selectors against the local signing or deployment inputs. Taking
// the build list from a report could silently omit a deployed reader.
func junitRequirements(reports, exact, perBuild []string, commits [][]string, producer string, serving ...string) ([][]junitCase, error) {
	tests, err := junitSelectors(reports, exact)
	if err != nil {
		return nil, err
	}
	if len(serving) > 32 {
		return nil, errors.New("at most 32 --serving-commit values may be checked together")
	}
	for _, rev := range serving {
		if !domain.FullGitCommit(rev) {
			return nil, errors.New("--serving-commit requires a full lowercase Git hash")
		}
	}
	if len(serving) > 0 && len(perBuild) == 0 {
		return nil, errors.New("--serving-commit requires --junit-per-commit with {serving}, {producer} and {commit}")
	}
	if len(perBuild) == 0 {
		return tests, nil
	}
	templates, err := parseJUnitSelectors(reports, perBuild, "--junit-per-commit")
	if err != nil {
		return nil, err
	}
	servers := servingBuilds(producer, serving)
	for i, list := range templates {
		covered := false
		remaining := maxJUnitBytes
		for _, test := range list {
			if test.count("{commit}") != 1 {
				return nil, errors.New("--junit-per-commit needs exactly one {commit} in CLASS#NAME")
			}
			if n := test.count("{producer}"); n != 0 {
				if n != 1 {
					return nil, errors.New("--junit-per-commit supports at most one {producer} in CLASS#NAME")
				}
				if !domain.FullGitCommit(producer) {
					return nil, errors.New("--junit-per-commit with {producer} needs a full lowercase producer Git hash in the receipt")
				}
			}
			if i >= len(commits) || len(commits[i]) == 0 {
				return nil, errors.New("--junit-per-commit needs --consumer-commit when signing or --require-consumer-commit for the matching report when verifying")
			}
			if len(commits[i]) > 32 {
				return nil, errors.New("at most 32 consumer commits may be checked together")
			}
			versions := []string{""}
			if n := test.count("{serving}"); n != 0 {
				if n != 1 || test.count("{producer}") != 1 || len(servers) == 0 {
					return nil, errors.New("use exactly one {serving} alongside {producer} and {commit}, with --serving-commit for each deployed producer build")
				}
				versions = servers
				covered = true
			}
			test = test.fill("{producer}", producer)
			for _, sha := range commits[i] {
				if !domain.FullGitCommit(sha) {
					return nil, errors.New("--junit-per-commit needs a full consumer commit hash")
				}
				reader := test.fill("{commit}", sha)
				for _, rev := range versions {
					tc := reader.fill("{serving}", rev)
					// Bound the cross product before building the match index.
					remaining -= len(tc.class) + len(tc.name)
					if remaining < 0 {
						return nil, errors.New("expanded JUnit cases exceed the report size limit")
					}
					tests[i] = append(tests[i], tc)
				}
			}
		}
		if len(servers) > 0 && !covered {
			return nil, errors.New("--serving-commit needs a --junit-per-commit selector with {serving} for every report")
		}
	}
	return tests, nil
}

// A generic passing report can survive a rebuild. When using JUnit,
// require each pinned output in at least one selected case in each report.
// Use the complete role=digest pair so one output cannot stand in for another.
func bindJUnitArtifacts(tests [][]junitCase, pins []string) error {
	for _, list := range tests {
		covered := map[string]bool{}
		remaining := maxJUnitBytes
		for i, test := range list {
			if strings.Contains(test.name, "{artifact:") {
				for _, pin := range pins {
					name, _, _ := strings.Cut(pin, "=")
					token := "{artifact:" + name + "}"
					if strings.Contains(test.name, token) {
						covered[name] = true
						test.name = strings.Replace(test.name, token, pin, 1)
					}
				}
			}
			if test.count("{artifact:") != 0 {
				return errors.New("use {artifact:NAME} once per pinned output in a JUnit case name")
			}
			remaining -= len(test.name) + len(test.class)
			if remaining < 0 {
				return errors.New("expanded JUnit cases exceed the report size limit")
			}
			list[i] = test
		}
		if len(covered) != len(pins) {
			return errors.New("include {artifact:NAME} for each producer output in a selected JUnit case per report")
		}
	}
	return nil
}

func junitSelectors(reports, selectors []string) ([][]junitCase, error) {
	return parseJUnitSelectors(reports, selectors, "--junit-test")
}

// A single report needs only a case selector. When multiple signing keys
// have separate reports, bind each selector to its exact report argument.
func parseJUnitSelectors(reports, selectors []string, flag string) ([][]junitCase, error) {
	result := make([][]junitCase, len(reports))
	for _, value := range selectors {
		if len(reports) == 0 {
			return nil, errors.New(flag + " requires --report")
		}
		index := 0
		if len(reports) > 1 {
			path, rest, ok := strings.Cut(value, "=")
			if !ok || path == "" {
				return nil, errors.New("with multiple reports use " + flag + " FILE=CLASS#NAME")
			}
			index = -1
			for i, r := range reports {
				if path == r {
					if index >= 0 {
						return nil, errors.New(flag + " report must match a single --report argument")
					}
					index = i
				}
			}
			if index < 0 {
				return nil, errors.New(flag + " report does not match a --report argument")
			}
			value = rest
		}
		class, name, ok := strings.Cut(value, "#")
		if !ok || strings.TrimSpace(class) == "" || strings.Contains(class, "=") || strings.TrimSpace(name) == "" {
			return nil, errors.New("use an exact JUnit CLASS#NAME for " + flag)
		}
		result[index] = append(result[index], junitCase{class, name})
	}
	return result, nil
}

type junitElement struct {
	tag             string
	expected, cases int
}

func xmlChild(parent, tag string) bool {
	switch parent {
	case "":
		return tag == "testsuites" || tag == "testsuite"
	case "testsuites":
		// Node writes ungrouped cases directly under the testsuites root.
		return tag == "testsuite" || tag == "testcase" || tag == "properties"
	case "testsuite":
		return tag == "testsuite" || tag == "testcase" || tag == "properties" || tag == "system-out" || tag == "system-err"
	case "testcase":
		return tag == "properties" || tag == "system-out" || tag == "system-err"
	case "properties":
		return tag == "property"
	}
	return false
}

func wantedJUnit(required []junitCase) map[junitCase]int {
	wanted := make(map[junitCase]int, len(required))
	for _, tc := range required {
		wanted[tc] = 0
	}
	return wanted
}

func checkJUnit(r io.Reader, required []junitCase) error {
	wanted := wantedJUnit(required)
	if err := countJUnit(r, wanted); err != nil {
		return err
	}
	for _, tc := range required {
		if wanted[tc] != 1 {
			return fmt.Errorf("expected exactly one passing case for %q, found %d", tc.class+"#"+tc.name, wanted[tc])
		}
	}
	return nil
}

// Count only selected cases. Discard all counts if any suite is invalid,
// fails, or never finishes. Never copy report text into diagnostics.
func countJUnit(r io.Reader, wanted map[junitCase]int) error {
	limited := &io.LimitedReader{R: r, N: maxJUnitBytes + 1}
	decoder := xml.NewDecoder(limited)
	var stack []junitElement
	complete, declaration := false, false
	for {
		token, err := decoder.Token()
		if limited.N == 0 {
			return fmt.Errorf("JUnit report exceeds %d MiB", maxJUnitBytes>>20)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("malformed JUnit report")
		}
		parent := ""
		if len(stack) > 0 {
			parent = stack[len(stack)-1].tag
		}
		switch t := token.(type) {
		case xml.Directive:
			return errors.New("XML directives are unsupported in JUnit reports")
		case xml.ProcInst:
			if t.Target != "xml" || parent != "" || complete || declaration {
				return errors.New("unexpected XML processing instruction")
			}
			declaration = true
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 && parent != "system-out" && parent != "system-err" && parent != "property" {
				return errors.New("unexpected text in JUnit report")
			}
		case xml.StartElement:
			tag := t.Name.Local
			switch tag {
			case "failure", "error", "skipped", "flakyFailure", "flakyError", "rerunFailure", "rerunError":
				return errors.New("JUnit report contains a failed, skipped or retried case")
			}
			if complete || len(stack) >= 64 || t.Name.Space != "" || !xmlChild(parent, tag) {
				return errors.New("unsupported JUnit structure")
			}
			node := junitElement{tag: tag, expected: -1}
			attrs := map[string]string{}
			for _, attr := range t.Attr {
				k, v := attr.Name.Local, attr.Value
				if _, exists := attrs[k]; exists || attr.Name.Space != "" {
					return errors.New("ambiguous JUnit attribute")
				}
				attrs[k] = v
				switch k {
				case "failure", "error":
					// Node writes the failure message on the case before the child element.
					return errors.New("JUnit report contains a failed, skipped or retried case")
				case "tests":
					n, err := strconv.ParseUint(v, 10, 31)
					if err != nil {
						return errors.New("invalid JUnit test count")
					}
					node.expected = int(n)
				case "failures", "errors", "skipped", "disabled", "flaky", "retries":
					if v != "0" {
						return errors.New("JUnit report must have zero failures, errors, skips and retries")
					}
				case "status", "result":
					switch strings.ToLower(v) {
					case "run", "passed", "pass", "success", "completed":
					default:
						return errors.New("JUnit report includes a non-passing status")
					}
				case "name", "classname", "time", "timestamp", "file", "line", "hostname", "id", "package", "assertions", "type", "value", "url":
					// Descriptive metadata. Never treat property values as test outcomes.
				default:
					return errors.New("unsupported JUnit attribute")
				}
			}
			if tag == "testcase" {
				if strings.TrimSpace(attrs["name"]) == "" {
					return errors.New("JUnit case has no name")
				}
				test := junitCase{attrs["classname"], attrs["name"]}
				if _, ok := wanted[test]; ok {
					wanted[test]++
				}
				node.cases = 1
			}
			stack = append(stack, node)
		case xml.EndElement:
			node := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if node.expected >= 0 && node.expected != node.cases {
				return errors.New("JUnit case count differs from suite total")
			}
			if len(stack) > 0 {
				stack[len(stack)-1].cases += node.cases
			} else {
				complete = true
			}
		}
	}
	if !complete || len(stack) != 0 {
		return errors.New("missing or incomplete JUnit suite")
	}
	return nil
}
