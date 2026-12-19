package discovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/store"
)

const stubServiceMetadataKey = "tessera.stub"

func isStubService(svc *domain.Service) bool {
	if svc == nil || svc.Metadata == nil {
		return false
	}
	v, ok := svc.Metadata[stubServiceMetadataKey].(bool)
	return ok && v
}

var sourceSite = regexp.MustCompile(`(?i)^[\p{L}\p{N}_.+ ()\[\]/-]+\.(?:go|tsx?|jsx?|[mc]js|py|java):[1-9][0-9]*$`)

// A service-level lookup can identify a source line without proving a
// specific operation. Never copy URLs, environment values or arbitrary
// infrastructure evidence into a dependency's persistent call site.
func dependencySite(dep domain.InferredDepInfo) string {
	switch dep.Source {
	case "code:http", "code:grpc", "code:env", "code:database", "code:queue":
		if len(dep.Evidence) <= 4096 && fs.ValidPath(dep.Evidence) && sourceSite.MatchString(dep.Evidence) {
			return dep.Evidence
		}
	}
	return ""
}

// GitSyncer clones/pulls Git repositories or scans local directories, runs full
// auto-detection, and imports services, contracts, and static dependencies into Tessera.
type GitSyncer struct {
	store       store.Store
	coord       *coordinator.Coordinator
	cacheDir    string
	syncTimeout time.Duration
	logger      *slog.Logger

	// Bounded lock striping avoids retaining every scanned URL.
	repoLocks [256]sync.Mutex
}

// NewGitSyncer constructs a GitSyncer with safe defaults.
func NewGitSyncer(st store.Store, coord *coordinator.Coordinator, cacheDir string, logger *slog.Logger) *GitSyncer {
	if strings.TrimSpace(cacheDir) == "" {
		cacheDir = filepath.Join(os.TempDir(), "tessera-repos")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &GitSyncer{
		store:       st,
		coord:       coord,
		cacheDir:    cacheDir,
		syncTimeout: 60 * time.Second,
		logger:      logger,
	}
}

func (g *GitSyncer) lockRepo(repoID string) func() {
	m := &g.repoLocks[sha256.Sum256([]byte(repoID))[0]]
	m.Lock()
	return m.Unlock
}

// ValidateGitSource validates a git URL or local directory path against command-injection
// flags and directory traversal. It returns isLocal=true when target is a local directory path.
func ValidateGitSource(raw string) (isLocal bool, cleaned string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false, "", domain.InvalidInput("git_url or path is required")
	}
	if strings.HasPrefix(s, "-") {
		return false, "", domain.InvalidInput("git_url must not start with '-'")
	}
	if strings.ContainsAny(s, "\x00\r\n") {
		return false, "", domain.InvalidInput("git_url contains invalid control characters")
	}
	// Reject path traversal segments in any input
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return false, "", domain.InvalidInput("path traversal ('..') is not permitted")
		}
	}

	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "ssh://") ||
		strings.HasPrefix(lower, "git://") ||
		strings.HasPrefix(lower, "file://") ||
		strings.HasPrefix(s, "git@") {
		return false, s, nil
	}

	// Otherwise treat as local filesystem directory path
	abs, absErr := filepath.Abs(s)
	if absErr != nil {
		return false, "", domain.InvalidInput(fmt.Sprintf("invalid local path: %v", absErr))
	}
	return true, abs, nil
}

func validateBranch(branch string) error {
	b := strings.TrimSpace(branch)
	if b == "" {
		return nil
	}
	if strings.HasPrefix(b, "-") || strings.Contains(b, "..") || strings.ContainsAny(b, " \t\r\n\x00~^:?*[\\") {
		return domain.InvalidInput(fmt.Sprintf("invalid branch name %q", branch))
	}
	return nil
}

