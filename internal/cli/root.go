package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

// NewRootCmd builds the Tessera CLI command tree.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "tessera",
		Version:       config.Version,
		SilenceErrors: true,
		SilenceUsage:  true,
		Short:         "Service topology mapping & native service contract coordination",
		Long:          "Tessera maps live service topologies from OTLP traces and coordinates breaking changes across OpenAPI, gRPC, and GraphQL service contracts.",
	}
	root.Example = "  tessera explore .    # Open a temporary local map in the browser\n  tessera scan .       # Map your repository locally\n  tessera review       # Check edited contracts against HEAD\n  tessera demo         # Resolve a sample breaking change in the browser"
	root.AddCommand(
		newDemoCmd(),
		newExploreCmd(),
		newServeCmd(),
		newScanCmd(),
		newReviewCmd(),
		newDiscoverCmd(),
		newDiffCmd(),
		newCheckCmd(),
		newPublishCmd(),
		newChangeSetCmd(),
		newMapCmd(),
		newMCPCmd(),
	)
	return root
}

func newEngineRegistry() *engine.Registry {
	return engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
}

// Resolve relative directory arguments only on the machine doing the scan.
// A remote server resolves its own paths. Leave Git URLs and invalid input
// untouched so that ValidateGitSource applies the same rules everywhere.
func localScanTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || filepath.IsAbs(s) || strings.ContainsAny(s, ":\x00\r\n") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "git@") {
		return raw
	}
	if abs, err := filepath.Abs(s); err == nil {
		return abs
	}
	return raw
}

