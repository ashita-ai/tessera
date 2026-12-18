package cli

import (
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func inspectAgreementCmd(server, key, format *string) *cobra.Command {
	var expected string
	cmd := &cobra.Command{
		Use: "inspect DECLARATION_ID", Short: "Review the standing terms of an active declaration and its SHA-256",
		Long: "Check the producer, consumer, teams, operation, fields and optional release condition. After review, keep the digest in a protected deployment policy outside the producer checkout. Never fetch a new expected digest as part of the gate.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if !commandID.MatchString(id) || len(id) > 128 {
				return fmt.Errorf("use an exact declaration ID")
			}
			if cmd.Flags().Changed("sha256") && !validDigest(expected) {
				return fmt.Errorf("--sha256 requires the saved lowercase SHA-256 digest")
			}
			var a coordinator.StandingAgreement
			path := dependenciesPath + "/" + url.PathEscape(id) + "/agreement"
			if err := serverJSON(cmd.Context(), http.MethodGet, *server, *key, path, nil, &a); err != nil {
				return err
			}
			if !a.Valid(id) {
				return &commandError{Code: "AGREEMENT_INVALID", Message: "Server did not return verifiable terms for this declaration."}
			}
			if expected != "" && a.SHA256 != expected {
				return agreementChanged(id)
			}
			out := cmd.OutOrStdout()
			if *format == "json" {
				return writeJSON(out, a)
			}
			t := a.Terms
			fmt.Fprintf(out, "Consumer  %s in %s · team %s\nProducer  %s in %s · team %s\n", t.ConsumerID, t.ConsumerEnvironment, t.ConsumerTeam, t.ProducerID, t.ProducerEnvironment, t.ProducerTeam)
			fmt.Fprintf(out, "Operation  %s · %s · %s\n", t.Protocol, t.InterfaceID, t.Operation)
			if len(t.UsedFields) == 0 {
				fmt.Fprintln(out, "Fields  all")
			} else {
				fmt.Fprintln(out, "Fields  "+strings.Join(t.UsedFields, ", "))
			}
			if t.PinnedVersion != "" {
				fmt.Fprintln(out, "Declared version  "+t.PinnedVersion)
			}
			if r := t.Condition; r != nil {
				fmt.Fprintf(out, "Review  %s · %s\n", r.Trigger, r.ID)
				if r.VerificationKey != "" {
					fmt.Fprintln(out, "Public key  "+r.VerificationKey)
				}
			} else {
				fmt.Fprintln(out, "No extra release condition.")
			}
			fmt.Fprintf(out, "After independent review, retain this gate option\n  --require-agreement %s=%s\n", id, a.SHA256)
			return nil
		},
	}
	cmd.Flags().StringVar(&expected, "sha256", "", "Require the independently retained agreement digest")
	return cmd
}

func validDigest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

type agreementPins map[string]string

func parseAgreements(args []string) (agreementPins, error) {
	if len(args) > coordinator.MaxAgreements {
		return nil, fmt.Errorf("at most %d --require-agreement values are supported", coordinator.MaxAgreements)
	}
	pins := agreementPins{}
	for _, pair := range args {
		id, digest, ok := strings.Cut(pair, "=")
		if !ok || len(id) > 128 || !commandID.MatchString(id) || !validDigest(digest) || pins[id] != "" {
			return nil, fmt.Errorf("provide distinct --require-agreement DECLARATION_ID=SHA256 pairs from dependency inspect")
		}
		pins[id] = digest
	}
	return pins, nil
}

func (p agreementPins) query() string {
	if len(p) == 0 {
		return ""
	}
	return "?" + url.Values{"agreement_id": slices.Sorted(maps.Keys(p))}.Encode()
}

func agreementChanged(id string) error {
	return &commandError{Code: "AGREEMENT_CHANGED", Message: fmt.Sprintf("Standing terms changed. Review dependency %s with the consumer before changing the deployment policy.", id)}
}

func (p agreementPins) check(got map[string]string) error {
	for _, id := range slices.Sorted(maps.Keys(p)) {
		if got[id] == "" {
			return &commandError{Code: "AGREEMENT_MISSING", Message: fmt.Sprintf("No live digest for declaration %s. Check the registry version and the active declaration.", id)}
		}
		if got[id] != p[id] {
			return agreementChanged(id)
		}
	}
	return nil
}

func (p agreementPins) print(out io.Writer) {
	for _, id := range slices.Sorted(maps.Keys(p)) {
		fmt.Fprintf(out, "  Standing agreement  %s · %s\n", id, p[id])
	}
}