// SyncRepo clones or pulls a registered repository (or reads it if it points to a local directory),
// runs full auto-detection, publishes contracts, upserts static dependencies, and persists sync status.
func (g *GitSyncer) SyncRepo(ctx context.Context, repoID string) (*domain.SyncReport, error) {
	unlock := g.lockRepo(repoID)
	defer unlock()

	repo, err := g.store.GetRepo(ctx, repoID)
	if err != nil {
		return nil, err
	}

	recordErr := func(syncErr error) (*domain.SyncReport, error) {
		now := time.Now().UTC()
		repo.LastSyncedAt = &now
		repo.LastSyncError = syncErr.Error()
		_ = g.store.UpdateRepo(ctx, repo)
		return nil, syncErr
	}

	if err := validateBranch(repo.DefaultBranch); err != nil {
		return recordErr(err)
	}
	isLocal, target, err := ValidateGitSource(repo.GitURL)
	if err != nil {
		return recordErr(err)
	}

	var workDir, commitSHA string
	if isLocal {
		fi, statErr := os.Stat(target)
		if statErr != nil || !fi.IsDir() {
			return recordErr(domain.InvalidInput(fmt.Sprintf("local repo directory %q does not exist", target)))
		}
		workDir = target
		commitSHA = g.readGitHead(ctx, workDir)
	} else {
		workDir, commitSHA, err = g.checkoutRemote(ctx, repo.ID, target, repo.DefaultBranch)
		if err != nil {
			return recordErr(err)
		}
	}

	detected, err := AutoDetect(workDir, repo.SpecPaths)
	if err != nil {
		return recordErr(fmt.Errorf("auto-detect failed: %w", err))
	}

	report, err := g.importDetected(ctx, detected, repo.OwnerTeamID, repo.GitURL, commitSHA, "repo-sync", "repo:"+repo.ID)
	if err != nil {
		return recordErr(err)
	}
	report.RepoID = repo.ID
	report.RepoName = repo.Name
	report.CommitSHA = commitSHA

	now := time.Now().UTC()
	report.SyncedAt = now

	repo.LastSyncedAt = &now
	repo.LastSyncedCommit = commitSHA
	repo.LastSyncError = strings.Join(report.Errors, "\n")
	repo.LastSyncSummary = report
	if err := g.store.UpdateRepo(ctx, repo); err != nil {
		return report, err
	}

	_ = g.store.AppendAuditEvent(ctx, &domain.AuditEvent{
		EntityType: "repo",
		EntityID:   repo.ID,
		Action:     "repo.synced",
		Actor:      "git-syncer",
		ActorType:  "system",
		Payload: map[string]any{
			"repo_name":             repo.Name,
			"commit_sha":            commitSHA,
			"services_discovered":   len(report.ServicesDiscovered),
			"specs_found":           report.SpecsFound,
			"contracts_published":   report.ContractsPublished,
			"changesets_created":    report.ChangeSetsCreated,
			"dependencies_inferred": report.DependenciesInferred,
			"codeowners_found":      report.CodeOwnersFound,
			"errors":                len(report.Errors),
		},
	})

	return report, nil
}

// ScanAndImportDir scans any local directory path (or remote git URL) and optionally imports
// all discovered services, infrastructure nodes, contracts, and static dependencies into Tessera.
func (g *GitSyncer) ScanAndImportDir(ctx context.Context, dirPath, ownerTeamID string, autoImport bool) (*domain.ScanResponse, error) {
	return g.ScanAndImport(ctx, dirPath, ownerTeamID, autoImport, true)
}

// ScanAndImport scans a local directory OR a remote Git URL (auto-cloning into cacheDir)
// with configurable draft OpenAPI contract synthesis.
func (g *GitSyncer) ScanAndImport(ctx context.Context, targetPathOrURL, ownerTeamID string, autoImport, synthesizeContracts bool) (*domain.ScanResponse, error) {
	isLocal, target, err := ValidateGitSource(targetPathOrURL)
	if err != nil {
		return nil, err
	}

	var workDir, commitSHA, repoURL string
	if isLocal {
		fi, statErr := os.Stat(target)
		if statErr != nil || !fi.IsDir() {
			return nil, domain.InvalidInput(fmt.Sprintf("directory %q not found", target))
		}
		workDir = target
		commitSHA = g.readGitHead(ctx, workDir)
		repoURL = g.detectLocalRepoURL(ctx, workDir)
	} else {
		repoURL = sanitizeRepoURL(target)
		// Serialize checkout and reading the worktree together.
		unlock := g.lockRepo("scan-" + target)
		defer unlock()
		workDir, commitSHA, err = g.checkoutRemote(ctx, "scan", target, "")
		if err != nil {
			return nil, err
		}
	}

	detected, err := AutoDetectWithOptions(workDir, AutoDetectOptions{
		SynthesizeContracts: synthesizeContracts,
	})
	if err != nil {
		return nil, fmt.Errorf("auto-detect failed: %w", err)
	}

	if !autoImport {
		resp := detected.ToScanResponse(false, nil)
		if !isLocal {
			resp.Path = target
		}
		return resp, nil
	}

	// Keep local paths and repository credentials out of the provenance table.
	key := repoURL
	if isLocal {
		key = detected.RootDir
	}
	origin := fmt.Sprintf("scan:%x", sha256.Sum256([]byte(key)))
	report, err := g.importDetected(ctx, detected, ownerTeamID, repoURL, commitSHA, "local-scan", origin)
	if err != nil {
		return nil, err
	}
	report.CommitSHA = commitSHA
	report.SyncedAt = time.Now().UTC()

	resp := detected.ToScanResponse(true, report)
	if !isLocal {
		resp.Path = target
	}
	return resp, nil
}

