package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/localreview"
)

// Only the client resolves Git objects. These are local coordinates, not
// claims that the registry verified a repository or deployed either commit.
type inputRevisions struct {
	Base string `json:"base_commit,omitempty"`
	Head string `json:"head_commit,omitempty"`
}

func (o *submissionOptions) resolveInputs(cmd *cobra.Command) error {
	hasBase := cmd.Name() == "check" && cmd.Flags().Changed("base")
	hasHead := cmd.Flags().Changed("head")
	if !hasHead && !hasBase {
		return nil
	}
	if o.specFile == "" {
		return fmt.Errorf("Git revisions require a single --spec")
	}
	if hasHead && strings.TrimSpace(o.Head) == "" || hasBase && strings.TrimSpace(o.Base) == "" {
		return fmt.Errorf("provide a nonempty Git revision")
	}
	var err error
	switch {
	case hasBase:
		o.Base, o.Head, err = localreview.ResolvePair(cmd.Context(), ".", o.Base, o.Head)
	case hasHead:
		o.Head, err = localreview.ResolveBase(cmd.Context(), ".", o.Head)
	}
	return err
}

func (o *submissionOptions) candidate(ctx context.Context) (string, domain.Protocol, error) {
	proto := domain.Protocol(o.proto)
	if o.Head != "" {
		return localreview.ContractAt(ctx, ".", o.Head, o.specFile, proto)
	}
	raw, err := os.ReadFile(o.specFile)
	if err != nil {
		return "", "", err
	}
	if proto == "" {
		var ok bool
		proto, ok = engine.DetectProtocol(o.specFile, string(raw))
		if !ok {
			return "", "", fmt.Errorf("could not detect protocol for %s; pass --protocol", o.specFile)
		}
	}
	content, err := submissionSource(proto, o.specFile, raw)
	return content, proto, err
}

func (o *submissionOptions) verifyBaseline(r coordinator.CheckResult) error {
	got := r.CheckedInterfaces[0]
	switch {
	case got.BaselineContractID == "":
		return &commandError{Code: "BASELINE_SOURCE_MISMATCH", Message: "No active contract to compare with --base. Verify the service, environment and interface."}
	case got.BaselineSourceSHA256 == "":
		return fmt.Errorf("no active source digest returned. Check the server version")
	case got.BaselineSourceSHA256 != o.baseDigest:
		return &commandError{Code: "BASELINE_SOURCE_MISMATCH", Message: fmt.Sprintf("Active source SHA-256 %s differs from %s at Git base %s. Review the active contract before submitting.", got.BaselineSourceSHA256, o.baseDigest, o.Base)}
	}
	return nil
}

func (o *submissionOptions) readBase(ctx context.Context, proto domain.Protocol) error {
	content, _, err := localreview.ContractAt(ctx, ".", o.Base, o.specFile, proto)
	if err != nil {
		return err
	}
	o.baseDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	return nil
}
