package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

// Only stable requirements belong in this file. No server addresses,
// credentials, commands, paths or assertions about the deployed inventory.
type deploymentPolicy struct {
	TraceAge    *string       `json:"max_breaking_trace_age,omitempty"`
	Version     int           `json:"version"`
	Service     string        `json:"service_id"`
	Environment string        `json:"environment"`
	Require     []string      `json:"require,omitempty"`
	Agreements  []string      `json:"agreements,omitempty"`
	Checks      []policyCheck `json:"checks,omitempty"`
}

type policyCheck struct {
	Consumer  string   `json:"consumer_id"`
	Key       string   `json:"verification_key"`
	Tests     []string `json:"junit_test,omitempty"`
	PerCommit []string `json:"junit_per_commit,omitempty"`
}

// Check the exact field names at both object levels. encoding/json alone
// would merge duplicate keys and accept differently cased aliases.
func policyFields(raw []byte, fields map[string]any) error {
	invalid := fmt.Errorf("expected one policy object with distinct, exact fields and no nulls")
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return invalid
	}
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		dest := fields[name]
		if err != nil || !ok || dest == nil {
			return invalid
		}
		delete(fields, name)
		var v json.RawMessage
		if d.Decode(&v) != nil || string(v) == "null" || json.Unmarshal(v, dest) != nil {
			return invalid
		}
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}

func readDeploymentPolicy(file string) (deploymentPolicy, string, error) {
	var p deploymentPolicy
	f, err := os.Open(file)
	if err != nil {
		return p, "", err
	}
	defer f.Close()
	const limit = 256 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return p, "", err
	}
	if len(data) > limit || !utf8.Valid(data) {
		return p, "", fmt.Errorf("expected a UTF-8 JSON policy up to 256 KiB")
	}
	var checks []json.RawMessage
	if err := policyFields(data, map[string]any{"version": &p.Version, "service_id": &p.Service, "environment": &p.Environment, "require": &p.Require, "max_breaking_trace_age": &p.TraceAge, "agreements": &p.Agreements, "checks": &checks}); err != nil {
		return p, "", err
	}
	if p.Version != 1 || !commandID.MatchString(p.Service) || p.Environment == "" ||
		strings.TrimSpace(p.Environment) != p.Environment || strings.ContainsFunc(p.Environment, unicode.IsControl) {
		return p, "", fmt.Errorf("expected version 1, service_id and environment")
	}
	if p.TraceAge != nil {
		if _, err := coordinator.ParseTraceAge(*p.TraceAge); err != nil {
			return p, "", err
		}
	}
	if len(p.Require)+len(p.Agreements)+len(checks) == 0 && p.TraceAge == nil {
		return p, "", fmt.Errorf("policy has no deployment requirements")
	}
	if _, err := parseAgreements(p.Agreements); err != nil {
		return p, "", err
	}
	if len(checks) > 32 {
		return p, "", fmt.Errorf("at most 32 signed reports per policy")
	}
	seen := map[string]bool{}
	for _, r := range p.Require {
		switch r {
		case "authenticated", "baseline", "build_review", "producer_confirmation", "spec", "git_source", "breaking_callers", "breaking_traces", "caller_conditions", "freeze_callers":
		default:
			return p, "", fmt.Errorf("unrecognized deployment requirement")
		}
		if seen[r] {
			return p, "", fmt.Errorf("duplicate deployment requirement %q", r)
		}
		seen[r] = true
	}
	for i, raw := range checks {
		var check policyCheck
		if err := policyFields(raw, map[string]any{"consumer_id": &check.Consumer, "verification_key": &check.Key, "junit_test": &check.Tests, "junit_per_commit": &check.PerCommit}); err != nil {
			return p, "", fmt.Errorf("check %d: %w", i+1, err)
		}
		key := check.Consumer + "=" + check.Key
		if !commandID.MatchString(check.Consumer) || domain.VerificationKey(check.Key) == nil || seen[key] || len(check.Tests)+len(check.PerCommit) == 0 {
			return p, "", fmt.Errorf("check %d needs a distinct consumer_id and verification_key pair with named JUnit tests", i+1)
		}
		seen[key] = true
		if err := check.validateSelectors(); err != nil {
			return p, "", fmt.Errorf("check %d: %w", i+1, err)
		}
		p.Checks = append(p.Checks, check)
	}
	return p, fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (c policyCheck) validateSelectors() error {
	seen := map[string]bool{}
	for i, selectors := range [][]string{c.Tests, c.PerCommit} {
		if _, err := junitSelectors([]string{"report"}, selectors); err != nil {
			return err
		}
		for _, s := range selectors {
			if seen[s] || strings.ContainsFunc(s, unicode.IsControl) {
				return fmt.Errorf("expected distinct, single-line JUnit selectors")
			}
			seen[s] = true
			reader, producer, serving := strings.Count(s, "{commit}"), strings.Count(s, "{producer}"), strings.Count(s, "{serving}")
			if i == 0 && reader+producer+serving != 0 {
				return fmt.Errorf("use junit_per_commit for revision placeholders")
			}
			if i == 1 && (reader != 1 || producer > 1 || serving > 1 || serving > producer) {
				return fmt.Errorf("junit_per_commit needs one {commit}, optional {producer} and optional {serving} alongside {producer}")
			}
		}
	}
	return nil
}