// ExploreRevision imports a pinned tree without reading the checkout. In
// particular, files removed from the current branch may still be in this map.
func (g *GitSyncer) ExploreRevision(ctx context.Context, root, commit string, tree fs.FS) (*domain.ScanResponse, error) {
	detected, err := AutoDetectFS(root, tree, AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		return nil, err
	}
	origin := fmt.Sprintf("revision:%x", sha256.Sum256([]byte(root+"\x00"+commit)))
	report, err := g.importDetected(ctx, detected, "", "", commit, "local-scan", origin)
	if err != nil {
		return nil, err
	}
	return detected.ToScanResponse(true, report), nil
}

// ExploreWorkspace populates a temporary local map without registering a
// repository or attributing the combined evidence to any one Git revision.
func (g *GitSyncer) ExploreWorkspace(ctx context.Context, workspace *Workspace) (*domain.ScanResponse, error) {
	detected, err := workspace.Scan(ctx, AutoDetectOptions{SynthesizeContracts: true}, nil)
	if err != nil {
		return nil, err
	}
	origin := fmt.Sprintf("workspace:%x", sha256.Sum256([]byte(strings.Join(workspace.inputs, "\x00"))))
	report, err := g.importDetected(ctx, detected, "", "", "", "local-scan", origin)
	if err != nil {
		return nil, err
	}
	return detected.ToScanResponse(true, report), nil
}

func (g *GitSyncer) checkoutRemote(ctx context.Context, repoID, gitURL, branch string) (string, string, error) {
	// A basename is useful for inferring a service name but does not
	// identify a remote. Isolate repositories, including a changed origin
	// on an existing registration, without embedding credentials in paths.
	cacheKey := sha256.Sum256([]byte(repoID + "\x00" + gitURL))
	cacheDir := filepath.Join(g.cacheDir, fmt.Sprintf("%x", cacheKey))
	name, _, _ := strings.Cut(gitURL, "?")
	name = cleanTeamSlug(strings.TrimSuffix(filepath.Base(name), ".git"))
	if name == "" {
		name = "repository"
	}
	if err := os.MkdirAll(cacheDir, 0o750); err != nil {
		return "", "", fmt.Errorf("create repo cache dir: %w", err)
	}
	dest := filepath.Join(cacheDir, name)
	gitDir := filepath.Join(dest, ".git")

	cmdCtx, cancel := context.WithTimeout(ctx, g.syncTimeout)
	defer cancel()

	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		args := []string{"clone", "--depth", "1"}
		if branch != "" {
			args = append(args, "--branch", branch)
		}
		args = append(args, "--", gitURL, dest)
		if out, err := runGit(cmdCtx, "", args...); err != nil {
			return "", "", fmt.Errorf("git clone failed: %w (%s)", err, scrubCredentials(strings.TrimSpace(out)))
		}
	} else if err != nil {
		return "", "", fmt.Errorf("inspect cached repository: %w", err)
	} else {
		fetchArgs := []string{"fetch", "--depth", "1", "origin"}
		if branch != "" {
			fetchArgs = append(fetchArgs, branch)
		}
		if out, err := runGit(cmdCtx, dest, fetchArgs...); err != nil {
			return "", "", fmt.Errorf("git fetch failed: %w (%s)", err, scrubCredentials(strings.TrimSpace(out)))
		}
		if out, err := runGit(cmdCtx, dest, "reset", "--hard", "FETCH_HEAD"); err != nil {
			return "", "", fmt.Errorf("git reset failed: %w (%s)", err, scrubCredentials(strings.TrimSpace(out)))
		}
	}

	commitSHA := g.readGitHead(cmdCtx, dest)
	return dest, commitSHA, nil
}

func (g *GitSyncer) readGitHead(ctx context.Context, dir string) string {
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runGit(cmdCtx, dir, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (g *GitSyncer) detectLocalRepoURL(ctx context.Context, dir string) string {
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if out, err := runGit(cmdCtx, dir, "remote", "get-url", "origin"); err == nil {
		if cleaned := sanitizeRepoURL(out); cleaned != "" {
			return cleaned
		}
	}
	if out, err := runGit(cmdCtx, dir, "rev-parse", "--show-toplevel"); err == nil {
		if base := filepath.Base(strings.TrimSpace(out)); base != "" && base != "." && base != string(filepath.Separator) {
			return "local://" + base
		}
	}
	if base := filepath.Base(filepath.Clean(dir)); base != "" && base != "." && base != string(filepath.Separator) {
		return "local://" + base
	}
	return ""
}

// sanitizeRepoURL normalizes a Git remote URL and strips any embedded credentials.
func sanitizeRepoURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			u.User = nil
			return u.String()
		}
		scheme, rest, _ := strings.Cut(s, "://")
		if at := strings.IndexByte(rest, '@'); at >= 0 {
			rest = rest[at+1:]
		}
		return scheme + "://" + rest
	}
	if at := strings.IndexByte(s, '@'); at >= 0 {
		userPart := s[:at]
		if colon := strings.IndexByte(userPart, ':'); colon >= 0 {
			s = userPart[:colon] + s[at:]
		}
	}
	return s
}

