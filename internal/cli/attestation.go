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

// When binding tests to local source files, require the complete set.
// A ChangeSet can publish several interfaces atomically.
func checkProposalSources(doc coordinator.ReleaseDocument, specs []string) error {
	if len(specs) == 0 {
		return nil
	}
	expected := make(map[string]string, len(doc.Interfaces))
	for _, iface := range doc.Interfaces {
		expected[iface.Name] = iface.SourceSHA256
	}
	if len(specs) != len(doc.Interfaces) || len(expected) != len(specs) {
		return fmt.Errorf("provide one --spec INTERFACE_NAME=FILE per proposed interface")
	}
	for _, entry := range specs {
		name, file, ok := strings.Cut(entry, "=")
		if !ok || expected[name] == "" || file == "" {
			return fmt.Errorf("provide one --spec INTERFACE_NAME=FILE per proposed interface")
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(b)) != expected[name] {
			return fmt.Errorf("specification differs from the submitted input for %q", name)
		}
		delete(expected, name)
	}
	return nil
}

func newAttestCmd() *cobra.Command {
	var file, consumer, key, report, digest, previous, commit string
	var specs, required, commits []string
	var deployed coordinator.DeploymentBaselines
	var passed bool
	cmd := &cobra.Command{
		Use: "attest", Short: "Sign a successful consumer test offline and emit a JSON statement",
		Long: "Run only after your consumer tests pass. Specify --junit-test CLASS#NAME to check a JUnit report or --assert-passed to take responsibility for an independently checked result. This command signs the proposal and report digests offline. It does not run tests or submit approval.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" || consumer == "" || report == "" || key == "" || digest == "" || strings.TrimSpace(previous) == "" {
				return fmt.Errorf("provide --file, --sha256, --consumer, --if-response, --report and --private-key")
			}
			if passed == (len(required) > 0) {
				return fmt.Errorf("provide --junit-test CLASS#NAME or explicitly confirm an independently checked report with --assert-passed")
			}
			tests, err := junitSelectors([]string{report}, required)
			if err != nil {
				return err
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
			if err := checkProposalSources(r.Document, specs); err != nil {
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
			proof, err := r.Attest(digest, consumer, previous, reportSHA, private, commits...)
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
	cmd.Flags().StringArrayVar(&required, "junit-test", nil, "Require a passing JUnit CLASS#NAME in the report (repeatable)")
	cmd.Flags().BoolVar(&passed, "assert-passed", false, "I independently confirmed the required tests passed. Hash the report without parsing it")
	cmd.Flags().StringVar(&commit, "commit", "", "Expected producer commit")
	cmd.Flags().StringArrayVar(&commits, "consumer-commit", nil, "Attest that this report covers the given consumer Git SHA (repeat for every tested revision)")
	cmd.Flags().StringArrayVar(&specs, "spec", nil, "Compare exact submitted bytes for INTERFACE_NAME=FILE (repeat for every interface)")
	addDeploymentFlags(cmd, &deployed)
	cmd.Flags().StringVar(&key, "private-key", "", "Path to the CI job's Ed25519 PKCS#8 PEM file (local only)")
	return cmd
}

const requireConsumerCommitHelp = "Require every trusted key for this consumer to cover CONSUMER_ID=GIT_SHA (repeat for mixed deployments)"

func newVerifyCheckCmd(format *string) *cobra.Command {
	var file, digest, previous string
	var keys, reports, files, required, commits []string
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
			trusted, err := trustedChecks(keys, reports, required, commits)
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
			if *format == "json" {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"verified": true, "proposal": r.ReceiptRef, "consumer_id": consumer, "previous_response_id": previous, "checks": len(proofs), "checked_consumer_commits": commits})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Verified %d signed checks for %s against proposal %s. No approval submitted.\n", len(proofs), consumer, r.ID)
			printCheckedCommits(cmd, commits)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "Original JSON from release show --changeset ID --proposed -f json")
	cmd.Flags().StringArrayVar(&required, "junit-test", nil, junitHelp)
	cmd.Flags().StringVar(&digest, "sha256", "", "Expected proposal receipt checksum")
	cmd.Flags().StringVar(&previous, "if-response", "", "Previous acknowledgment ID or none for the first response")
	cmd.Flags().StringArrayVar(&keys, "trusted-key", nil, "Trusted CONSUMER_ID=PUBLIC_KEY_FILE (repeat for each key)")
	cmd.Flags().StringArrayVar(&commits, "require-consumer-commit", nil, requireConsumerCommitHelp)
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

func trustedChecks(keys, reports, required, commits []string) ([]coordinator.TrustedCheck, error) {
	if len(reports) > 0 && len(reports) != len(keys) {
		return nil, fmt.Errorf("provide one --report per --trusted-key, in the same order")
	}
	tests, err := junitSelectors(reports, required)
	if err != nil {
		return nil, err
	}
	var checks []coordinator.TrustedCheck
	for i, entry := range keys {
		consumer, path, ok := strings.Cut(entry, "=")
		if !ok || consumer == "" || path == "" {
			return nil, fmt.Errorf("use --trusted-key CONSUMER_ID=PUBLIC_KEY_FILE")
		}
		public, err := readVerificationKey(path)
		if err != nil {
			return nil, err
		}
		check := coordinator.TrustedCheck{ConsumerID: consumer, VerificationKey: public}
		if len(reports) > 0 {
			check.ReportSHA256, err = reportDigest(reports[i], tests[i])
			if err != nil {
				return nil, err
			}
		}
		checks = append(checks, check)
	}
	for _, entry := range commits {
		id, sha, ok := strings.Cut(entry, "=")
		if !ok || id == "" || sha == "" {
			return nil, fmt.Errorf("use --require-consumer-commit CONSUMER_ID=GIT_SHA")
		}
		matched := false
		for i := range checks {
			if checks[i].ConsumerID == id {
				checks[i].ConsumerCommits = append(checks[i].ConsumerCommits, sha)
				matched = true
			}
		}
		if !matched {
			return nil, fmt.Errorf("--require-consumer-commit needs a --trusted-key for %q", id)
		}
	}
	return checks, nil
}
