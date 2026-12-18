package cli

import (
	"bytes"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// JUnit is a family of formats. Accept a small, explicit subset and check
// individual cases as well as suite counters. Never echo report contents:
// even an XML syntax error can contain fragments of application output.
const maxJUnitBytes = 64 << 20
const junitBuildHelp = "Require CLASS#NAME once per pinned consumer revision. Use {commit} for the consumer Git SHA and optionally {producer} for the receipt's producer SHA. Prefix FILE= with multiple reports (repeatable)"
const junitHelp = "Require a passing JUnit CLASS#NAME, or FILE=CLASS#NAME with multiple reports (repeatable)"

type junitCase struct{ class, name string }

// Resolve selectors against the local signing or deployment inputs. Taking
// the build list from a report could silently omit a deployed reader.
func junitRequirements(reports, exact, perBuild []string, commits [][]string, producer string) ([][]junitCase, error) {
	tests, err := junitSelectors(reports, exact)
	if err != nil || len(perBuild) == 0 {
		return tests, err
	}
	templates, err := parseJUnitSelectors(reports, perBuild, "--junit-per-commit")
	if err != nil {
		return nil, err
	}
	for i, list := range templates {
		for _, test := range list {
			if strings.Count(test.class, "{commit}")+strings.Count(test.name, "{commit}") != 1 {
				return nil, errors.New("--junit-per-commit needs exactly one {commit} in CLASS#NAME")
			}
			// A signed report for the right reader can still describe an
			// older server. Only take the producer from the pinned receipt.
			if n := strings.Count(test.class, "{producer}") + strings.Count(test.name, "{producer}"); n != 0 {
				if n != 1 {
					return nil, errors.New("--junit-per-commit supports at most one {producer} in CLASS#NAME")
				}
				if !fullJUnitCommit(producer) {
					return nil, errors.New("--junit-per-commit with {producer} needs a full lowercase producer Git hash in the receipt")
				}
				test.class = strings.Replace(test.class, "{producer}", producer, 1)
				test.name = strings.Replace(test.name, "{producer}", producer, 1)
			}
			if i >= len(commits) || len(commits[i]) == 0 {
				return nil, errors.New("--junit-per-commit needs --consumer-commit when signing or --require-consumer-commit for the matching report when verifying")
			}
			// The signing and verification paths also check the actual IDs.
			// Bound expansion before parsing a potentially large test report.
			if len(commits[i]) > 32 {
				return nil, errors.New("at most 32 consumer commits may be checked together")
			}
			for _, sha := range commits[i] {
				if !fullJUnitCommit(sha) {
					return nil, errors.New("--junit-per-commit needs a full consumer commit hash")
				}
				tests[i] = append(tests[i], junitCase{strings.Replace(test.class, "{commit}", sha, 1), strings.Replace(test.name, "{commit}", sha, 1)})
			}
		}
	}
	return tests, nil
}

func fullJUnitCommit(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 || strings.Trim(sha, "0") == "" || strings.ToLower(sha) != sha {
		return false
	}
	_, err := hex.DecodeString(sha)
	return err == nil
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

func checkJUnit(r io.Reader, required []junitCase) error {
	limited := &io.LimitedReader{R: r, N: maxJUnitBytes + 1}
	decoder := xml.NewDecoder(limited)
	wanted := map[junitCase]int{}
	for _, tc := range required {
		wanted[tc] = 0
	}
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
	for _, tc := range required {
		if wanted[tc] != 1 {
			return fmt.Errorf("expected exactly one passing case for %q, found %d", tc.class+"#"+tc.name, wanted[tc])
		}
	}
	return nil
}
