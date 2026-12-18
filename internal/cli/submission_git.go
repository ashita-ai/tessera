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
	if o.specFile == "" && !cmd.Flags().Changed("manifest") {
		return fmt.Errorf("Git revisions require an explicit --spec or --manifest")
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

func submissionFile(ctx context.Context, revision, file string, proto domain.Protocol) (string, domain.Protocol, error) {
	if revision != "" {
		return localreview.ContractAt(ctx, ".", revision, file, proto)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", "", err
	}
	if proto == "" {
		var ok bool
		proto, ok = engine.DetectProtocol(file, string(raw))
		if !ok {
			return "", "", fmt.Errorf("could not detect protocol for %s; pass --protocol", file)
		}
	}
	content, err := submissionSource(proto, file, raw)
	return content, proto, err
}

func (o *submissionOptions) verifyBaseline(r coordinator.CheckResult) error {
	for _, got := range r.CheckedInterfaces {
		want := o.baseDigests[got.Name]
		switch {
		case got.BaselineContractID == "":
			return &commandError{Code: "BASELINE_SOURCE_MISMATCH", Message: fmt.Sprintf("No active contract for %q to compare with --base.", got.Name)}
		case got.BaselineSourceSHA256 == "":
			return fmt.Errorf("no active source digest returned for %q. Check the server version", got.Name)
		case got.BaselineSourceSHA256 != want:
			return &commandError{Code: "BASELINE_SOURCE_MISMATCH", Message: fmt.Sprintf("Active source SHA-256 %s for %q differs from %s at Git base %s. Review the active contract before submitting.", got.BaselineSourceSHA256, got.Name, want, o.Base)}
		}
	}
	return nil
}

// Compare by interface name so that reordering entries or moving files
// does not swap baselines. An added or removed interface cannot meet a
// requirement that every submitted source match an active predecessor.
func (o *submissionOptions) readManifestBase(ctx context.Context, base submissionOptions, service string, subs []coordinator.InterfaceSubmission) error {
	previous, old, err := base.loadManifest(ctx, o.Base)
	if err != nil {
		return err
	}
	if previous != service || base.environment != o.environment {
		return fmt.Errorf("the manifest selects a different service or environment at --base")
	}
	o.baseDigests = make(map[string]string, len(old))
	remaining := make(map[string]domain.Protocol, len(old))
	for _, v := range old {
		remaining[v.InterfaceName] = v.Protocol
		o.baseDigests[v.InterfaceName] = fmt.Sprintf("%x", sha256.Sum256([]byte(v.RawSpec)))
	}
	mismatch := fmt.Errorf("both manifests must select the same distinct interface names and protocols for --base")
	if len(remaining) != len(old) || len(old) != len(subs) {
		return mismatch
	}
	for _, v := range subs {
		if remaining[v.InterfaceName] != v.Protocol {
			return mismatch
		}
		delete(remaining, v.InterfaceName)
	}
	return nil
}