var reEmbeddedURLCreds = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@`)

// scrubCredentials removes embedded userinfo (tokens or passwords) from URLs inside git output.
func scrubCredentials(s string) string {
	return reEmbeddedURLCreds.ReplaceAllString(s, "${1}***@")
}

func runGit(ctx context.Context, workDir string, args ...string) (string, error) {
	fullArgs := append([]string{"-c", "core.hooksPath=/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

func (g *GitSyncer) importDetected(
	ctx context.Context,
	detected *AutoDetectResult,
	defaultTeamID string,
	repoURL string,
	commitSHA string,
	actor, origin string,
) (*domain.SyncReport, error) {
	report := &domain.SyncReport{
		ServicesDiscovered: []string{},
		SpecsFound:         len(detected.Specs),
		CodeOwnersFound:    len(detected.CodeOwners),
		SyncedAt:           time.Now().UTC(),
	}

	// Resolve optional fallback team (never force-create fake teams!)
	fallbackTeamID := g.resolveOptionalTeam(ctx, defaultTeamID)

	// Resolve or create teams ONLY when explicitly declared in tessera.yaml / CODEOWNERS
	teamCache := map[string]string{} // slug -> team ID
	resolveTeamID := func(svcName string, kind domain.NodeKind) string {
		if kind != "" && kind != domain.NodeService {
			return ""
		}
		slug := detected.ServiceTeams[svcName]
		if slug == "" {
			return fallbackTeamID
		}
		if id, ok := teamCache[slug]; ok {
			return id
		}
		if t, err := g.store.GetTeamBySlug(ctx, slug); err == nil {
			teamCache[slug] = t.ID
			return t.ID
		}
		t := &domain.Team{
			Name: humanizeSlug(slug),
			Slug: slug,
		}
		if err := g.store.CreateTeam(ctx, t); err == nil {
			teamCache[slug] = t.ID
			return t.ID
		}
		if t, err := g.store.GetTeamBySlug(ctx, slug); err == nil {
			teamCache[slug] = t.ID
			return t.ID
		}
		return fallbackTeamID
	}

	// Create or fetch/enrich all discovered services and infrastructure nodes
	svcByName := map[string]*domain.Service{}
	for _, ds := range detected.Services {
		env := "production"
		var tier domain.ServiceTier = domain.TierStandard
		otelName := ds.Name
		if meta, ok := detected.ServiceMeta[ds.Name]; ok {
			if meta.Environment != "" {
				env = meta.Environment
			}
			if meta.Tier != "" {
				tier = meta.Tier
			}
			if meta.OTelName != "" {
				otelName = meta.OTelName
			}
		}
		kind := ds.Kind
		if kind == "" {
			kind = domain.NodeService
		}

		existing, err := g.store.GetServiceByName(ctx, ds.Name, env)
		if err == nil {
			updated := false
			if isStubService(existing) && !ds.Stub {
				existing.Kind = kind
				existing.OwnerTeamID = resolveTeamID(ds.Name, kind)
				existing.RepoURL = repoURL
				existing.RepoPath = ds.RootPath
				existing.Tier = tier
				if otelName != "" {
					existing.OTelServiceName = otelName
				}
				if ds.Language != "" {
					existing.Language = ds.Language
				}
				if ds.RuntimeNeeds != nil {
					existing.RuntimeNeeds = ds.RuntimeNeeds
				}
				tags := []string{"auto-discovered", ds.Source}
				if kind != domain.NodeService {
					tags = append(tags, string(kind))
				}
				existing.Tags = tags
				delete(existing.Metadata, stubServiceMetadataKey)
				updated = true
			} else if !ds.Stub {
				if existing.Kind == "" || (existing.Kind == domain.NodeService && kind != domain.NodeService) {
					existing.Kind = kind
					updated = true
				}
				if existing.Language == "" && ds.Language != "" {
					existing.Language = ds.Language
					updated = true
				}
				if existing.RepoURL == "" && repoURL != "" {
					existing.RepoURL = repoURL
					updated = true
				}
				if ds.RuntimeNeeds != nil {
					existing.RuntimeNeeds = ds.RuntimeNeeds
					updated = true
				}
			}
			if updated {
				if err := g.store.UpdateService(ctx, existing); err != nil {
					return nil, fmt.Errorf("update service %s: %w", ds.Name, err)
				}
			}
			svcByName[ds.Name] = existing
			report.ServicesDiscovered = append(report.ServicesDiscovered, existing.Name)
			continue
		}

		var svc *domain.Service
		if ds.Stub {
			svc = &domain.Service{
				Name:            ds.Name,
				DisplayName:     ds.Name,
				Environment:     env,
				OwnerTeamID:     "",
				Kind:            kind,
				RepoURL:         "",
				RepoPath:        "",
				OTelServiceName: otelName,
				Tier:            tier,
				Tags:            []string{"auto-discovered", "stub"},
				Metadata:        map[string]any{stubServiceMetadataKey: true},
			}
		} else {
			tags := []string{"auto-discovered", ds.Source}
			if kind != domain.NodeService {
				tags = append(tags, string(kind))
			}
			svc = &domain.Service{
				Name:            ds.Name,
				DisplayName:     ds.Name,
				Environment:     env,
				OwnerTeamID:     resolveTeamID(ds.Name, kind),
				Kind:            kind,
				Language:        ds.Language,
				RuntimeNeeds:    ds.RuntimeNeeds,
				RepoURL:         repoURL,
				RepoPath:        ds.RootPath,
				OTelServiceName: otelName,
				Tier:            tier,
				Tags:            tags,
			}
		}
		if err := g.store.CreateService(ctx, svc); err != nil {
			// Handle race/existing service
			if again, getErr := g.store.GetServiceByName(ctx, ds.Name, env); getErr == nil {
				svcByName[ds.Name] = again
				report.ServicesDiscovered = append(report.ServicesDiscovered, again.Name)
			} else {
				report.Errors = append(report.Errors, fmt.Sprintf("create service %s: %v", ds.Name, err))
			}
			continue
		}
		svcByName[ds.Name] = svc
		report.ServicesDiscovered = append(report.ServicesDiscovered, svc.Name)
	}
	sort.Strings(report.ServicesDiscovered)

	// Upsert static/declared dependencies BEFORE publishing contracts so breaking changes
	// detected during sync immediately know about static downstream consumers!
	snapshot := store.DiscoverySnapshot{Origin: origin, Bindings: make(map[domain.KubernetesResource]string)}
	for key, name := range detected.serviceBindings {
		svc := svcByName[name]
		if svc == nil {
			return nil, fmt.Errorf("missing service for Kubernetes binding %s/%s", key.Namespace, key.Name)
		}
		snapshot.Bindings[key] = svc.ID
	}
	for _, dep := range detected.Dependencies {
		cSvc := svcByName[dep.Consumer]
		pSvc := svcByName[dep.Producer]
		if cSvc == nil || pSvc == nil || cSvc.ID == pSvc.ID {
			continue
		}
		src := domain.SourceStatic
		conf := 0.85
		if dep.Source == "tessera.yaml" {
			// A manifest describes the complete projection for this operation.
			// Removing used_fields restores conservative all-field matching.
			if dep.UsedFields == nil {
				dep.UsedFields = []string{}
			}
			src = domain.SourceDeclared
			conf = 1.0
		}
		opKey := dep.OperationKey
		if opKey == "" {
			opKey = "*"
		}
		edge := domain.ServiceDependency{
			CallSite:          dependencySite(dep),
			ConsumerServiceID: cSvc.ID,
			ProducerServiceID: pSvc.ID,
			OperationKey:      opKey,
			UsedFields:        dep.UsedFields,
			Source:            src,
			Status:            domain.DepActive,
			Confidence:        conf,
		}
		if src == domain.SourceStatic {
			snapshot.Dependencies = append(snapshot.Dependencies, edge)
		} else if err := g.store.UpsertDependency(ctx, &edge); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("upsert dependency %s->%s: %v", dep.Consumer, dep.Producer, err))
			continue
		}
		report.DependenciesInferred++
	}

	// Protect against cross-repo client OpenAPI snapshots before publishing contracts
	// so unimplemented copies of another service's contract become consumer dependencies
	// rather than duplicate producer contracts.
	specsToPublish, snapshotDeps, err := g.filterCrossRepoClientSnapshots(ctx, detected, svcByName)
	if err != nil {
		return nil, fmt.Errorf("check cross-repo client snapshots: %w", err)
	}
	if len(snapshotDeps) > 0 {
		snapshot.Dependencies = append(snapshot.Dependencies, snapshotDeps...)
		report.DependenciesInferred += len(snapshotDeps)
		detected.Specs = specsToPublish
	}

	// Persist discovered endpoints and outbound call signals for cross-repo relinking.
	for _, ep := range detected.Endpoints {
		svc := svcByName[ep.ServiceName]
		if svc == nil {
			continue
		}
		snapshot.Endpoints = append(snapshot.Endpoints, domain.ServiceEndpoint{
			Origin:    origin,
			ServiceID: svc.ID,
			Host:      ep.Host,
			BasePath:  ep.BasePath,
			Source:    ep.Source,
		})
	}
	for _, call := range detected.OutboundCalls {
		svc := svcByName[call.Consumer]
		if svc == nil {
			continue
		}
		snapshot.OutboundCalls = append(snapshot.OutboundCalls, domain.OutboundCall{
			Origin:            origin,
			ConsumerServiceID: svc.ID,
			Protocol:          call.Protocol,
			OperationKey:      call.OperationKey,
			TargetHost:        call.TargetHost,
			TargetEnv:         call.TargetEnv,
			CallSite:          call.CallSite,
		})
	}

	// Failed imports leave holes in the consumer graph. Never evaluate a
	// breaking update against a partial set of reviewers.
	if len(report.Errors) > 0 {
		return nil, fmt.Errorf("contract publication stopped during topology import: %s", strings.Join(report.Errors, ". "))
	}

	if err := g.store.ReplaceDiscovery(ctx, snapshot); err != nil {
		return nil, fmt.Errorf("contract publication stopped during topology refresh: %w", err)
	}

	// Group specs by service and publish via Coordinator
	specsByService := map[string][]coordinator.InterfaceSubmission{}
	for _, sp := range specsToPublish {
		specsByService[sp.ServiceName] = append(specsByService[sp.ServiceName], coordinator.InterfaceSubmission{
			InterfaceName:     sp.InterfaceName,
			Protocol:          sp.Protocol,
			RawSpec:           sp.Content,
			CompatibilityMode: sp.CompatibilityMode,
			Guarantees:        sp.Guarantees,
		})
	}

	svcNames := make([]string, 0, len(specsByService))
	for name := range specsByService {
		svcNames = append(svcNames, name)
	}
	sort.Strings(svcNames)

	var reg *engine.Registry
	for _, svcName := range svcNames {
		svc := svcByName[svcName]
		if svc == nil {
			continue
		}
		subs := specsByService[svcName]
		res, err := g.coord.Publish(ctx, coordinator.PublishInput{
			ServiceID:  svc.ID,
			Title:      fmt.Sprintf("Repo sync update for %s", svc.Name),
			SourceRef:  commitSHA,
			CommitSHA:  commitSHA,
			Actor:      actor,
			ActorType:  "system",
			Interfaces: subs,
		})
		if err != nil {
			if len(subs) <= 1 {
				report.Errors = append(report.Errors, fmt.Sprintf("publish %s: %v", svc.Name, err))
				continue
			}
			// Isolate unparseable explicit specs so valid fallback interfaces (e.g. inferred-http)
			// still register while keeping the explicit spec parse error visible in Report.Errors.
			if reg == nil {
				reg = engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
			}
			var validSubs []coordinator.InterfaceSubmission
			var parseErrs []string
			for _, sub := range subs {
				eng, engErr := reg.Get(sub.Protocol)
				if engErr != nil {
					parseErrs = append(parseErrs, fmt.Sprintf("publish %s: %s (%s): %v", svc.Name, sub.InterfaceName, sub.Protocol, engErr))
					continue
				}
				if _, parseErr := eng.Parse(sub.RawSpec); parseErr != nil {
					parseErrs = append(parseErrs, fmt.Sprintf("publish %s: parse %s (%s): %v", svc.Name, sub.InterfaceName, sub.Protocol, parseErr))
					continue
				}
				validSubs = append(validSubs, sub)
			}
			if len(parseErrs) == 0 {
				report.Errors = append(report.Errors, fmt.Sprintf("publish %s: %v", svc.Name, err))
				continue
			}
			report.Errors = append(report.Errors, parseErrs...)
			if len(validSubs) == 0 {
				continue
			}
			res, err = g.coord.Publish(ctx, coordinator.PublishInput{
				ServiceID:  svc.ID,
				Title:      fmt.Sprintf("Repo sync update for %s", svc.Name),
				SourceRef:  commitSHA,
				CommitSHA:  commitSHA,
				Actor:      actor,
				ActorType:  "system",
				Interfaces: validSubs,
			})
			if err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("publish %s: %v", svc.Name, err))
				continue
			}
		}
		report.ContractsPublished += len(res.Contracts)
		if res.Action == "proposal_created" && res.ChangeSet != nil {
			report.ChangeSetsCreated++
		}
	}

	if _, err := RelinkStore(ctx, g.store); err != nil {
		g.logger.Warn("cross-repo relink failed", "origin", origin, "err", err)
	}

	return report, nil
}

type storedOpenAPIProducer struct {
	service domain.Service
	iface   domain.ServiceInterface
	inv     specInventory
}

func (g *GitSyncer) filterCrossRepoClientSnapshots(
	ctx context.Context,
	detected *AutoDetectResult,
	svcByName map[string]*domain.Service,
) ([]AutoDetectSpec, []domain.ServiceDependency, error) {
	hasCandidate := false
	for _, sp := range detected.Specs {
		if sp.Protocol == domain.ProtocolOpenAPI && !sp.declared && !sp.workspaceReference && !strings.HasPrefix(sp.RelPath, "inferred:") {
			hasCandidate = true
			break
		}
	}
	if !hasCandidate {
		return detected.Specs, nil, nil
	}

	allSvcs, err := listAllActiveServices(ctx, g.store)
	if err != nil {
		return nil, nil, err
	}
	var producers []storedOpenAPIProducer
	for _, svc := range allSvcs {
		if svc.Kind != "" && svc.Kind != domain.NodeService {
			continue
		}
		ifaces, err := g.store.ListInterfacesByService(ctx, svc.ID)
		if err != nil {
			return nil, nil, err
		}
		for _, iface := range ifaces {
			if iface.Protocol != domain.ProtocolOpenAPI || iface.ActiveContractID == "" {
				continue
			}
			contract, err := g.store.GetContract(ctx, iface.ActiveContractID)
			if err != nil || contract == nil || contract.RawSpec == "" {
				continue
			}
			var prodSig *codeSignals
			if svc.RuntimeNeeds != nil && len(svc.RuntimeNeeds.ExposedRoutes) > 0 {
				prodSig = newCodeSignals()
				for _, r := range svc.RuntimeNeeds.ExposedRoutes {
					prodSig.routes[r] = true
				}
			}
			prodInv := inventory(AutoDetectSpec{
				ServiceName: svc.Name,
				RelPath:     iface.Name,
				Protocol:    domain.ProtocolOpenAPI,
				Content:     contract.RawSpec,
			}, prodSig)
			if len(prodInv.operations) == 0 {
				continue
			}
			producers = append(producers, storedOpenAPIProducer{
				service: svc,
				iface:   iface,
				inv:     prodInv,
			})
		}
	}
	if len(producers) == 0 {
		return detected.Specs, nil, nil
	}

	keep := make([]AutoDetectSpec, 0, len(detected.Specs))
	var extraDeps []domain.ServiceDependency
	for _, sp := range detected.Specs {
		if sp.Protocol != domain.ProtocolOpenAPI || sp.declared || sp.workspaceReference || strings.HasPrefix(sp.RelPath, "inferred:") {
			keep = append(keep, sp)
			continue
		}
		consumerSvc := svcByName[sp.ServiceName]
		if consumerSvc == nil {
			keep = append(keep, sp)
			continue
		}
		var sig *codeSignals
		if locs := detected.RouteLocations[sp.ServiceName]; len(locs) > 0 {
			sig = newCodeSignals()
			for r := range locs {
				sig.routes[r] = true
			}
		}
		info := inventory(sp, sig)
		if len(info.operations) == 0 || len(info.implemented) > 0 {
			keep = append(keep, sp)
			continue
		}

		matchedIdx := -1
		matchedOps := 0
		ambiguous := false
		for i, prod := range producers {
			if prod.service.ID == consumerSvc.ID {
				continue
			}
			overlap := crossRepoSnapshotOverlap(info, prod.inv)
			if overlap == 0 {
				continue
			}
			if matchedIdx != -1 && producers[matchedIdx].service.ID != prod.service.ID {
				ambiguous = true
				break
			}
			if matchedIdx == -1 || overlap > matchedOps {
				matchedIdx = i
				matchedOps = overlap
			}
		}
		if matchedIdx < 0 || ambiguous {
			keep = append(keep, sp)
			continue
		}
		// Keep invalid client documents visible to strict validation.
		if _, err := openapi.New().Parse(sp.Content); err != nil {
			keep = append(keep, sp)
			continue
		}
		winner := producers[matchedIdx]
		detected.ClientSnapshots = append(detected.ClientSnapshots, domain.ClientSnapshot{
			Consumer:          consumerSvc.Name,
			Producer:          winner.service.Name,
			RelPath:           sp.RelPath,
			ProducerPath:      winner.iface.Name,
			MatchedOperations: matchedOps,
			MissingOperations: operationDifference(winner.inv, info),
			ExtraOperations:   operationDifference(info, winner.inv),
		})
		extraDeps = append(extraDeps, domain.ServiceDependency{
			ConsumerServiceID: consumerSvc.ID,
			ProducerServiceID: winner.service.ID,
			OperationKey:      "*",
			Source:            domain.SourceStatic,
			Status:            domain.DepActive,
			Confidence:        0.85,
		})
	}
	return keep, extraDeps, nil
}

func crossRepoSnapshotOverlap(client, producer specInventory) int {
	if client.title == "" || client.title != producer.title {
		return 0
	}
	if len(client.hosts) > 0 && len(producer.hosts) > 0 {
		shared := false
		for h := range client.hosts {
			if producer.hosts[h] {
				shared = true
				break
			}
		}
		if !shared {
			return 0
		}
	}
	prodShapes := make(map[string]bool, len(producer.operations))
	for k := range producer.operations {
		prodShapes[routeShape(k)] = true
	}
	overlap, nonProbe := 0, 0
	for k := range client.operations {
		if producer.operations[k] || prodShapes[routeShape(k)] {
			overlap++
			if !isProbe(k) {
				nonProbe++
			}
		}
	}
	if nonProbe == 0 || 2*overlap < len(client.operations) {
		return 0
	}
	return overlap
}

func (g *GitSyncer) resolveOptionalTeam(ctx context.Context, preferredTeamID string) string {
	if strings.TrimSpace(preferredTeamID) == "" {
		return ""
	}
	if t, err := g.store.GetTeam(ctx, preferredTeamID); err == nil {
		return t.ID
	}
	if t, err := g.store.GetTeamBySlug(ctx, preferredTeamID); err == nil {
		return t.ID
	}
	return ""
}

func humanizeSlug(slug string) string {
	parts := strings.Split(slug, "-")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// RepoPoller periodically syncs enabled repositories whose poll interval has elapsed.
type RepoPoller struct {
	store        store.Store
	syncer       *GitSyncer
	tickInterval time.Duration
	logger       *slog.Logger
	wg           sync.WaitGroup
}

// NewRepoPoller constructs a RepoPoller.
func NewRepoPoller(st store.Store, syncer *GitSyncer, tickInterval time.Duration, logger *slog.Logger) *RepoPoller {
	if tickInterval <= 0 {
		tickInterval = 30 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &RepoPoller{
		store:        st,
		syncer:       syncer,
		tickInterval: tickInterval,
		logger:       logger,
	}
}

// Start launches the background polling loop until ctx is canceled.
func (p *RepoPoller) Start(ctx context.Context) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ticker := time.NewTicker(p.tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.PollOnce(ctx)
			}
		}
	}()
}

// Stop waits for the background polling loop and any in-flight syncs to finish.
func (p *RepoPoller) Stop() {
	p.wg.Wait()
}

// PollOnce checks all registered repos and syncs any whose poll interval has elapsed
// with bounded concurrency so one slow remote cannot starve other repositories.
func (p *RepoPoller) PollOnce(ctx context.Context) {
	repos, err := p.store.ListRepos(ctx)
	if err != nil {
		p.logger.Warn("repo poller list failed", "err", err)
		return
	}
	now := time.Now().UTC()
	var due []domain.Repo
	for _, repo := range repos {
		if !repo.SyncEnabled || repo.PollIntervalSeconds <= 0 {
			continue
		}
		interval := time.Duration(repo.PollIntervalSeconds) * time.Second
		if repo.LastSyncedAt != nil && now.Sub(*repo.LastSyncedAt) < interval {
			continue
		}
		due = append(due, repo)
	}
	if len(due) == 0 {
		return
	}
	const maxConcurrentSyncs = 4
	sem := make(chan struct{}, maxConcurrentSyncs)
	var batch sync.WaitGroup
	for _, repo := range due {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		batch.Add(1)
		go func(r domain.Repo) {
			defer batch.Done()
			defer func() { <-sem }()
			rep, err := p.syncer.SyncRepo(ctx, r.ID)
			if err != nil {
				p.logger.Warn("repo poll sync failed", "repo", r.Name, "err", err)
				return
			}
			p.logger.Info("repo polled and synced",
				"repo", r.Name,
				"services", len(rep.ServicesDiscovered),
				"contracts_published", rep.ContractsPublished,
				"changesets_created", rep.ChangeSetsCreated,
			)
		}(repo)
	}
	batch.Wait()
}
