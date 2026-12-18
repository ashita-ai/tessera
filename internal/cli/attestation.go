package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func readPEM(path, kind string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, tail := pem.Decode(raw)
	if block == nil || block.Type != kind || len(bytes.TrimSpace(tail)) != 0 || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("-----BEGIN "+kind+"-----")) {
		return nil, fmt.Errorf("expected one %s PEM block", kind)
	}
	return block.Bytes, nil
}

func readVerificationKey(path string) (string, error) {
	b, err := readPEM(path, "PUBLIC KEY")
	if err != nil {
		return "", err
	}
	v, err := x509.ParsePKIXPublicKey(b)
	public, ok := v.(ed25519.PublicKey)
	if err != nil || !ok {
		return "", fmt.Errorf("expected an Ed25519 public key in PKIX format")
	}
	return base64.StdEncoding.EncodeToString(public), nil
}

func reportDigest(file string, tests []junitCase) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if len(tests) > 0 {
		// Hash exactly the bytes parsed through EOF. Reopening the file
		// after validation could sign a different test result.
		if err := checkJUnit(io.TeeReader(f, h), tests); err != nil {
			return "", err
		}
		return fmt.Sprintf("%x", h.Sum(nil)), nil
	}
	n, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", fmt.Errorf("the test report is empty")
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func newAttestCmd() *cobra.Command {
	var file, consumer, key, report, digest, previous, commit string
	var specs, required, perBuild, commits, serving, artifacts []string
	var deployed coordinator.DeploymentBaselines
	var passed bool
	cmd := &cobra.Command{
		Use: "attest", Short: "Sign a successful consumer test offline and emit a JSON statement",
		Long: "Run only after your consumer tests pass. Use --junit-test for one named case or --junit-per-commit for a case per consumer build. Use --assert-passed only for an independently checked result. This command signs the proposal and report digests offline. It does not run tests or submit approval.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" || consumer == "" || report == "" || key == "" || digest == "" || strings.TrimSpace(previous) == "" {
				return fmt.Errorf("provide --file, --sha256, --consumer, --if-response, --report and --private-key")
			}
			if passed && len(required)+len(perBuild) > 0 {
				return fmt.Errorf("cannot combine --assert-passed with JUnit selectors")
			}
			if !passed && len(required)+len(perBuild) == 0 {
				return fmt.Errorf("provide --junit-test CLASS#NAME, --junit-per-commit or explicitly confirm an independently checked report with --assert-passed")
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			r, err := coordinator.DecodeReceipt(raw)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("commit") && (strings.TrimSpace(commit) == "" || commit != r.Document.CommitSHA) {
				return fmt.Errorf("proposal does not match the expected commit")
			}
			tests, err := junitRequirements([]string{report}, required, perBuild, [][]string{commits}, r.Document.CommitSHA, serving...)
			if err != nil {
				return err
			}
			outputs, err := coordinator.ProducerArtifacts(artifacts)
			if err != nil {
				return err
			}
			if !passed {
				if err := bindJUnitArtifacts(tests, outputs); err != nil {
					return err
				}
			}
			sources, err := releaseSourceDigests(cmd.Context(), r.Document, specs, "", true)
			if err != nil {
				return err
			}
			if err := r.Document.CheckSources(sources); err != nil {
				return err
			}
			if deployed.Specified() {
				if err := r.Document.CheckBaselines(deployed); err != nil {
					return err
				}
			}
			reportSHA, err := reportDigest(report, tests[0])
			if err != nil {
				return err
			}
			der, err := readPEM(key, "PRIVATE KEY")
			if err != nil {
				return err
			}
			v, err := x509.ParsePKCS8PrivateKey(der)
			private, ok := v.(ed25519.PrivateKey)
			if err != nil || !ok {
				return fmt.Errorf("expected an Ed25519 private key in PKCS#8 format")
			}
			proof, err := r.AttestBuild(digest, consumer, previous, reportSHA, private, commits, outputs)
			if err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), proof)
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "Original JSON from release show --changeset ID --proposed -f json")
	cmd.Flags().StringVar(&digest, "sha256", "", "Expected proposal receipt checksum")
	cmd.Flags().StringVar(&consumer, "consumer", "", "Exact consumer service ID")
	cmd.Flags().StringVar(&previous, "if-response", "", "Previous acknowledgment ID or none for the first response")
	cmd.Flags().StringVar(&report, "report", "", "Nonempty successful test report to hash")
	cmd.Flags().StringArrayVar(&serving, "serving-commit", nil, servingCommitHelp)
	cmd.Flags().StringArrayVar(&perBuild, "junit-per-commit", nil, junitBuildHelp)
	cmd.Flags().StringArrayVar(&required, "junit-test", nil, junitHelp)
	cmd.Flags().BoolVar(&passed, "assert-passed", false, "I independently confirmed the required tests passed. Hash the report without parsing it")
	cmd.Flags().StringVar(&commit, "commit", "", "Expected producer commit")
	cmd.Flags().StringArrayVar(&artifacts, "producer-artifact", nil, "Sign a tested producer output NAME=sha256:DIGEST (repeat per output)")
	cmd.Flags().StringArrayVar(&commits, "consumer-commit", nil, "Attest that this report covers the given consumer Git SHA (repeat for every tested revision)")
	cmd.Flags().StringArrayVar(&specs, "spec", nil, "Compare exact submitted bytes for INTERFACE_NAME=FILE (repeat for every interface)")
	addDeploymentFlags(cmd, &deployed)
	cmd.Flags().StringVar(&key, "private-key", "", "Path to the CI job's Ed25519 PKCS#8 PEM file (local only)")
	return cmd
}

