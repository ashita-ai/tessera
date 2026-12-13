package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

// NewRootCmd builds the Tessera CLI command tree.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "tessera",
		Short: "Service topology mapping & native service contract coordination",
		Long:  "Tessera maps live service topologies from OTLP traces and coordinates breaking changes across OpenAPI, gRPC, and GraphQL service contracts.",
	}
	root.AddCommand(
		newServeCmd(),
		newScanCmd(),
		newDiscoverCmd(),
		newDiffCmd(),
		newCheckCmd(),
		newPublishCmd(),
		newMapCmd(),
		newMCPCmd(),
	)
	return root
}

func newEngineRegistry() *engine.Registry {
	return engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
}

func newServeCmd() *cobra.Command {
	var httpAddr, otlpGRPCAddr, dbURL, scanTarget string
	var seedDemo bool

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start Tessera server (REST API, embedded UI, OTLP HTTP/gRPC receiver, MCP)",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.LoadFromEnv()
			if httpAddr != "" {
				cfg.HTTPAddr = httpAddr
			}
			if otlpGRPCAddr != "" {
				cfg.OTLPGRPCAddr = otlpGRPCAddr
			}
			if dbURL != "" {
				cfg.DatabaseURL = dbURL
			}

			logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			st, err := sqlstore.Open(ctx, cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer st.Close()

			reg := newEngineRegistry()
			disp := notify.NewDispatcher(st, cfg.WebhookSecret, cfg.WebhookAllowedDomains, cfg.AllowPrivateWebhooks)
			coord := coordinator.New(st, reg, disp, cfg.AllowZeroTrafficAutoPass)
			otlpRx := topology.NewOTLPReceiver(st)
			mcpSrv := mcp.NewServer(st, coord, cfg.ZombieWindow)
			syncer := discovery.NewGitSyncer(st, coord, "", logger)

			if scanTarget != "" {
				logger.Info("scanning repository for zero-config topology discovery", "target", scanTarget)
				scanResp, err := syncer.ScanAndImport(ctx, scanTarget, "", true, true)
				if err != nil {
					logger.Warn("startup scan failed", "target", scanTarget, "err", err)
				} else {
					logger.Info("startup scan imported",
						"target", scanResp.Path,
						"nodes", len(scanResp.Services),
						"specs", len(scanResp.Specs),
						"edges", len(scanResp.Dependencies),
					)
				}
			}

			if seedDemo && scanTarget == "" {
				const demoRepoURL = "https://github.com/ashita-ai/akashi"
				logger.Info("seeding live demo from repository", "repo", demoRepoURL)
				repo := &domain.Repo{
					Name:                "ashita-ai/akashi",
					GitURL:              demoRepoURL,
					DefaultBranch:       "main",
					SyncEnabled:         true,
					PollIntervalSeconds: 600,
				}
				if err := st.CreateRepo(ctx, repo); err == nil {
					if rep, syncErr := syncer.SyncRepo(ctx, repo.ID); syncErr == nil {
						logger.Info("live demo repository mapped",
							"repo", repo.Name,
							"services", len(rep.ServicesDiscovered),
							"specs", rep.SpecsFound,
							"contracts", rep.ContractsPublished,
							"edges", rep.DependenciesInferred,
						)
					} else {
						logger.Warn("live demo repo sync failed, falling back to offline demo", "err", syncErr)
						_ = st.DeleteRepo(ctx, repo.ID)
						_ = SeedDemo(ctx, st, coord)
					}
				} else if err := SeedDemo(ctx, st, coord); err != nil {
					logger.Warn("seed demo failed", "err", err)
				}
			}

			// Start background repository sync poller.
			poller := discovery.NewRepoPoller(st, syncer, 30*time.Second, logger)
			poller.Start(ctx)

			// Start embedded OTLP gRPC trace receiver if configured.
			var grpcSrv *grpc.Server
			if cfg.OTLPGRPCAddr != "" && cfg.OTLPGRPCAddr != "off" {
				lis, err := net.Listen("tcp", cfg.OTLPGRPCAddr)
				if err != nil {
					logger.Warn("OTLP gRPC port unavailable, continuing with HTTP OTLP only", "addr", cfg.OTLPGRPCAddr, "err", err)
				} else {
					grpcSrv = grpc.NewServer()
					coltracepb.RegisterTraceServiceServer(grpcSrv, otlpRx)
					go func() {
						logger.Info("OTLP gRPC receiver listening", "addr", cfg.OTLPGRPCAddr)
						if err := grpcSrv.Serve(lis); err != nil {
							logger.Error("OTLP gRPC server stopped", "err", err)
						}
					}()
				}
			}

			apiSrv := api.NewServer(cfg, st, reg, coord, otlpRx, mcpSrv, syncer, logger)
			httpSrv := &http.Server{
				Addr:              cfg.HTTPAddr,
				Handler:           apiSrv,
				ReadHeaderTimeout: 10 * time.Second,
			}

			go func() {
				<-ctx.Done()
				shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpSrv.Shutdown(shutCtx)
				if grpcSrv != nil {
					grpcSrv.GracefulStop()
				}
			}()

			logger.Info("Tessera v2 listening",
				"http", cfg.HTTPAddr,
				"db_dialect", st.Dialect(),
				"otlp_http", cfg.HTTPAddr+"/v1/traces",
				"mcp_http", cfg.HTTPAddr+"/mcp",
			)
			if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&httpAddr, "addr", "", "HTTP listen address (default :9440)")
	cmd.Flags().StringVar(&otlpGRPCAddr, "otlp-grpc", "", "OTLP gRPC receiver address (default :4317, 'off' to disable)")
	cmd.Flags().StringVar(&dbURL, "db", "", "Database URL (sqlite://./tessera.db or postgres://...)")
	cmd.Flags().StringVar(&scanTarget, "scan", "", "Auto-scan and import a local repo path or Git URL on startup (zero teams required)")
	cmd.Flags().BoolVar(&seedDemo, "seed-demo", false, "Seed demo microservice topology & contracts if database is empty")
	return cmd
}

