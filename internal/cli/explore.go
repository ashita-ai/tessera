package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
	"github.com/ashita-ai/tessera/internal/store"
)

func newExploreCmd() *cobra.Command {
	var port uint16
	var manifest, namespace, base, head, workspaceFile string
	cmd := &cobra.Command{
		Use:     "explore [path ...]",
		Short:   "Map local projects and API files together or preview Kubernetes manifests",
		Long:    "Scan one or more local directories and API files into a fresh in-memory database and print the local browser URL. Stop with Ctrl+C to discard this session. The server listens only on this computer.",
		Example: "  tessera explore .\n  tessera explore --head HEAD\n  tessera explore ./storefront ./catalog ./billing.yaml\n  tessera explore --workspace ./tessera-workspace.yaml\n  helm template shop ./chart | tessera explore --k8s - -n shop",
		RunE: func(cmd *cobra.Command, args []string) error {
			var start serverStart
			historical := cmd.Flags().Changed("head")
			if historical && strings.TrimSpace(head) == "" {
				return fmt.Errorf("--head requires a local Git revision")
			}
			info := &config.ExploreInfo{Source: "repository"}
			if cmd.Flags().Changed("workspace") {
				if len(args) > 0 {
					return fmt.Errorf("choose either --workspace or positional paths")
				}
				if cmd.Flags().Changed("k8s") || cmd.Flags().Changed("namespace") {
					return fmt.Errorf("--workspace cannot be combined with --k8s or --namespace")
				}
				if historical {
					return fmt.Errorf("--head requires a single Git working directory")
				}
				if cmd.Flags().Changed("base") {
					return fmt.Errorf("--base requires a single Git working directory")
				}
				wsCfg, wsInputs, err := discovery.LoadWorkspaceConfig(workspaceFile)
				if err != nil {
					return err
				}
				start.workspace = wsInputs
				info.Source, info.Name = "workspace", cmp.Or(wsCfg.Name, workspaceName)
				for _, input := range wsInputs {
					info.Inputs = append(info.Inputs, cmp.Or(input.Name, filepath.Base(input.Path)))
				}
			} else if cmd.Flags().Changed("k8s") {
				if historical {
					return fmt.Errorf("--head requires a single Git working directory")
				}
				if cmd.Flags().Changed("base") {
					return fmt.Errorf("--base requires a local Git working tree")
				}
				if len(args) > 0 {
					return fmt.Errorf("choose either a repository directory or --k8s")
				}
				preview, err := previewKubernetes(cmd.InOrStdin(), manifest, namespace)
				if err != nil {
					return err
				}
				if len(preview.Nodes) == 0 {
					return fmt.Errorf("no Kubernetes workloads or Services found. Check the namespace and render templates first")
				}
				start.manifests = preview
				info.Source = "kubernetes"
				info.Name = filepath.Base(manifest)
				if manifest == "-" {
					info.Name = "Rendered manifests"
				}
				if namespace != "" {
					info.Name += " (" + namespace + ")"
				}
			} else if cmd.Flags().Changed("namespace") {
				return fmt.Errorf("--namespace requires --k8s")
			} else if inputs, err := resolveScanInputs(args); err != nil {
				return err
			} else if inputs.gitURL != "" {
				return fmt.Errorf("explore needs a local project. Clone the repository first or use tessera scan")
			} else if len(inputs.workspace) > 0 {
				if historical {
					return fmt.Errorf("--head requires a single Git working directory")
				}
				if cmd.Flags().Changed("base") {
					return fmt.Errorf("--base requires a single Git working directory")
				}
				wsInputs := make([]discovery.WorkspaceInput, len(inputs.workspace))
				for i, input := range inputs.workspace {
					wsInputs[i] = discovery.WorkspaceInput{Path: input}
					info.Inputs = append(info.Inputs, filepath.Base(input))
				}
				start.workspace = wsInputs
				info.Source, info.Name = "workspace", workspaceName
			} else {
				dir := inputs.directory
				start.scanTargets = []string{dir}
				info.Name = filepath.Base(dir)
				if historical {
					if !cmd.Flags().Changed("base") {
						base = head + "^1"
					}
					parent, target, err := localreview.ResolvePair(cmd.Context(), dir, base, head)
					if err != nil {
						return err
					}
					info.ReviewHead, info.ReviewBase = target, parent
				} else if _, err := localreview.ResolveBase(cmd.Context(), dir, base); err == nil {
					info.ReviewBase = base
				} else if cmd.Flags().Changed("base") {
					return err
				}
			}
			cfg := config.Config{
				HTTPAddr: fmt.Sprintf("127.0.0.1:%d", port), OTLPGRPCAddr: "off", DatabaseURL: "sqlite://:memory:",
				AuthDisabled: true, Environment: "development", ZombieWindow: 30 * 24 * time.Hour, Explore: info,
			}
			return runServer(cmd, cfg, start)
		},
	}
	cmd.Flags().Uint16Var(&port, "port", 0, "Local HTTP port (default selects a free port)")
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git revision for on-demand review of tracked contract changes")
	cmd.Flags().StringVar(&head, "head", "", "Map this local commit and compare it with its first parent or --base, ignoring working tree edits")
	cmd.Flags().StringVar(&manifest, "k8s", "", "Rendered Kubernetes YAML or JSON file, or - for stdin")
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "Limit a rendered map to this Kubernetes namespace")
	cmd.Flags().StringVar(&workspaceFile, "workspace", "", "Path to a tessera-workspace.yaml file listing local directories and API files")
	return cmd
}