func (p deploymentPolicy) enforce(policy *coordinator.ReleasePolicy, callers *callerPolicy, specs []string, head string) error {
	// Flags may add requirements but never remove one from the policy.
	has := func(name string) bool { return slices.Contains(p.Require, name) }
	policy.RequireAuthenticated = policy.RequireAuthenticated || has("authenticated")
	policy.RequireBaseline = policy.RequireBaseline || has("baseline")
	policy.RequireBuildReview = policy.RequireBuildReview || has("build_review")
	policy.RequireProducerConfirmation = policy.RequireProducerConfirmation || has("producer_confirmation")
	callers.freeze = callers.freeze || has("freeze_callers")
	callers.conditions = callers.conditions || has("caller_conditions")
	callers.breaking = callers.breaking || has("breaking_callers")
	callers.traces = callers.traces || has("breaking_traces")
	if p.TraceAge != nil {
		age, err := coordinator.ParseTraceAge(*p.TraceAge)
		if err != nil {
			return err
		}
		if callers.traceAge == 0 || age < callers.traceAge {
			callers.traceAge = age
		}
		callers.traces = true
	}
	if has("git_source") && (len(specs) == 0 || strings.TrimSpace(head) == "") {
		return fmt.Errorf("deployment policy requires --head and --spec from Git")
	}
	if has("spec") && len(specs) == 0 {
		return fmt.Errorf("deployment policy requires --spec")
	}
	return nil
}

func releasePolicyCmd(format *string) *cobra.Command {
	return &cobra.Command{
		Use: "policy FILE", Short: "Inspect a deployment policy offline and calculate its digest for independent review", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, digest, err := readDeploymentPolicy(args[0])
			if err != nil {
				return err
			}
			if *format == "json" {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"policy": p, "policy_sha256": digest})
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Deployment policy for %s in %q\n", p.Service, p.Environment)
			if p.TraceAge != nil {
				fmt.Fprintf(out, "  Require linked traces within %s for every breaking operation\n", *p.TraceAge)
			}
			for _, r := range p.Require {
				fmt.Fprintf(out, "  Require %s\n", r)
			}
			for _, v := range p.Agreements {
				fmt.Fprintf(out, "  Agreement %s\n", v)
			}
			for i, c := range p.Checks {
				fmt.Fprintf(out, "  Report %d  consumer %s  key %s\n", i+1, c.Consumer, c.Key)
				for _, v := range c.Tests {
					fmt.Fprintf(out, "    JUnit %q\n", v)
				}
				for _, v := range c.PerCommit {
					fmt.Fprintf(out, "    Per commit %q\n", v)
				}
			}
			fmt.Fprintf(out, "Policy SHA-256  %s\n", digest)
			return nil
		},
	}
}