const requireProducerArtifactHelp = "Require this exact set of NAME=sha256:DIGEST producer outputs under each --trusted-key (repeat per output)"
const requireConsumerCommitHelp = "Require every trusted key for this consumer to cover CONSUMER_ID=GIT_SHA (repeat for mixed deployments)"

func newVerifyCheckCmd(format *string) *cobra.Command {
	var file, digest, previous string
	var keys, reports, files, required, perBuild []string
	var pins buildPins
	var deployed coordinator.DeploymentBaselines
	cmd := &cobra.Command{
		Use: "verify-check", Short: "Verify a consumer's signed reports offline before approving", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" || digest == "" || strings.TrimSpace(previous) == "" {
				return fmt.Errorf("provide --file, --sha256 and --if-response")
			}
			if len(keys) == 0 || len(keys) != len(reports) || len(keys) != len(files) {
				return fmt.Errorf("provide --trusted-key, --report and --attestation for every required signing key, in matching order")
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			r, err := coordinator.DecodeReceipt(raw)
			if err != nil {
				return err
			}
			if deployed.Specified() {
				if err := r.Document.CheckBaselines(deployed); err != nil {
					return err
				}
			}
			trusted, err := pins.trustedChecks(keys, reports, required, perBuild, r.Document.CommitSHA)
			if err != nil {
				return err
			}
			consumer := trusted[0].ConsumerID
			proofs, err := readAttestations(files, r.Document.ChangeSetID, consumer, previous)
			if err != nil {
				return err
			}
			if err := r.VerifyChecks(digest, previous, trusted, proofs); err != nil {
				return &commandError{Code: "CHECK_REJECTED", Message: err.Error()}
			}
			builds := pins.checked(r.Document.CommitSHA)
			if *format == "json" {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"verified": true, "proposal": r.ReceiptRef, "consumer_id": consumer, "previous_response_id": previous, "checks": len(proofs), "checked_consumer_commits": builds.Consumers, "checked_serving_commits": builds.Serving, "checked_producer_artifacts": builds.Artifacts})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Verified %d signed checks for %s against proposal %s. No approval submitted.\n", len(proofs), consumer, r.ID)
			printCheckedCommits(cmd, builds)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "Original JSON from release show --changeset ID --proposed -f json")
	cmd.Flags().StringArrayVar(&perBuild, "junit-per-commit", nil, junitBuildHelp)
	cmd.Flags().StringArrayVar(&required, "junit-test", nil, junitHelp)
	cmd.Flags().StringVar(&digest, "sha256", "", "Expected proposal receipt checksum")
	cmd.Flags().StringVar(&previous, "if-response", "", "Previous acknowledgment ID or none for the first response")
	cmd.Flags().StringArrayVar(&keys, "trusted-key", nil, "Trusted CONSUMER_ID=PUBLIC_KEY_FILE (repeat for each key)")
	pins.flags(cmd)
	cmd.Flags().StringArrayVar(&reports, "report", nil, "Original report for each key in order")
	cmd.Flags().StringArrayVar(&files, "attestation", nil, "JSON statement for each key in order")
	addDeploymentFlags(cmd, &deployed)
	return cmd
}

// Only the typed public statement is forwarded to the server. Never
// upload arbitrary file contents, private keys or raw test output.
func readAttestations(files []string, change, consumer, previous string) ([]coordinator.Attestation, error) {
	var proofs []coordinator.Attestation
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var proof coordinator.Attestation
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&proof) != nil || decoder.Decode(new(any)) != io.EOF || proof.Signature == "" {
			return nil, fmt.Errorf("expected a JSON statement from tessera release attest")
		}
		if change == "" {
			if proof.Statement.RolloutID == "" || proof.Statement.ChangeSetID != "" || proof.Statement.ConsumerID != consumer || proof.Statement.PreviousResponseID != previous {
				return nil, fmt.Errorf("attestation must match the rollout, --consumer ID and --if-response")
			}
		} else if proof.Statement.ChangeSetID != change || proof.Statement.RolloutID != "" || proof.Statement.ConsumerID != consumer || proof.Statement.PreviousResponseID != previous {
			return nil, fmt.Errorf("attestation must match the exact ChangeSet ID, --consumer ID and --if-response")
		}
		proofs = append(proofs, proof)
	}
	return proofs, nil
}