// Read the operations that were actually imported. A skipped spec or a
// duplicate interface name must never acquire another file’s operations.
// This runs once against explore's private in-memory store, before serving.
func linkExploreOperations(ctx context.Context, st store.Store, scan *domain.ScanResponse) error {
	if len(scan.Specs) == 0 {
		return nil
	}
	type key struct{ service, name string }
	specs := map[key]*domain.DiscoveredSpecInfo{}
	providers := map[string]bool{}
	for i := range scan.Specs {
		spec := &scan.Specs[i]
		providers[spec.ServiceName] = true
		k := key{spec.ServiceName, spec.InterfaceName}
		if _, exists := specs[k]; exists {
			specs[k] = nil
		} else {
			specs[k] = spec
		}
	}
	services, err := st.ListServices(ctx, store.ServiceFilter{Limit: len(scan.Services) + 1})
	if err != nil {
		return err
	}
	byName := map[string]string{}
	for _, svc := range services {
		if _, exists := byName[svc.Name]; exists {
			byName[svc.Name] = ""
		} else {
			byName[svc.Name] = svc.ID
		}
	}
	for service := range providers {
		id := byName[service]
		if id == "" {
			continue
		}
		interfaces, err := st.ListInterfacesByService(ctx, id)
		if err != nil {
			return err
		}
		for _, iface := range interfaces {
			spec := specs[key{service, iface.Name}]
			if spec == nil || iface.ActiveContractID == "" || spec.Protocol != iface.Protocol {
				continue
			}
			contract, err := st.GetContract(ctx, iface.ActiveContractID)
			if err != nil {
				return err
			}
			spec.InterfaceID = iface.ID
			for _, op := range contract.Operations {
				spec.OperationKeys = append(spec.OperationKeys, op.Key)
			}
		}
	}
	return nil
}

// Capture the startup result once. Keep the absolute scan root, sync errors
// and repository metadata out of the local report and the health response.
func exploreSnapshot(name string, scan *domain.ScanResponse) ([]byte, error) {
	snapshot := domain.ScanResponse{
		Path: name, Imported: scan.Imported, Services: scan.Services, Specs: scan.Specs,
		Dependencies: scan.Dependencies, ClientSnapshots: scan.ClientSnapshots,
		RouteMatches: scan.RouteMatches, ImplementationFindings: scan.ImplementationFindings,
	}
	if scan.Report != nil {
		summary := *scan.Report
		summary.RepoName, summary.RepoID, summary.CommitSHA, summary.Errors = "", "", "", nil
		snapshot.Report = &summary
	}
	return json.Marshal(snapshot)
}

// The temporary server uses no API key. Only its own loopback origin can
// act on the project from a browser. A local CLI can omit Origin.
func localExploreHandler(addr string, next http.Handler, scan []byte, review http.Handler) http.Handler {
	if len(scan) > 0 {
		mux := http.NewServeMux()
		if review != nil {
			mux.Handle("POST /api/v1/explore/review", review)
			mux.Handle("POST /api/v1/explore/history", review)
			mux.Handle("POST /api/v1/explore/watches", review)
			mux.Handle("POST /api/v1/explore/impact", review)
		}
		mux.HandleFunc("GET /api/v1/explore/scan", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(scan)
		})
		mux.Handle("/", next)
		next = mux
	}
	protect := http.NewCrossOriginProtection()
	return protect.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+addr) {
			http.Error(w, "Open this map at the address printed by tessera explore", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// A route outside a partial API description is a coverage boundary.
// Keep that separate from diagnostics such as an unreadable document.
func describeExploreCoverage(info *config.ExploreInfo, findings []domain.ImplementationFinding) {
	for _, finding := range findings {
		switch finding.Code {
		case "CALLED_ROUTE_UNDOCUMENTED":
			info.CalledUnmatchedRoutes++
			info.UnmatchedRoutes++
		case "UNDOCUMENTED_ROUTE":
			info.UnmatchedRoutes++
		}
	}
	if n := len(findings) - info.UnmatchedRoutes; n > 0 {
		info.Warnings = append(info.Warnings, fmt.Sprintf("Other source and contract findings in the scan report · %d", n))
	}
}

func warnExploreImport(info *config.ExploreInfo, report *domain.SyncReport) {
	if report == nil {
		return
	}
	if n := len(report.Errors); n > 0 {
		// Detailed parser errors go to the terminal, away from health checks.
		info.Warnings = append(info.Warnings, fmt.Sprintf("Import incomplete (%d errors). Check the terminal for details.", n))
	}
}

func printExplore(cmd *cobra.Command, addr string, info *config.ExploreInfo) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "%s · %d nodes · %d contracts · %d dependencies\n", info.Name, info.Services, info.Contracts, info.Dependencies)
	if info.UnmatchedRoutes > 0 {
		fmt.Fprintf(out, "%d routes outside OpenAPI · %d with callers in source. Open Contracts to inspect.\n", info.UnmatchedRoutes, info.CalledUnmatchedRoutes)
	}
	for _, warning := range info.Warnings {
		fmt.Fprintln(out, strings.TrimSpace(warning))
	}
	fmt.Fprintf(out, "Use tessera map --server http://%s in another terminal. Press Ctrl+C to discard this map.\n", addr)
}
