package cli

import (
	"cmp"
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
	"github.com/ashita-ai/tessera/internal/localreview"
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
		Long:          "Trace calls from code to API contracts and check what a change could break.\nRun tessera preflight for a JSON report or connect an agent with tessera mcp --local .",
	}
	root.Example = `  tessera preflight               # Review tracked edits or inspect recent history
  tessera preflight src/api.ts:42 # Trace a call and check matching changes
  tessera repair -f text          # Prioritize fixes and rollout checks
  tessera init .                  # Inspect a project and print MCP, agent & CI setup
  tessera explore .               # Inspect a local map in your browser
  tessera mcp --local . --print-config  # Get JSON for your agent’s MCP client
  tessera review -f brief         # Review tracked edits against HEAD
  tessera review --head HEAD      # Compare the latest commit with its first parent
  tessera scan .                  # List services and dependencies in the terminal
  tessera demo                    # Try a sample change with no checkout`
	root.AddCommand(
		newInitCmd(),
		newDemoCmd(),
		newExploreCmd(),
		newServeCmd(),
		newScanCmd(),
		newPreflightCmd(),
		newRepairCmd(),
		newReviewCmd(),
		newWatchCmd(),
		newDiscoverCmd(),
		newDiffCmd(),
		newCheckCmd(),
		newReleaseCmd(),
		newPublishCmd(),
		newChangeSetCmd(),
		newDependencyCmd(),
		newMapCmd(),
		newMCPCmd(),
		newUsageCmd(),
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
	var serverURL, apiKey, formatFlag, workspaceFile string
	var doImport, noSynthesize bool

	cmd := &cobra.Command{
		Use:     "scan [path ... | git-url]",
		Short:   "Find services, contracts, dependencies and owners across projects",
		Long:    "Scan local directories and API files together, or scan a single Git URL. With --import, a running Tessera server reads one directory or Git URL and publishes compatible contracts or opens a review. Files are not uploaded.",
		Example: "  tessera scan .\n  tessera scan ./storefront ./catalog.yaml --format json\n  tessera scan --workspace ./tessera-workspace.yaml --format json\n  tessera scan . --import",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateFormat(formatFlag); err != nil {
				return err
			}
			synth := !noSynthesize

			var resp *domain.ScanResponse
			workspace := false
			if cmd.Flags().Changed("workspace") {
				if doImport {
					return fmt.Errorf("--workspace cannot be combined with --import")
				}
				if len(args) > 0 {
					return fmt.Errorf("choose either --workspace or positional paths")
				}
				wsCfg, wsInputs, err := discovery.LoadWorkspaceConfig(workspaceFile)
				if err != nil {
					return err
				}
				detected, err := discovery.AutoDetectWorkspaceInputs(wsInputs, discovery.AutoDetectOptions{SynthesizeContracts: synth})
				if err != nil {
					return err
				}
				workspace = true
				resp = detected.ToScanResponse(false, nil)
				resp.Path = cmp.Or(wsCfg.Name, workspaceName)
			} else if doImport {
				if len(args) > 1 {
					return fmt.Errorf("--import accepts one server-side directory or Git URL. Omit --import to scan a local workspace")
				}
				target := "."
				if len(args) == 1 {
					target = args[0]
				}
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
				inputs, err := resolveScanInputs(args)
				if err != nil {
					return err
				}
				if len(inputs.workspace) > 0 {
					workspace = true
					detected, err := discovery.AutoDetectWorkspace(inputs.workspace, discovery.AutoDetectOptions{SynthesizeContracts: synth})
					if err != nil {
						return err
					}
					resp = detected.ToScanResponse(false, nil)
					resp.Path = workspaceName
				} else if inputs.directory != "" {
					detected, err := discovery.AutoDetectWithOptions(inputs.directory, discovery.AutoDetectOptions{
						SynthesizeContracts: synth,
					})
					if err != nil {
						return err
					}
					resp = detected.ToScanResponse(false, nil)
				} else {
					syncer := discovery.NewGitSyncer(nil, nil, "", nil)
					out, err := syncer.ScanAndImport(cmd.Context(), inputs.gitURL, "", false, synth)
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
				case workspace:
					fmt.Fprintln(cmd.OutOrStdout(), "Run tessera explore with the same paths to inspect this workspace in your browser.")
				case !doImport:
					fmt.Fprintln(cmd.OutOrStdout(), "From the project root, run tessera explore . for a temporary browser map or tessera review to check tracked edits.\nTo keep the baseline, run tessera serve --scan . --addr 127.0.0.1:9440 --otlp-grpc off.")
				case resp.Report != nil && resp.Report.ChangeSetsCreated > 0:
					fmt.Fprintf(cmd.OutOrStdout(), "Opened %d ChangeSet(s). Run tessera changeset list%s to inspect the proposals.\n", resp.Report.ChangeSetsCreated, serverHint(cmd))
				case resp.Report != nil && len(resp.Report.Errors) == 0:
					fmt.Fprintf(cmd.OutOrStdout(), "Run tessera map%s to inspect dependencies or tessera check --help to compare an edit with an active contract.\n", serverHint(cmd))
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
	cmd.Flags().StringVar(&workspaceFile, "workspace", "", "Path to a tessera-workspace.yaml file listing local directories and API files")
	addServerFlags(cmd, &serverURL, &apiKey)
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
	addServerFlags(dockerCmd, &dockerServer, &dockerKey)
	dockerCmd.Flags().StringVarP(&dockerFmt, "format", "f", "table", "Output format (table|json)")

	discoverCmd.AddCommand(dockerCmd, newDiscoverKubernetesCmd())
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
	var serverURL, apiKey, localDir, format string
	cmd := &cobra.Command{
		Use:   "map",
		Args:  cobra.NoArgs,
		Short: "Inspect live service topology from Tessera or scan a local repo for specs",
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "table" && format != "json" {
				return fmt.Errorf("invalid --format %q (use table or json)", format)
			}
			if localDir != "" {
				scan, err := discovery.ScanDirectory(localDir)
				if err != nil {
					return err
				}
				if format == "json" {
					return writeJSON(cmd.OutOrStdout(), scan)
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
			if format == "json" {
				return writeJSON(cmd.OutOrStdout(), g)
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
	addServerFlags(cmd, &serverURL, &apiKey)
	cmd.Flags().StringVar(&localDir, "local", "", "Scan a local directory instead of querying server")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table|json)")
	return cmd
}

func newMCPCmd() *cobra.Command {
	var dbURL, base, head, workspaceFile, dockerImage string
	var serverURL, apiKey, environment string
	var printConfig, gitRoot, recordUsage bool
	var local []string
	cmd := &cobra.Command{
		Use:   "mcp",
		Args:  cobra.NoArgs,
		Short: "Run Tessera MCP server over stdio for AI coding agents",
		Long:  "Use --git-root for clients that launch in each checkout, --local for fixed paths or --workspace for a workspace file. With none of these flags the server uses the database. Add --print-config to generate a local client entry instead of waiting for JSON-RPC on stdin.",
		Example: `  tessera mcp --git-root --print-config
  tessera mcp --local . --print-config
  tessera mcp --local . --print-config --docker tessera:local
  tessera mcp --local ./storefront --local ./catalog.yaml --print-config
  tessera mcp --workspace ./tessera-workspace.yaml --print-config
  tessera mcp --local . --server https://tessera.internal --print-config
  tessera mcp --local . --head HEAD`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("docker") {
				if !printConfig {
					return fmt.Errorf("--docker requires --print-config. Try tessera mcp --local . --print-config --docker tessera:local")
				}
				if err := validateDockerImage(dockerImage); err != nil {
					return err
				}
			}
			observe, closeUsage := usageObserver(cmd, recordUsage && !printConfig)
			defer closeUsage()
			hasLocal := cmd.Flags().Changed("local")
			hasWorkspace := cmd.Flags().Changed("workspace")
			if !hasLocal && !hasWorkspace && !gitRoot {
				if printConfig {
					return fmt.Errorf("--print-config requires --local, --workspace or --git-root. Try tessera mcp --git-root --print-config")
				}
				if cmd.Flags().Changed("base") || cmd.Flags().Changed("head") {
					return fmt.Errorf("--base and --head require --local")
				}
				if cmd.Flags().Changed("server") || cmd.Flags().Changed("environment") || cmd.Flags().Changed("api-key") {
					return fmt.Errorf("--server requires --local or --workspace")
				}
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
				return srv.ServeStdio(ctx, cmd.InOrStdin(), cmd.OutOrStdout(), observe)
			}

			if printConfig && cmd.Flags().Changed("api-key") {
				return fmt.Errorf("do not pass --api-key with --print-config; configure TESSERA_API_KEY in your MCP client environment instead")
			}
			serverCfg, err := buildOptionalServerConfig(cmd, serverURL, apiKey, environment)
			if err != nil {
				return err
			}
			var printedServer, printedEnv string
			if serverCfg != nil {
				printedServer = serverCfg.URL
				printedEnv = serverCfg.Environment
			}
			emitServerConfigNote := func() {
				if serverCfg != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "Note: --api-key is omitted from the printed config. Set TESSERA_API_KEY in your MCP client environment if the server requires authentication.")
					if dockerImage != "" && isLoopbackServerURL(serverCfg.URL) {
						fmt.Fprintln(cmd.ErrOrStderr(), loopbackDockerHint(serverCfg.URL))
					}
				}
			}

			if gitRoot {
				if printConfig {
					if err := writeMCPConfig(cmd.OutOrStdout(), mcpConfigOptions{RecordUsage: recordUsage, GitRoot: true, Server: printedServer, Environment: printedEnv}); err != nil {
						return err
					}
					emitServerConfigNote()
					return nil
				}
				root, err := currentGitRoot(cmd.Context())
				if err != nil {
					return err
				}
				local = []string{root}
			}

			if hasWorkspace {
				if cmd.Flags().Changed("base") || cmd.Flags().Changed("head") {
					return fmt.Errorf("--base and --head require a single Git working directory")
				}
				_, wsInputs, err := discovery.LoadWorkspaceConfig(workspaceFile)
				if err != nil {
					return err
				}
				workspace, err := discovery.OpenWorkspaceInputs(wsInputs)
				if err != nil {
					return err
				}
				defer workspace.Close()
				if printConfig {
					if err := writeMCPConfig(cmd.OutOrStdout(), mcpConfigOptions{
						RecordUsage:     recordUsage,
						WorkspaceFile:   workspaceFile,
						WorkspaceInputs: wsInputs,
						Server:          printedServer,
						Environment:     printedEnv,
						DockerImage:     dockerImage,
					}); err != nil {
						return err
					}
					emitServerConfigNote()
					return nil
				}
				return mcp.ServeLocal(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), localreview.NewWorkspaceProject(workspace).WithServer(serverCfg), observe)
			}

			inputs, err := resolveScanInputs(local)
			if err != nil {
				return err
			}
			if inputs.gitURL != "" {
				return fmt.Errorf("--local requires local paths. Clone the repository first")
			}
			if len(inputs.workspace) > 0 {
				if cmd.Flags().Changed("base") || cmd.Flags().Changed("head") {
					return fmt.Errorf("--base and --head require a single Git working directory")
				}
				workspace, err := discovery.OpenWorkspace(inputs.workspace)
				if err != nil {
					return err
				}
				defer workspace.Close()
				if printConfig {
					if err := writeMCPConfig(cmd.OutOrStdout(), mcpConfigOptions{
						RecordUsage: recordUsage,
						LocalPaths:  inputs.workspace,
						Server:      printedServer,
						Environment: printedEnv,
						DockerImage: dockerImage,
					}); err != nil {
						return err
					}
					emitServerConfigNote()
					return nil
				}
				return mcp.ServeLocal(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), localreview.NewWorkspaceProject(workspace).WithServer(serverCfg), observe)
			}
			project, err := localreview.NewProject(cmd.Context(), inputs.directory, base, head, cmd.Flags().Changed("base"), cmd.Flags().Changed("head"))
			if err != nil {
				return err
			}
			if printConfig {
				// Explicit comparisons stay pinned across restarts. The default
				// working tree must still follow HEAD on every comparison.
				var pinned string
				if cmd.Flags().Changed("base") || cmd.Flags().Changed("head") {
					pinned = project.Base()
				}
				if err := writeMCPConfig(cmd.OutOrStdout(), mcpConfigOptions{
					RecordUsage: recordUsage,
					LocalPaths:  []string{project.Dir()},
					SingleDir:   true,
					Base:        pinned,
					Head:        project.Head(),
					Server:      printedServer,
					Environment: printedEnv,
					DockerImage: dockerImage,
				}); err != nil {
					return err
				}
				emitServerConfigNote()
				return nil
			}
			return mcp.ServeLocal(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), project.WithServer(serverCfg), observe)
		},
	}
	cmd.Flags().StringVar(&dbURL, "db", "", "Database URL (sqlite://./tessera.db or postgres://...)")
	cmd.Flags().BoolVar(&recordUsage, "record-usage", false, "Record per-user tool counts, outcomes, latency and response size for tessera usage")
	cmd.Flags().BoolVar(&printConfig, "print-config", false, "Print local mcpServers JSON and exit without starting the server")
	cmd.Flags().BoolVar(&gitRoot, "git-root", false, "Use the enclosing Git worktree at MCP startup, including in printed configurations")
	cmd.Flags().StringVar(&dockerImage, "docker", "", "Generate Docker-based MCP stdio config using this image (requires --print-config), e.g. tessera:local")
	cmd.Flags().StringArrayVar(&local, "local", nil, "Local project directory or API file. Repeat for cross-project context and impact without Git comparisons")
	cmd.Flags().StringVar(&workspaceFile, "workspace", "", "Path to a tessera-workspace.yaml file listing local directories and API files")
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local review baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Pin local context and review to a Git commit instead of working files")
	addOptionalServerFlags(cmd, &serverURL, &apiKey, &environment)
	cmd.MarkFlagsMutuallyExclusive("local", "db")
	cmd.MarkFlagsMutuallyExclusive("workspace", "db")
	cmd.MarkFlagsMutuallyExclusive("local", "workspace")
	cmd.MarkFlagsMutuallyExclusive("server", "db")
	cmd.MarkFlagsMutuallyExclusive("environment", "db")
	cmd.MarkFlagsMutuallyExclusive("api-key", "db")
	cmd.MarkFlagsMutuallyExclusive("record-usage", "docker")
	cmd.MarkFlagsMutuallyExclusive("docker", "db")
	for _, flag := range []string{"local", "workspace", "db", "docker", "base", "head"} {
		cmd.MarkFlagsMutuallyExclusive("git-root", flag)
	}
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