func newScanCmd() *cobra.Command {
	var serverURL, apiKey, formatFlag string
	var doImport, noSynthesize bool

	cmd := &cobra.Command{
		Use:   "scan <path-or-git-url>",
		Short: "Zero-config repo scan: discover services, exposed routes, databases, queues, env vars, and owners",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := "."
			if len(args) == 1 {
				target = args[0]
			}
			synth := !noSynthesize

			var resp *domain.ScanResponse
			if doImport {
				payload := map[string]any{
					"path":                 target,
					"auto_import":          true,
					"synthesize_contracts": synth,
				}
				var out domain.ScanResponse
				if err := postServerJSON(serverURL, apiKey, "/api/v1/discover/scan", payload, &out); err != nil {
					return err
				}
				resp = &out
			} else {
				isLocal, cleaned, err := discovery.ValidateGitSource(target)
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
					out, err := syncer.ScanAndImport(context.Background(), cleaned, "", false, synth)
					if err != nil {
						return err
					}
					resp = out
				}
			}

			if formatFlag == "json" {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			printScanSummary(resp)
			return nil
		},
	}
	cmd.Flags().BoolVar(&doImport, "import", false, "Import discovered topology into a running Tessera server")
	cmd.Flags().BoolVar(&noSynthesize, "no-synthesize", false, "Disable synthesizing draft OpenAPI specs from source routes")
	cmd.Flags().StringVar(&serverURL, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL (used with --import)")
	cmd.Flags().StringVar(&apiKey, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key")
	cmd.Flags().StringVarP(&formatFlag, "format", "f", "table", "Output format (table|json)")
	return cmd
}

func newDiscoverCmd() *cobra.Command {
	discoverCmd := &cobra.Command{
		Use:   "discover",
		Short: "Discover live topology from running Docker containers or Kubernetes clusters",
	}

	// tessera discover docker
	var dockerServer, dockerKey, dockerFmt string
	var dockerImport bool
	dockerCmd := &cobra.Command{
		Use:   "docker",
		Short: "Inspect running Docker containers to map services, databases, queues, and dependencies",
		RunE: func(cmd *cobra.Command, args []string) error {
			var resp *domain.InfraDiscoveryResponse
			if dockerImport {
				var out domain.InfraDiscoveryResponse
				if err := postServerJSON(dockerServer, dockerKey, "/api/v1/discover/docker", map[string]any{"auto_import": true}, &out); err != nil {
					return err
				}
				resp = &out
			} else {
				out, err := discovery.DiscoverDocker(context.Background(), nil, false)
				if err != nil {
					return err
				}
				resp = out
			}
			if dockerFmt == "json" {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			printInfraSummary(resp)
			return nil
		},
	}
	dockerCmd.Flags().BoolVar(&dockerImport, "import", false, "Import discovered containers into a running Tessera server")
	dockerCmd.Flags().StringVar(&dockerServer, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	dockerCmd.Flags().StringVar(&dockerKey, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key")
	dockerCmd.Flags().StringVarP(&dockerFmt, "format", "f", "table", "Output format (table|json)")

	// tessera discover k8s
	var k8sServer, k8sKey, k8sFmt, k8sNS, k8sCtx string
	var k8sImport bool
	k8sCmd := &cobra.Command{
		Use:   "k8s",
		Short: "Inspect a live Kubernetes cluster via kubectl to map workloads, datastores, and service edges",
		RunE: func(cmd *cobra.Command, args []string) error {
			var resp *domain.InfraDiscoveryResponse
			if k8sImport {
				var out domain.InfraDiscoveryResponse
				payload := map[string]any{
					"namespace":   k8sNS,
					"context":     k8sCtx,
					"auto_import": true,
				}
				if err := postServerJSON(k8sServer, k8sKey, "/api/v1/discover/k8s", payload, &out); err != nil {
					return err
				}
				resp = &out
			} else {
				out, err := discovery.DiscoverKubernetes(context.Background(), nil, k8sCtx, k8sNS, false)
				if err != nil {
					return err
				}
				resp = out
			}
			if k8sFmt == "json" {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			printInfraSummary(resp)
			return nil
		},
	}
	k8sCmd.Flags().StringVarP(&k8sNS, "namespace", "n", "", "Kubernetes namespace (defaults to all non-system namespaces)")
	k8sCmd.Flags().StringVar(&k8sCtx, "context", "", "kubectl context override")
	k8sCmd.Flags().BoolVar(&k8sImport, "import", false, "Import discovered workloads into a running Tessera server")
	k8sCmd.Flags().StringVar(&k8sServer, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	k8sCmd.Flags().StringVar(&k8sKey, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key")
	k8sCmd.Flags().StringVarP(&k8sFmt, "format", "f", "table", "Output format (table|json)")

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
			eng, err := newEngineRegistry().Get(proto)
			if err != nil {
				return err
			}
			res, err := eng.Diff(string(oldBytes), string(newBytes), mode)
			if err != nil {
				return err
			}
			if formatFlag == "json" {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(res)
			} else {
				fmt.Printf("Protocol: %s | Mode: %s | Change: %s\n", res.Protocol, mode, strings.ToUpper(string(res.ChangeType)))
				fmt.Printf("Summary:  %s\n\n", res.Summary)
				tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "SEVERITY\tCODE\tPATH\tMESSAGE")
				for _, ch := range res.Changes {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", strings.ToUpper(string(ch.Severity)), ch.Code, ch.Path, ch.Message)
				}
				_ = tw.Flush()
			}
			if res.IsBreaking {
				os.Exit(1)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&protoFlag, "protocol", "p", "", "Protocol override (openapi|grpc|graphql)")
	cmd.Flags().StringVarP(&modeFlag, "mode", "m", "backward", "Compatibility mode (backward|forward|full|none)")
	cmd.Flags().StringVarP(&formatFlag, "format", "f", "table", "Output format (table|json)")
	return cmd
}

func newCheckCmd() *cobra.Command {
	var serverURL, apiKey, serviceRef, manifestPath, specFile, ifaceName, protoFlag, formatFlag string

	cmd := &cobra.Command{
		Use:   "check",
		Short: "CI/PR gate: diff proposed specs against active contracts and live consumer topology",
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, subs, err := loadSubmissions(manifestPath, serviceRef, specFile, ifaceName, protoFlag)
			if err != nil {
				return err
			}
			payload := coordinator.PublishInput{Interfaces: subs}
			var res coordinator.CheckResult
			if err := postServerJSON(serverURL, apiKey, "/api/v1/services/"+svc+"/check", payload, &res); err != nil {
				return err
			}
			switch formatFlag {
			case "json":
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(res)
			case "markdown":
				printCheckMarkdown(res)
			default:
				printCheckTable(res)
			}
			if !res.SafeToShip {
				os.Exit(1)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&serverURL, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	cmd.Flags().StringVar(&apiKey, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key")
	cmd.Flags().StringVarP(&serviceRef, "service", "s", "", "Service name or ID (overrides tessera.yaml)")
	cmd.Flags().StringVar(&manifestPath, "manifest", "tessera.yaml", "Path to tessera.yaml manifest")
	cmd.Flags().StringVar(&specFile, "spec", "", "Single spec file to check (when not using tessera.yaml)")
	cmd.Flags().StringVar(&ifaceName, "interface", "", "Interface name for --spec")
	cmd.Flags().StringVarP(&protoFlag, "protocol", "p", "", "Protocol override for --spec (openapi|grpc|graphql)")
	cmd.Flags().StringVarP(&formatFlag, "format", "f", "table", "Output format (table|markdown|json)")
	return cmd
}

func newPublishCmd() *cobra.Command {
	var serverURL, apiKey, serviceRef, manifestPath, specFile, ifaceName, protoFlag, title, sourceRef, actor string
	var force bool
	var forceReason string

	cmd := &cobra.Command{
		Use:   "publish",
		Short: "Publish service contracts (auto-publishes compatible changes or opens an atomic ChangeSet)",
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, subs, err := loadSubmissions(manifestPath, serviceRef, specFile, ifaceName, protoFlag)
			if err != nil {
				return err
			}
			payload := coordinator.PublishInput{
				Title:       title,
				SourceRef:   sourceRef,
				Actor:       actor,
				Force:       force,
				ForceReason: forceReason,
				Interfaces:  subs,
			}
			var res coordinator.PublishResult
			if err := postServerJSON(serverURL, apiKey, "/api/v1/services/"+svc+"/publish", payload, &res); err != nil {
				return err
			}
			fmt.Printf("Action:  %s\nSummary: %s\n", res.Action, res.Summary)
			if res.ChangeSet != nil {
				fmt.Printf("ChangeSet ID: %s (awaiting %d consumer service(s))\n", res.ChangeSet.ID, len(res.ChangeSet.AffectedServices))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&serverURL, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	cmd.Flags().StringVar(&apiKey, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key")
	cmd.Flags().StringVarP(&serviceRef, "service", "s", "", "Service name or ID")
	cmd.Flags().StringVar(&manifestPath, "manifest", "tessera.yaml", "Path to tessera.yaml manifest")
	cmd.Flags().StringVar(&specFile, "spec", "", "Single spec file to publish")
	cmd.Flags().StringVar(&ifaceName, "interface", "", "Interface name for --spec")
	cmd.Flags().StringVarP(&protoFlag, "protocol", "p", "", "Protocol override for --spec")
	cmd.Flags().StringVar(&title, "title", "", "ChangeSet title if breaking")
	cmd.Flags().StringVar(&sourceRef, "ref", "", "PR URL or commit SHA")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor name")
	cmd.Flags().BoolVar(&force, "force", false, "Force publish breaking changes (audit-logged)")
	cmd.Flags().StringVar(&forceReason, "force-reason", "", "Reason for force publish")
	return cmd
}

func newMapCmd() *cobra.Command {
	var serverURL, apiKey, localDir string
	cmd := &cobra.Command{
		Use:   "map",
		Short: "Inspect live service topology from Tessera or scan a local repo for specs",
		RunE: func(cmd *cobra.Command, args []string) error {
			if localDir != "" {
				scan, err := discovery.ScanDirectory(localDir)
				if err != nil {
					return err
				}
				fmt.Printf("Scanned %s: %d manifest(s), %d spec file(s), %d CODEOWNERS rule(s)\n\n",
					scan.RootDir, len(scan.Manifests), len(scan.Specs), len(scan.CodeOwners))
				tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "PROTOCOL\tNAME\tPATH")
				for _, sp := range scan.Specs {
					fmt.Fprintf(tw, "%s\t%s\t%s\n", sp.Protocol, sp.Name, sp.RelPath)
				}
				_ = tw.Flush()
				return nil
			}
			var g topology.ServiceGraph
			if err := getServerJSON(serverURL, apiKey, "/api/v1/topology", &g); err != nil {
				return err
			}
			fmt.Printf("Services: %d | Dependency Edges: %d\n\n", len(g.Nodes), len(g.Edges))
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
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
	cmd.Flags().StringVar(&apiKey, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key")
	cmd.Flags().StringVar(&localDir, "local", "", "Scan a local directory instead of querying server")
	return cmd
}

func newMCPCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run Tessera MCP server over stdio for AI coding agents",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.LoadFromEnv()
			if dbURL != "" {
				cfg.DatabaseURL = dbURL
			}
			ctx := context.Background()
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

func loadSubmissions(manifestPath, serviceRef, specFile, ifaceName, protoFlag string) (string, []coordinator.InterfaceSubmission, error) {
	if specFile != "" {
		if serviceRef == "" {
			return "", nil, fmt.Errorf("--service is required when using --spec")
		}
		raw, err := os.ReadFile(specFile)
		if err != nil {
			return "", nil, err
		}
		proto := domain.Protocol(protoFlag)
		if proto == "" {
			p, ok := engine.DetectProtocol(specFile, string(raw))
			if !ok {
				return "", nil, fmt.Errorf("could not detect protocol for %s; pass --protocol", specFile)
			}
			proto = p
		}
		if ifaceName == "" {
			ifaceName = strings.TrimSuffix(filepath.Base(specFile), filepath.Ext(specFile))
		}
		return serviceRef, []coordinator.InterfaceSubmission{{
			InterfaceName: ifaceName,
			Protocol:      proto,
			RawSpec:       string(raw),
		}}, nil
	}

	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", nil, fmt.Errorf("read %s (or pass --service and --spec): %w", manifestPath, err)
	}
	var m discovery.Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return "", nil, fmt.Errorf("parse %s: %w", manifestPath, err)
	}
	svc := serviceRef
	if svc == "" {
		svc = m.Service
	}
	if svc == "" {
		return "", nil, fmt.Errorf("service name missing in %s", manifestPath)
	}
	baseDir := filepath.Dir(manifestPath)
	subs := make([]coordinator.InterfaceSubmission, 0, len(m.Interfaces))
	for _, inf := range m.Interfaces {
		specPath := inf.Spec
		if !filepath.IsAbs(specPath) {
			specPath = filepath.Join(baseDir, specPath)
		}
		raw, err := os.ReadFile(specPath)
		if err != nil {
			return "", nil, fmt.Errorf("read spec %s: %w", specPath, err)
		}
		proto := inf.Protocol
		if proto == "" {
			p, ok := engine.DetectProtocol(specPath, string(raw))
			if !ok {
				return "", nil, fmt.Errorf("cannot detect protocol for %s", specPath)
			}
			proto = p
		}
		subs = append(subs, coordinator.InterfaceSubmission{
			InterfaceName:     inf.Name,
			Protocol:          proto,
			RawSpec:           string(raw),
			CompatibilityMode: inf.CompatibilityMode,
			Guarantees:        inf.Guarantees,
		})
	}
	return svc, subs, nil
}

func postServerJSON(baseURL, apiKey, path string, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("server returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.Unmarshal(raw, out)
}

func getServerJSON(baseURL, apiKey, path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(baseURL, "/")+path, nil)
	if err != nil {
		return err
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("server returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.Unmarshal(raw, out)
}

func printCheckTable(res coordinator.CheckResult) {
	status := "PASS"
	if !res.SafeToShip {
		status = "BLOCKED"
	}
	fmt.Printf("[%s] %s — %s\n\n", status, res.ServiceName, res.Summary)
	for _, ch := range res.Changes {
		fmt.Printf("Interface: %s (%s) %s -> %s\n", ch.InterfaceName, ch.Protocol, ch.CurrentVersion, ch.ProposedVersion)
		for _, d := range ch.Diff.Changes {
			fmt.Printf("  [%s] %s: %s\n", strings.ToUpper(string(d.Severity)), d.Code, d.Message)
		}
	}
	if len(res.AffectedServices) > 0 {
		fmt.Println("\nImpacted Downstream Services:")
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVICE\tTEAM\tOBSERVED CALLS\tOPERATIONS")
		for _, a := range res.AffectedServices {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", a.ServiceName, a.OwnerTeamName, a.ObservedCalls, strings.Join(a.AffectedOperations, ", "))
		}
		_ = tw.Flush()
	}
}

func printCheckMarkdown(res coordinator.CheckResult) {
	icon := "✅"
	if !res.SafeToShip {
		icon = "🚨"
	}
	fmt.Printf("## %s Tessera Contract Check: `%s`\n\n%s\n\n", icon, res.ServiceName, res.Summary)
	for _, ch := range res.Changes {
		fmt.Printf("### `%s` (%s) `%s` → `%s`\n", ch.InterfaceName, ch.Protocol, ch.CurrentVersion, ch.ProposedVersion)
		for _, d := range ch.Diff.Changes {
			fmt.Printf("- **%s** `%s`: %s\n", strings.ToUpper(string(d.Severity)), d.Code, d.Message)
		}
		fmt.Println()
	}
	if len(res.AffectedServices) > 0 {
		fmt.Println("### Impacted Downstream Services")
		fmt.Println("| Service | Team | Live Calls | Operations |")
		fmt.Println("|---|---|---|---|")
		for _, a := range res.AffectedServices {
			fmt.Printf("| `%s` | %s | %d | `%s` |\n", a.ServiceName, a.OwnerTeamName, a.ObservedCalls, strings.Join(a.AffectedOperations, ", "))
		}
	}
}

func printScanSummary(resp *domain.ScanResponse) {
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

	fmt.Printf("Tessera Scan: %s\n", resp.Path)
	fmt.Printf("Found %d service(s), %d database(s), %d queue(s), %d external API(s), %d spec(s), %d edge(s)\n",
		len(appSvcs), len(dbs), len(queues), len(externals), len(resp.Specs), len(resp.Dependencies))
	if resp.Imported && resp.Report != nil {
		fmt.Printf("Imported into server: %d node(s), %d contract(s) published, %d edge(s)\n",
			len(resp.Report.ServicesDiscovered), resp.Report.ContractsPublished, resp.Report.DependenciesInferred)
	}
	fmt.Println()

	for _, s := range appSvcs {
		lang := s.Language
		if lang == "" {
			lang = "unknown"
		}
		fmt.Printf("● %s  [%s · %s]", s.Name, lang, s.Source)
		if s.RootPath != "" {
			fmt.Printf("  (%s)", s.RootPath)
		}
		fmt.Println()
		if s.RuntimeNeeds != nil && len(s.RuntimeNeeds.InferredOwners) > 0 {
			fmt.Printf("    Owners:    %s\n", strings.Join(s.RuntimeNeeds.InferredOwners, ", "))
		}
		if s.RuntimeNeeds != nil && len(s.RuntimeNeeds.ExposedRoutes) > 0 {
			routes := s.RuntimeNeeds.ExposedRoutes
			suffix := ""
			if len(routes) > 6 {
				suffix = fmt.Sprintf(" (+%d more)", len(routes)-6)
				routes = routes[:6]
			}
			fmt.Printf("    Exposes:   %s%s\n", strings.Join(routes, ", "), suffix)
		}
		if len(s.Dependencies) > 0 {
			fmt.Printf("    Talks To:  %s\n", strings.Join(s.Dependencies, ", "))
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
				fmt.Printf("    Needs:     %s\n", strings.Join(needParts, " | "))
			}
			if len(s.RuntimeNeeds.EnvVars) > 0 {
				envs := s.RuntimeNeeds.EnvVars
				suffix := ""
				if len(envs) > 8 {
					suffix = fmt.Sprintf(" (+%d more)", len(envs)-8)
					envs = envs[:8]
				}
				fmt.Printf("    Env Vars:  %s%s\n", strings.Join(envs, ", "), suffix)
			}
		}
		fmt.Println()
	}

	if len(dbs)+len(queues)+len(externals) > 0 {
		fmt.Println("Infrastructure & External Nodes:")
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KIND\tNAME\tSOURCE")
		for _, n := range append(append(dbs, queues...), externals...) {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", n.Kind, n.Name, n.Source)
		}
		_ = tw.Flush()
		fmt.Println()
	}

	if len(resp.Specs) > 0 {
		fmt.Println("Contracts / Specs:")
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVICE\tINTERFACE\tPROTOCOL\tPATH")
		for _, sp := range resp.Specs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", sp.ServiceName, sp.InterfaceName, sp.Protocol, sp.RelPath)
		}
		_ = tw.Flush()
	}
}

func printInfraSummary(resp *domain.InfraDiscoveryResponse) {
	fmt.Printf("Tessera Live Discovery (%s): %d node(s), %d edge(s)\n", resp.Source, len(resp.Nodes), len(resp.Edges))
	if resp.Imported && resp.Report != nil {
		fmt.Printf("Imported into server: %d node(s), %d edge(s)\n", len(resp.Report.ServicesDiscovered), resp.Report.DependenciesInferred)
	}
	for _, w := range resp.Warnings {
		fmt.Printf("Warning: %s\n", w)
	}
	fmt.Println()
	if len(resp.Nodes) > 0 {
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KIND\tNAME\tIMAGE\tNAMESPACE\tOWNERS")
		for _, n := range resp.Nodes {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", n.Kind, n.Name, n.Image, n.Namespace, strings.Join(n.InferredOwners, ", "))
		}
		_ = tw.Flush()
		fmt.Println()
	}
	if len(resp.Edges) > 0 {
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CONSUMER\tPRODUCER\tSOURCE\tEVIDENCE")
		for _, e := range resp.Edges {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.Consumer, e.Producer, e.Source, e.Evidence)
		}
		_ = tw.Flush()
	}
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