func newScanCmd() *cobra.Command {
	var serverURL, apiKey, formatFlag string
	var doImport, noSynthesize bool

	cmd := &cobra.Command{
		Use:     "scan [path-or-git-url]",
		Short:   "Find services, contracts, dependencies and owners in a repository",
		Long:    "Scan a local directory or Git URL without a server. With --import, a running Tessera server reads the path or URL and publishes compatible contracts or opens a review. Files are not uploaded.",
		Example: "  tessera scan .\n  tessera scan . --format json\n  tessera scan . --import",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateFormat(formatFlag); err != nil {
				return err
			}
			target := "."
			if len(args) == 1 {
				target = args[0]
			}
			synth := !noSynthesize

			var resp *domain.ScanResponse
			if doImport {
				if u, err := url.Parse(serverURL); err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1") {
					if local, cleaned, err := discovery.ValidateGitSource(localScanTarget(target)); err == nil && local {
						target = cleaned
					}
				}
				payload := map[string]any{
					"path":                 target,
					"auto_import":          true,
					"synthesize_contracts": synth,
				}
				var out domain.ScanResponse
				if err := serverJSON(cmd.Context(), http.MethodPost, serverURL, apiKey, "/api/v1/discover/scan", payload, &out); err != nil {
					return err
				}
				resp = &out
			} else {
				isLocal, cleaned, err := discovery.ValidateGitSource(localScanTarget(target))
				if err != nil {
					return err
				}
				if isLocal {
					detected, err := discovery.AutoDetectWithOptions(cleaned, discovery.AutoDetectOptions{
						SynthesizeContracts: synth,
					})
					if err != nil {
						return err
					}
					resp = detected.ToScanResponse(false, nil)
				} else {
					syncer := discovery.NewGitSyncer(nil, nil, "", nil)
					out, err := syncer.ScanAndImport(cmd.Context(), cleaned, "", false, synth)
					if err != nil {
						return err
					}
					resp = out
				}
			}

			if formatFlag == "json" {
				if err := writeJSON(cmd.OutOrStdout(), resp); err != nil {
					return err
				}
			} else {
				printScanSummary(cmd.OutOrStdout(), resp)
				switch {
				case len(resp.Services) == 0:
					fmt.Fprintln(cmd.OutOrStdout(), "No services found. Scan a project directory or add tessera.yaml with a service name and interface specs.")
				case !doImport:
					fmt.Fprintln(cmd.OutOrStdout(), "From the project root, run tessera explore . for a temporary browser map or tessera review to check tracked edits.\nTo keep the baseline, run tessera serve --scan . --addr 127.0.0.1:9440 --otlp-grpc off.")
				case resp.Report != nil && resp.Report.ChangeSetsCreated > 0:
					fmt.Fprintf(cmd.OutOrStdout(), "Opened %d ChangeSet(s). Run tessera changeset list to inspect the proposals.\n", resp.Report.ChangeSetsCreated)
				case resp.Report != nil && len(resp.Report.Errors) == 0:
					fmt.Fprintln(cmd.OutOrStdout(), "Run tessera map to inspect dependencies or tessera check --help to compare an edit with an active contract.")
				}
			}
			if resp.Report != nil && len(resp.Report.Errors) > 0 {
				return fmt.Errorf("incomplete import: %s", strings.Join(resp.Report.Errors, "; "))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&doImport, "import", false, "Import services and dependencies and submit contracts to the running server")
	cmd.Flags().BoolVar(&noSynthesize, "no-synthesize", false, "Disable synthesizing draft OpenAPI specs from source routes")
	cmd.Flags().StringVar(&serverURL, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL (used with --import)")
	addAPIKeyFlag(cmd, &apiKey)
	cmd.Flags().StringVarP(&formatFlag, "format", "f", "table", "Output format (table|json)")
	return cmd
}

func newDiscoverCmd() *cobra.Command {
	discoverCmd := &cobra.Command{
		Use:   "discover",
		Short: "Map running Docker containers, Kubernetes clusters or rendered manifests",
	}

	// tessera discover docker
	var dockerServer, dockerKey, dockerFmt string
	var dockerImport bool
	dockerCmd := &cobra.Command{
		Use:   "docker",
		Args:  cobra.NoArgs,
		Short: "Inspect running Docker containers to map services, databases, queues, and dependencies",
		RunE: func(cmd *cobra.Command, args []string) error {
			var resp *domain.InfraDiscoveryResponse
			if err := validateFormat(dockerFmt); err != nil {
				return err
			}
			if dockerImport {
				var out domain.InfraDiscoveryResponse
				if err := serverJSON(cmd.Context(), http.MethodPost, dockerServer, dockerKey, "/api/v1/discover/docker", map[string]any{"auto_import": true}, &out); err != nil {
					return err
				}
				resp = &out
			} else {
				out, err := discovery.DiscoverDocker(cmd.Context(), nil, false)
				if err != nil {
					return err
				}
				resp = out
			}
			return writeInfraReport(cmd.OutOrStdout(), resp, dockerFmt)
		},
	}
	dockerCmd.Flags().BoolVar(&dockerImport, "import", false, "Import discovered containers into a running Tessera server")
	dockerCmd.Flags().StringVar(&dockerServer, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	addAPIKeyFlag(dockerCmd, &dockerKey)
	dockerCmd.Flags().StringVarP(&dockerFmt, "format", "f", "table", "Output format (table|json)")

	// tessera discover k8s
	var k8sServer, k8sKey, k8sFmt, k8sNS, k8sCtx, k8sFile string
	var k8sImport bool
	k8sCmd := &cobra.Command{
		Use:     "k8s",
		Args:    cobra.NoArgs,
		Short:   "Map Kubernetes workloads and Services from rendered manifests or kubectl",
		Example: "  helm template my-app ./chart | tessera discover k8s --file -\n  tessera discover k8s --file deployment.yaml -n shop\n  tessera discover k8s --context dev -n shop",
		RunE: func(cmd *cobra.Command, args []string) error {
			var resp *domain.InfraDiscoveryResponse
			if err := validateFormat(k8sFmt); err != nil {
				return err
			}
			if cmd.Flags().Changed("file") {
				out, err := previewKubernetes(cmd.InOrStdin(), k8sFile, k8sNS)
				if err != nil {
					return err
				}
				resp = out
			} else if k8sImport {
				var out domain.InfraDiscoveryResponse
				payload := map[string]any{
					"namespace":   k8sNS,
					"context":     k8sCtx,
					"auto_import": true,
				}
				if err := serverJSON(cmd.Context(), http.MethodPost, k8sServer, k8sKey, "/api/v1/discover/k8s", payload, &out); err != nil {
					return err
				}
				resp = &out
			} else {
				out, err := discovery.DiscoverKubernetes(cmd.Context(), nil, k8sCtx, k8sNS, false)
				if err != nil {
					return err
				}
				resp = out
			}
			return writeInfraReport(cmd.OutOrStdout(), resp, k8sFmt)
		},
	}
	k8sCmd.Flags().StringVarP(&k8sNS, "namespace", "n", "", "Kubernetes namespace (defaults to all non-system namespaces)")
	k8sCmd.Flags().StringVar(&k8sCtx, "context", "", "kubectl context override")
	k8sCmd.Flags().BoolVar(&k8sImport, "import", false, "Import discovered workloads into a running Tessera server")
	k8sCmd.Flags().StringVar(&k8sServer, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	addAPIKeyFlag(k8sCmd, &k8sKey)
	k8sCmd.Flags().StringVarP(&k8sFmt, "format", "f", "table", "Output format (table|json)")

	k8sCmd.Flags().StringVar(&k8sFile, "file", "", "Preview rendered YAML or JSON locally, using - for stdin")
	k8sCmd.MarkFlagsMutuallyExclusive("file", "context")
	k8sCmd.MarkFlagsMutuallyExclusive("file", "import")
	discoverCmd.AddCommand(dockerCmd, k8sCmd)
	return discoverCmd
}

func newDiffCmd() *cobra.Command {
	var protoFlag, modeFlag, formatFlag string
	cmd := &cobra.Command{
		Use:   "diff <old-spec> <new-spec>",
		Short: "Run a native protocol compatibility diff locally (OpenAPI, gRPC .proto, GraphQL)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateFormat(formatFlag); err != nil {
				return err
			}
			oldBytes, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			newBytes, err := os.ReadFile(args[1])
			if err != nil {
				return err
			}
			proto := domain.Protocol(protoFlag)
			if proto == "" {
				p, ok := engine.DetectProtocol(args[0], string(oldBytes))
				if !ok {
					return fmt.Errorf("could not detect protocol from %s; specify --protocol (openapi|grpc|graphql)", args[0])
				}
				proto = p
			}
			mode := domain.CompatibilityMode(modeFlag)
			if mode == "" {
				mode = domain.CompatBackward
			}
			if !mode.Valid() {
				return fmt.Errorf("unsupported compatibility mode %q", mode)
			}
			eng, err := newEngineRegistry().Get(proto)
			if err != nil {
				return err
			}
			before, after := string(oldBytes), string(newBytes)
			if proto == domain.ProtocolGRPC {
				before, err = discovery.BundleProtoFile("", args[0], before)
				if err != nil {
					return fmt.Errorf("old protobuf: %w", err)
				}
				after, err = discovery.BundleProtoFile("", args[1], after)
				if err != nil {
					return fmt.Errorf("new protobuf: %w", err)
				}
			}
			res, err := eng.Diff(before, after, mode)
			if err != nil {
				return err
			}
			if formatFlag == "json" {
				if err := writeJSON(cmd.OutOrStdout(), res); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Protocol: %s | Mode: %s | Change: %s\n", res.Protocol, mode, strings.ToUpper(string(res.ChangeType)))
				fmt.Fprintf(cmd.OutOrStdout(), "Summary:  %s\n\n", res.Summary)
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "SEVERITY\tCODE\tPATH\tMESSAGE")
				for _, ch := range res.Changes {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", strings.ToUpper(string(ch.Severity)), ch.Code, ch.Path, ch.Message)
					if ch.Suggestion != "" {
						fmt.Fprintf(tw, "\t\t\t%s\n", ch.Suggestion)
					}
				}
				_ = tw.Flush()
			}
			if res.IsBreaking {
				return ErrBreaking
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&protoFlag, "protocol", "p", "", "Protocol override (openapi|grpc|graphql)")
	cmd.Flags().StringVarP(&modeFlag, "mode", "m", "backward", "Compatibility mode (backward|forward|full|none)")
	cmd.Flags().StringVarP(&formatFlag, "format", "f", "table", "Output format (table|json)")
	return cmd
}

func newMapCmd() *cobra.Command {
	var serverURL, apiKey, localDir string
	cmd := &cobra.Command{
		Use:   "map",
		Args:  cobra.NoArgs,
		Short: "Inspect live service topology from Tessera or scan a local repo for specs",
		RunE: func(cmd *cobra.Command, args []string) error {
			if localDir != "" {
				scan, err := discovery.ScanDirectory(localDir)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Scanned %s: %d manifest(s), %d spec file(s), %d CODEOWNERS rule(s)\n\n",
					scan.RootDir, len(scan.Manifests), len(scan.Specs), len(scan.CodeOwners))
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "PROTOCOL\tNAME\tPATH")
				for _, sp := range scan.Specs {
					fmt.Fprintf(tw, "%s\t%s\t%s\n", sp.Protocol, sp.Name, sp.RelPath)
				}
				_ = tw.Flush()
				return nil
			}
			var g topology.ServiceGraph
			if err := serverJSON(cmd.Context(), http.MethodGet, serverURL, apiKey, "/api/v1/topology", nil, &g); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Services: %d | Dependency Edges: %d\n\n", len(g.Nodes), len(g.Edges))
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "CONSUMER\tPRODUCER\tCALLS\tP99(ms)\tSOURCES\tUNDECLARED")
			for _, e := range g.Edges {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%.1f\t%s\t%v\n",
					e.ConsumerName, e.ProducerName, e.TotalCalls, e.MaxLatencyP99, strings.Join(e.Sources, ","), e.Undeclared)
			}
			_ = tw.Flush()
			return nil
		},
	}
	cmd.Flags().StringVar(&serverURL, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	addAPIKeyFlag(cmd, &apiKey)
	cmd.Flags().StringVar(&localDir, "local", "", "Scan a local directory instead of querying server")
	return cmd
}

func newMCPCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{
		Use:   "mcp",
		Args:  cobra.NoArgs,
		Short: "Run Tessera MCP server over stdio for AI coding agents",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.LoadFromEnv()
			if dbURL != "" {
				cfg.DatabaseURL = dbURL
			}
			ctx := cmd.Context()
			st, err := sqlstore.Open(ctx, cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer st.Close()
			coord := coordinator.New(st, newEngineRegistry(), nil, cfg.AllowZeroTrafficAutoPass)
			srv := mcp.NewServer(st, coord, cfg.ZombieWindow)
			return srv.ServeStdio(ctx, os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().StringVar(&dbURL, "db", "", "Database URL (sqlite://./tessera.db or postgres://...)")
	return cmd
}

func printScanSummary(out io.Writer, resp *domain.ScanResponse) {
	var appSvcs, dbs, queues, externals []domain.DiscoveredService
	for _, s := range resp.Services {
		switch s.Kind {
		case domain.NodeDatabase:
			dbs = append(dbs, s)
		case domain.NodeQueue:
			queues = append(queues, s)
		case domain.NodeExternal:
			externals = append(externals, s)
		default:
			appSvcs = append(appSvcs, s)
		}
	}

	fmt.Fprintf(out, "Tessera Scan: %s\n", resp.Path)
	fmt.Fprintf(out, "Found %d service(s), %d database(s), %d queue(s), %d external API(s), %d spec(s), %d edge(s)\n",
		len(appSvcs), len(dbs), len(queues), len(externals), len(resp.Specs), len(resp.Dependencies))
	if resp.Imported && resp.Report != nil {
		fmt.Fprintf(out, "Imported into server: %d node(s), %d contract(s) published, %d edge(s)\n",
			len(resp.Report.ServicesDiscovered), resp.Report.ContractsPublished, resp.Report.DependenciesInferred)
	}
	fmt.Fprintln(out)

	for _, s := range appSvcs {
		lang := s.Language
		if lang == "" {
			lang = "unknown"
		}
		fmt.Fprintf(out, "● %s  [%s · %s]", s.Name, lang, s.Source)
		if s.RootPath != "" {
			fmt.Fprintf(out, "  (%s)", s.RootPath)
		}
		fmt.Fprintln(out)
		if len(s.ServiceAliases) > 0 {
			fmt.Fprintf(out, "    Kubernetes Services: %s\n", strings.Join(s.ServiceAliases, ", "))
		}
		if s.RuntimeNeeds != nil && len(s.RuntimeNeeds.InferredOwners) > 0 {
			fmt.Fprintf(out, "    Owners:    %s\n", strings.Join(s.RuntimeNeeds.InferredOwners, ", "))
		}
		if s.RuntimeNeeds != nil && len(s.RuntimeNeeds.ExposedRoutes) > 0 {
			routes := s.RuntimeNeeds.ExposedRoutes
			suffix := ""
			if len(routes) > 6 {
				suffix = fmt.Sprintf(" (+%d more)", len(routes)-6)
				routes = routes[:6]
			}
			fmt.Fprintf(out, "    Exposes:   %s%s\n", strings.Join(routes, ", "), suffix)
		}
		if len(s.Dependencies) > 0 {
			fmt.Fprintf(out, "    Talks To:  %s\n", strings.Join(s.Dependencies, ", "))
		}
		if s.RuntimeNeeds != nil {
			var needParts []string
			if len(s.RuntimeNeeds.Databases) > 0 {
				needParts = append(needParts, "DBs: "+strings.Join(s.RuntimeNeeds.Databases, ", "))
			}
			if len(s.RuntimeNeeds.Queues) > 0 {
				needParts = append(needParts, "Queues: "+strings.Join(s.RuntimeNeeds.Queues, ", "))
			}
			if len(s.RuntimeNeeds.ExternalAPIs) > 0 {
				needParts = append(needParts, "External: "+strings.Join(s.RuntimeNeeds.ExternalAPIs, ", "))
			}
			if len(needParts) > 0 {
				fmt.Fprintf(out, "    Needs:     %s\n", strings.Join(needParts, " | "))
			}
			if len(s.RuntimeNeeds.EnvVars) > 0 {
				envs := s.RuntimeNeeds.EnvVars
				suffix := ""
				if len(envs) > 8 {
					suffix = fmt.Sprintf(" (+%d more)", len(envs)-8)
					envs = envs[:8]
				}
				fmt.Fprintf(out, "    Env Vars:  %s%s\n", strings.Join(envs, ", "), suffix)
			}
		}
		fmt.Fprintln(out)
	}

	if len(dbs)+len(queues)+len(externals) > 0 {
		fmt.Fprintln(out, "Infrastructure & External Nodes:")
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KIND\tNAME\tSOURCE")
		for _, n := range append(append(dbs, queues...), externals...) {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", n.Kind, n.Name, n.Source)
		}
		_ = tw.Flush()
		fmt.Fprintln(out)
	}

	if len(resp.Specs) > 0 {
		fmt.Fprintln(out, "Contracts / Specs:")
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVICE\tINTERFACE\tPROTOCOL\tPATH")
		for _, sp := range resp.Specs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", sp.ServiceName, sp.InterfaceName, sp.Protocol, sp.RelPath)
		}
		_ = tw.Flush()
	}
	printScanEvidence(out, resp)
}

func printInfraSummary(out io.Writer, resp *domain.InfraDiscoveryResponse) {
	fmt.Fprintf(out, "Tessera Discovery (%s): %d node(s), %d edge(s)\n", resp.Source, len(resp.Nodes), len(resp.Edges))
	if resp.Imported && resp.Report != nil {
		fmt.Fprintf(out, "Imported into server: %d node(s), %d edge(s)\n", len(resp.Report.ServicesDiscovered), resp.Report.DependenciesInferred)
	}
	for _, w := range resp.Warnings {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}
	fmt.Fprintln(out)
	if len(resp.Nodes) > 0 {
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		if resp.Source == "kubernetes" {
			fmt.Fprintln(tw, "NAMESPACE\tNAME\tWORKLOAD\tKIND\tSERVICE ALIASES\tOWNERS")
			for _, n := range resp.Nodes {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", n.Namespace, n.Name, n.WorkloadKind, n.Kind, strings.Join(n.ServiceAliases, ", "), strings.Join(n.InferredOwners, ", "))
			}
		} else {
			fmt.Fprintln(tw, "KIND\tNAME\tIMAGE\tNAMESPACE\tOWNERS")
			for _, n := range resp.Nodes {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", n.Kind, n.Name, n.Image, n.Namespace, strings.Join(n.InferredOwners, ", "))
			}
		}
		_ = tw.Flush()
		fmt.Fprintln(out)
	}
	if len(resp.Edges) > 0 {
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CONSUMER\tPRODUCER\tSOURCE\tEVIDENCE")
		for _, e := range resp.Edges {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.Consumer, e.Producer, e.Source, e.Evidence)
		}
		_ = tw.Flush()
	}
}