type buildPins struct {
	checks                      []policyCheck
	commits, serving, artifacts []string
}

func (p *buildPins) flags(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&p.commits, "require-consumer-commit", nil, requireConsumerCommitHelp)
	cmd.Flags().StringArrayVar(&p.artifacts, "require-producer-artifact", nil, requireProducerArtifactHelp)
	cmd.Flags().StringArrayVar(&p.serving, "serving-commit", nil, servingCommitHelp)
}

func (p buildPins) checked(producer string) checkedBuilds {
	return checkedBuilds{Consumers: p.commits, Serving: servingBuilds(producer, p.serving), Artifacts: p.artifacts}
}

func (p buildPins) trustedChecks(keys, reports, required, perBuild []string, producer string) ([]coordinator.TrustedCheck, error) {
	checks, tests, err := p.expandChecks(keys, reports, required, perBuild, producer)
	if err != nil {
		return nil, err
	}
	for i, report := range reports {
		checks[i].ReportSHA256, err = reportDigest(report, tests[i])
		if err != nil {
			return nil, err
		}
	}
	return checks, nil
}

// The offline plan and verification use the same expanded selectors.
// Reports are opened only after all consumer inputs have been checked.
func (p buildPins) expandChecks(keys, reports, required, perBuild []string, producer string) ([]coordinator.TrustedCheck, [][]junitCase, error) {
	if len(p.artifacts) != 0 && len(keys)+len(p.checks) == 0 {
		return nil, nil, fmt.Errorf("--require-producer-artifact needs a --trusted-key")
	}
	artifacts, err := coordinator.ProducerArtifacts(p.artifacts)
	if err != nil {
		return nil, nil, err
	}
	if len(p.checks) > 0 {
		if len(keys)+len(required)+len(perBuild) > 0 {
			return nil, nil, fmt.Errorf("policy checks already specify trusted keys and JUnit selectors")
		}
		if len(reports) != len(p.checks) {
			return nil, nil, fmt.Errorf("provide %d --report files in policy order", len(p.checks))
		}
	} else if len(reports) > 0 && len(reports) != len(keys) {
		return nil, nil, fmt.Errorf("provide one --report per --trusted-key, in the same order")
	}
	var checks []coordinator.TrustedCheck
	for _, c := range p.checks {
		checks = append(checks, coordinator.TrustedCheck{ConsumerID: c.Consumer, VerificationKey: c.Key, ProducerArtifacts: artifacts})
	}
	for _, entry := range keys {
		consumer, path, ok := strings.Cut(entry, "=")
		if !ok || consumer == "" || path == "" {
			return nil, nil, fmt.Errorf("use --trusted-key CONSUMER_ID=PUBLIC_KEY_FILE")
		}
		public, err := readVerificationKey(path)
		if err != nil {
			return nil, nil, err
		}
		check := coordinator.TrustedCheck{ConsumerID: consumer, VerificationKey: public, ProducerArtifacts: artifacts}
		checks = append(checks, check)
	}
	for _, entry := range p.commits {
		id, sha, ok := strings.Cut(entry, "=")
		if !ok || id == "" || sha == "" {
			return nil, nil, fmt.Errorf("use --require-consumer-commit CONSUMER_ID=GIT_SHA")
		}
		matched := false
		for i := range checks {
			if checks[i].ConsumerID == id {
				checks[i].ConsumerCommits = append(checks[i].ConsumerCommits, sha)
				matched = true
			}
		}
		if !matched {
			return nil, nil, fmt.Errorf("--require-consumer-commit needs a --trusted-key for %q", id)
		}
	}
	builds := make([][]string, len(checks))
	for i, c := range checks {
		builds[i] = c.ConsumerCommits
	}
	var tests [][]junitCase
	if len(p.checks) > 0 {
		for i, c := range p.checks {
			page, err := junitRequirements(reports[i:i+1], c.Tests, c.PerCommit, builds[i:i+1], producer, p.serving...)
			if err != nil {
				return nil, nil, fmt.Errorf("policy check %d: %w", i+1, err)
			}
			tests = append(tests, page[0])
		}
	} else {
		tests, err = junitRequirements(reports, required, perBuild, builds, producer, p.serving...)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(required)+len(perBuild)+len(p.checks) > 0 {
		if err := bindJUnitArtifacts(tests, artifacts); err != nil {
			return nil, nil, err
		}
	}

	// Legacy flags can intentionally select a fixed case again when also
	// checking the full set of reader builds. A policy specifies distinct
	// obligations. Do not count a single case twice after expansion.
	if len(p.checks) > 0 {
		for i, cases := range tests {
			if len(wantedJUnit(cases)) != len(cases) {
				return nil, nil, fmt.Errorf("policy check %d has multiple selectors that expand to the same JUnit case", i+1)
			}
		}
	}
	return checks, tests, nil
}
