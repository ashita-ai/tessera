package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	_ "google.golang.org/grpc/encoding/gzip" // Accept compressed OTLP exports.

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/notify"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
	"github.com/ashita-ai/tessera/internal/topology"
)

func newDemoCmd() *cobra.Command {
	var addr string
	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Explore a sample breaking change locally with an in-memory database",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := demoConfig(addr)
			if err != nil {
				return err
			}
			return runServer(cmd, cfg, serverStart{localDemo: true})
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:9440", "Loopback HTTP address (use 127.0.0.1:0 for a free port)")
	return cmd
}

// A fresh demo has no API keys. Keep it independent of deployment settings
// and bind a literal loopback address, even for the localhost shorthand.
func demoConfig(addr string) (config.Config, error) {
	host, port, err := net.SplitHostPort(addr)
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	p, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || !ip.IsLoopback() || portErr != nil {
		return config.Config{}, errors.New("demo requires a loopback address and numeric port, e.g. --addr 127.0.0.1:9440")
	}
	return config.Config{
		HTTPAddr:     net.JoinHostPort(ip.String(), strconv.Itoa(int(p))),
		OTLPGRPCAddr: "off",
		DatabaseURL:  "sqlite://:memory:",
		AuthDisabled: true,
		Environment:  "development",
		ZombieWindow: 30 * 24 * time.Hour,
	}, nil
}

