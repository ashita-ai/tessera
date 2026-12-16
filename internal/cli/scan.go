package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

const workspaceName = "Local workspace"

// Exactly one of these sources is set. Only a single directory has one
// unambiguous Git baseline. A file never grants access to its parent directory.
type scanInputs struct {
	directory string
	gitURL    string
	workspace []string
}

func resolveScanInputs(args []string) (scanInputs, error) {
	if len(args) == 0 {
		args = []string{"."}
	}
	inputs := make([]string, 0, len(args))
	for _, raw := range args {
		local, target, err := discovery.ValidateGitSource(localScanTarget(raw))
		if err != nil {
			return scanInputs{}, err
		}
		if !local {
			if len(args) != 1 {
				return scanInputs{}, fmt.Errorf("a workspace requires local inputs. Clone remote repositories first")
			}
			return scanInputs{gitURL: target}, nil
		}
		if len(args) == 1 {
			info, err := os.Stat(target)
			if err != nil {
				return scanInputs{}, err
			}
			if info.IsDir() {
				return scanInputs{directory: target}, nil
			}
		}
		inputs = append(inputs, target)
	}
	return scanInputs{workspace: inputs}, nil
}

// Keep a large first scan readable. JSON retains every location and operation.
func printScanEvidence(out io.Writer, scan *domain.ScanResponse) {
	const preview = 6
	count := 0
	for _, d := range scan.Dependencies {
		if d.OperationKey != "" && d.OperationKey != "*" {
			count++
		}
	}
	if count > 0 {
		fmt.Fprintf(out, "\n%d operation-specific dependencies\n", count)
		table := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(table, "CALLER\tPRODUCER\tOPERATION\tEVIDENCE")
		shown := 0
		for _, d := range scan.Dependencies {
			if d.OperationKey == "" || d.OperationKey == "*" {
				continue
			}
			evidence := d.Evidence
			if evidence == "" {
				evidence = d.Source
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", d.Consumer, d.Producer, d.OperationKey, evidence)
			shown++
			if shown == preview {
				break
			}
		}
		_ = table.Flush()
		if count > shown {
			fmt.Fprintf(out, "Use --format json for all %d dependencies with operation details.\n", count)
		}
	}
	if len(scan.ClientSnapshots) > 0 {
		fmt.Fprintln(out, "\nBundled client specifications (excluded from publication)")
		for _, copy := range scan.ClientSnapshots {
			if copy.Producer != "" {
				fmt.Fprintf(out, "  %s → %s  %s compared with %s\n", copy.Consumer, copy.Producer, copy.RelPath, copy.ProducerPath)
			} else {
				fmt.Fprintf(out, "  %s  %s (client snapshot)\n", copy.Consumer, copy.RelPath)
			}
			if copy.MatchedOperations > 0 {
				fmt.Fprintf(out, "    %d shared operations. A bundled spec alone cannot establish usage.\n", copy.MatchedOperations)
			}
			fmt.Fprintf(out, "    %d missing from client, %d only in client\n", len(copy.MissingOperations), len(copy.ExtraOperations))
			ops := copy.MissingOperations
			if used := copy.UsedMissingOperations; len(used) > 0 {
				fmt.Fprintf(out, "    Client code calls %d missing operation(s)\n", len(used))
				ops = used
			}
			for _, op := range ops[:min(len(ops), 3)] {
				fmt.Fprintf(out, "    Missing %s\n", op)
			}
			if len(copy.MissingOperations) > 3 || len(copy.ExtraOperations) > 0 {
				fmt.Fprintln(out, "    Use --format json for the complete operation lists.")
			}
		}
	}
	if n := len(scan.RouteMatches); n > 0 {
		fmt.Fprintf(out, "\n%d source routes matched to OpenAPI\n", n)
		for _, m := range scan.RouteMatches[:min(n, preview)] {
			fmt.Fprintf(out, "  %s  %s  %s → %s  %s\n", m.ServiceName, m.Route, m.Location, m.SpecPath, m.Operation)
		}
		if n > preview {
			fmt.Fprintf(out, "Use --format json for all %d route matches.\n", n)
		}
	}
	if n := len(scan.ImplementationFindings); n > 0 {
		fmt.Fprintf(out, "\n%d source and contract findings\n", n)
		shown := 0
		for _, f := range scan.ImplementationFindings {
			if shown >= preview && f.Code != "INVALID_OPENAPI" {
				continue
			}
			where := strings.TrimSpace(strings.Join([]string{f.Operation, f.Location, f.SpecPath}, " "))
			fmt.Fprintf(out, "  %s  %s  %s\n    %s\n", f.Code, f.ServiceName, where, f.Message)
			shown++
		}
		if n > shown {
			fmt.Fprintf(out, "Use --format json for %d more findings.\n", n-shown)
		}
	}
}

// Keep rendered charts local. They may contain secrets alongside the
// workload manifests, so file mode does not send the input to a server.
func previewKubernetes(input io.Reader, filename, namespace string) (*domain.InfraDiscoveryResponse, error) {
	if filename != "-" {
		f, err := os.Open(filename)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		input = f
	}
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("rendered manifests exceed 32 MiB. Split them by namespace")
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty Kubernetes input. Provide rendered YAML or a kubectl JSON list")
	}
	return discovery.ParseKubernetesManifests(raw, namespace)
}

func writeInfraReport(out io.Writer, resp *domain.InfraDiscoveryResponse, format string) error {
	if format == "json" {
		if err := writeJSON(out, resp); err != nil {
			return err
		}
	} else {
		printInfraSummary(out, resp)
		if len(resp.Nodes) > 0 && len(resp.Edges) == 0 && resp.Source == "kubernetes" {
			fmt.Fprintln(out, "No direct service addresses were resolved. Send OTLP traces to confirm which services communicate.")
		}
	}
	if resp.Report != nil && len(resp.Report.Errors) > 0 {
		return fmt.Errorf("incomplete import: %s", strings.Join(resp.Report.Errors, "; "))
	}
	return nil
}