// The CLI defaults to localhost even when the printed demo URL uses an IP.
// Allow both hosts on the actual bound port, keeping browser origins separate.
func localDemoHandler(addr string, next http.Handler) http.Handler {
	_, port, _ := net.SplitHostPort(addr)
	alias := net.JoinHostPort("localhost", port)
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if port == "80" && !strings.HasSuffix(host, ":80") {
			host += ":80"
		}
		origin := r.Header.Get("Origin")
		if (host != addr && host != alias) || (origin != "" && origin != "http://"+strings.TrimSuffix(host, ":80")) {
			http.Error(w, "Open the local address printed by tessera demo", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func newServeCmd() *cobra.Command {
	var httpAddr, otlpGRPCAddr, dbURL, workspaceFile string
	var scanTargets []string
	var seedDemo bool

	cmd := &cobra.Command{
		Use:   "serve",
		Args:  cobra.NoArgs,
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

			start, err := resolveServeStart(cmd, scanTargets, workspaceFile, seedDemo)
			if err != nil {
				return err
			}
			return runServer(cmd, cfg, start)
		},
	}
	cmd.Flags().StringVar(&httpAddr, "addr", "", "HTTP listen address (default :9440)")
	cmd.Flags().StringVar(&otlpGRPCAddr, "otlp-grpc", "", "OTLP gRPC receiver address (default :4317, 'off' to disable)")
	cmd.Flags().StringVar(&dbURL, "db", "", "Database URL (sqlite://./tessera.db or postgres://...)")
	cmd.Flags().StringSliceVar(&scanTargets, "scan", nil, "Auto-scan and import one or more local repo paths or Git URLs on startup (repeatable or comma-separated; or set TESSERA_SCAN)")
	cmd.Flags().StringVar(&workspaceFile, "workspace", "", "Path to a tessera-workspace.yaml file to scan and import on startup (or set TESSERA_WORKSPACE)")
	cmd.Flags().BoolVar(&seedDemo, "seed-demo", false, "Seed demo microservice topology & contracts if database is empty (or set TESSERA_SEED_DEMO=true)")
	cmd.MarkFlagsMutuallyExclusive("seed-demo", "scan", "workspace")
	return cmd
}

func parseScanTargets(raw []string) []string {
	var out []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func resolveServeStart(cmd *cobra.Command, scanTargets []string, workspaceFile string, seedDemo bool) (serverStart, error) {
	if !cmd.Flags().Changed("scan") {
		scanTargets = parseScanTargets([]string{os.Getenv("TESSERA_SCAN")})
	} else {
		scanTargets = parseScanTargets(scanTargets)
	}
	if !cmd.Flags().Changed("workspace") {
		workspaceFile = strings.TrimSpace(os.Getenv("TESSERA_WORKSPACE"))
	} else {
		workspaceFile = strings.TrimSpace(workspaceFile)
	}
	if !cmd.Flags().Changed("seed-demo") {
		if raw := strings.TrimSpace(os.Getenv("TESSERA_SEED_DEMO")); raw != "" {
			parsed, err := strconv.ParseBool(raw)
			if err != nil {
				return serverStart{}, fmt.Errorf("invalid TESSERA_SEED_DEMO value %q: expected a boolean (e.g. true or false)", raw)
			}
			seedDemo = parsed
		}
	}

	var active []string
	if len(scanTargets) > 0 {
		active = append(active, "--scan/TESSERA_SCAN")
	}
	if workspaceFile != "" || cmd.Flags().Changed("workspace") {
		active = append(active, "--workspace/TESSERA_WORKSPACE")
	}
	if seedDemo {
		active = append(active, "--seed-demo/TESSERA_SEED_DEMO")
	}
	if len(active) > 1 {
		return serverStart{}, fmt.Errorf("startup import options are mutually exclusive (%s); choose at most one", strings.Join(active, ", "))
	}

	start := serverStart{
		scanTargets: scanTargets,
		seedDemo:    seedDemo,
	}
	if workspaceFile != "" || cmd.Flags().Changed("workspace") {
		_, wsInputs, err := discovery.LoadWorkspaceConfig(workspaceFile)
		if err != nil {
			return serverStart{}, err
		}
		start.workspace = wsInputs
	}
	return start, nil
}

type serverStart struct {
	workspace   []discovery.WorkspaceInput
	scanTargets []string
	seedDemo    bool
	localDemo   bool
	manifests   *domain.InfraDiscoveryResponse
}

func runServer(cmd *cobra.Command, cfg config.Config, start serverStart) error {
	primaryScan := ""
	if len(start.scanTargets) > 0 {
		primaryScan = start.scanTargets[0]
	}
	level := slog.LevelInfo
	if cfg.Explore != nil {
		level = slog.LevelWarn
	}
	logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return err
	}
	defer listener.Close()
	st, err := sqlstore.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	reg := newEngineRegistry()
	disp := notify.NewDispatcher(st, cfg.WebhookSecret, cfg.WebhookAllowedDomains, cfg.AllowPrivateWebhooks)
	disp.SetLogger(logger)
	if strings.EqualFold(cfg.Environment, "production") && cfg.AuthDisabled && cfg.Explore == nil && !start.localDemo {
		logger.Warn("AUTH_DISABLED=true in production environment; configure API keys and set AUTH_DISABLED=false before exposing this server")
	}
	coord := coordinator.New(st, reg, disp, cfg.AllowZeroTrafficAutoPass)
	otlpRx := topology.NewOTLPReceiver(st)
	mcpSrv := mcp.NewServer(st, coord, cfg.ZombieWindow)
	syncer := discovery.NewGitSyncer(st, coord, "", logger)

	var initialScan []byte
	var workspace *discovery.Workspace
	if len(start.scanTargets) > 0 || len(start.workspace) > 0 {
		var scanResp *domain.ScanResponse
		if len(start.workspace) > 0 {
			ws, openErr := discovery.OpenWorkspaceInputs(start.workspace)
			if openErr != nil {
				return fmt.Errorf("startup scan failed: %w", openErr)
			}
			scanResp, err = syncer.ExploreWorkspace(ctx, ws)
			if cfg.Explore == nil || err != nil {
				ws.Close()
			} else {
				workspace = ws
				defer workspace.Close()
			}
			if err != nil {
				return fmt.Errorf("startup scan failed: %w", err)
			}
			if scanResp.Report != nil {
				for _, problem := range scanResp.Report.Errors {
					logger.Warn("startup import incomplete", "error", problem)
				}
			}
			logger.Info("startup scan imported",
				"target", scanResp.Path,
				"nodes", len(scanResp.Services),
				"specs", len(scanResp.Specs),
				"edges", len(scanResp.Dependencies),
			)
		} else if info := cfg.Explore; info != nil && info.ReviewHead != "" {
			err = localreview.DiscoverySnapshot(ctx, primaryScan, info.ReviewHead, func(tree fs.FS) error {
				var scanErr error
				scanResp, scanErr = syncer.ExploreRevision(ctx, primaryScan, info.ReviewHead, tree)
				return scanErr
			})
			if err != nil {
				return fmt.Errorf("startup scan failed: %w", err)
			}
			if scanResp.Report != nil {
				for _, problem := range scanResp.Report.Errors {
					logger.Warn("startup import incomplete", "error", problem)
				}
			}
			logger.Info("startup scan imported",
				"target", scanResp.Path,
				"nodes", len(scanResp.Services),
				"specs", len(scanResp.Specs),
				"edges", len(scanResp.Dependencies),
			)
		} else {
			for _, target := range start.scanTargets {
				logger.Info("scanning repository for zero-config topology discovery", "target", target)
				resp, scanErr := syncer.ScanAndImport(ctx, localScanTarget(target), "", true, true)
				if scanErr != nil {
					return fmt.Errorf("startup scan failed for %q: %w", target, scanErr)
				}
				if resp.Report != nil {
					for _, problem := range resp.Report.Errors {
						logger.Warn("startup import incomplete", "target", target, "error", problem)
					}
				}
				logger.Info("startup scan imported",
					"target", resp.Path,
					"nodes", len(resp.Services),
					"specs", len(resp.Specs),
					"edges", len(resp.Dependencies),
				)
				scanResp = resp
			}
			if len(start.scanTargets) > 1 {
				relinkRep, relinkErr := discovery.RelinkStore(ctx, st)
				if relinkErr != nil {
					return fmt.Errorf("startup cross-repo relink failed: %w", relinkErr)
				}
				logger.Info("startup cross-repo relink complete",
					"origins", relinkRep.OriginsProcessed,
					"edges_linked", relinkRep.CrossRepoEdgesLinked,
					"services_indexed", relinkRep.ServicesIndexed,
				)
			}
		}
		if info := cfg.Explore; info != nil && scanResp != nil {
			warnExploreImport(info, scanResp.Report)
			info.RouteMatchCount = len(scanResp.RouteMatches)
			if err := linkExploreOperations(ctx, st, scanResp); err != nil {
				return fmt.Errorf("load local API map: %w", err)
			}
			initialScan, err = exploreSnapshot(info.Name, scanResp)
			if err != nil {
				return fmt.Errorf("encode local scan: %w", err)
			}
			describeExploreCoverage(info, scanResp.ImplementationFindings)
		}
	}

	if start.manifests != nil {
		report, err := discovery.ImportInfrastructure(ctx, st, start.manifests)
		if err != nil {
			return err
		}
		for _, problem := range report.Errors {
			logger.Warn("incomplete manifest import", "error", problem)
		}
		if info := cfg.Explore; info != nil {
			info.Warnings = append(info.Warnings, start.manifests.Warnings...)
			warnExploreImport(info, report)
		}
	}

	if start.seedDemo || start.localDemo {
		if err := SeedDemo(ctx, st, coord); err != nil {
			return fmt.Errorf("seed demo: %w", err)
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
			grpcSrv = grpc.NewServer(grpc.MaxRecvMsgSize(16 << 20))
			coltracepb.RegisterTraceServiceServer(grpcSrv, otlpRx)
			go func() {
				logger.Info("OTLP gRPC receiver listening", "addr", cfg.OTLPGRPCAddr)
				if err := grpcSrv.Serve(lis); err != nil {
					logger.Error("OTLP gRPC server stopped", "err", err)
				}
			}()
		}
	}

	if info := cfg.Explore; info != nil {
		stats, err := st.Stats(ctx)
		if err != nil {
			return fmt.Errorf("summarize local map: %w", err)
		}
		info.Services = stats.Services
		info.Contracts = stats.ActiveContracts
		info.Dependencies = stats.Dependencies
	}
	addr := listener.Addr().String()
	if cfg.Explore != nil || start.localDemo {
		cfg.CORSAllowedOrigins = []string{"http://" + strings.TrimSuffix(addr, ":80")}
	}
	if cfg.Explore != nil {
		cfg.Explore.SessionID = rand.Text()
	}
	apiSrv := api.NewServer(cfg, st, reg, coord, otlpRx, mcpSrv, syncer, logger)
	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           apiSrv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	var waiting previewConnections
	if cfg.Explore != nil || start.localDemo {
		httpSrv.ConnState = waiting.track
	}
	if cfg.Explore != nil {
		var review http.Handler
		if workspace != nil || primaryScan != "" {
			project := localreview.NewExploreProject(primaryScan, cfg.Explore.ReviewBase, cfg.Explore.ReviewHead, workspace)
			review = project.SessionHandler(cfg.Explore.SessionID)
		}
		httpSrv.Handler = localExploreHandler(addr, apiSrv, initialScan, review)
	} else if start.localDemo {
		httpSrv.Handler = localDemoHandler(addr, apiSrv)
	}
	if host, port, err := net.SplitHostPort(addr); err == nil && net.ParseIP(host).IsUnspecified() {
		addr = net.JoinHostPort("localhost", port)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Open http://%s/ to explore the service map.\n", addr)
	if cfg.Explore != nil {
		printExplore(cmd, addr, cfg.Explore)
	}
	if start.localDemo {
		fmt.Fprintf(cmd.OutOrStdout(), "Review the pending orders-api change at http://%s/changesets and check which consumer uses currency.\n", addr)
		fmt.Fprintf(cmd.OutOrStdout(), "To review in another terminal, run tessera changeset list --server http://%s\n", addr)
	}
	logger.Info("Tessera v2 listening",
		"http", addr,
		"db_dialect", st.Dialect(),
		"otlp_http", addr+"/v1/traces",
		"mcp_http", addr+"/mcp",
	)
	// Drain in-flight requests before closing the store.
	served := make(chan error, 1)
	go func() { served <- httpSrv.Serve(listener) }()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// Finish incomplete peer hints even when the exporter goes quiet.
			flushCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := otlpRx.FlushPeerHints(flushCtx, false)
			done()
			if err != nil {
				logger.Warn("could not record pending OTLP calls", "error", err)
			}
		case err := <-served:
			if grpcSrv != nil {
				grpcSrv.Stop()
			}
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-ctx.Done():
			if grpcSrv != nil {
				stop := time.AfterFunc(5*time.Second, grpcSrv.Stop)
				grpcSrv.GracefulStop()
				stop.Stop()
			}
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if httpSrv.ConnState != nil {
				waiting.stop()
			}
			shutdownErr := httpSrv.Shutdown(shutCtx)
			poller.Stop()
			return errors.Join(shutdownErr, otlpRx.FlushPeerHints(shutCtx, true), disp.Close(shutCtx))
		}
	}
}
