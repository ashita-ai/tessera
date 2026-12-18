package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/localreview"
)

const (
	ciWorkflowRelPath    = ".github/workflows/tessera.yml"
	defaultAgentsFile    = "AGENTS.md"
	agentsGuidanceMarker = "<!-- tessera-agent-guidance -->"
)

const agentsGuidanceSnippet = agentsGuidanceMarker + "\n" +
	"## API & Contract Checks (Tessera)\n\n" +
	"- Before editing an API handler, client call, or OpenAPI/Protobuf/GraphQL spec, call `tessera_preflight` with the project-relative `file` and `line`.\n" +
	"- Before committing or opening a PR, call `tessera_preflight` with no arguments to check for breaking contract, route, or Go JSON changes and review caller evidence.\n" +
	"- Treat static evidence conservatively: verify `unverified` reads and use `tessera_watch` with a `control_operation` when checking a single operation."

const ciWorkflowTemplate = `name: Tessera Contract Review

on:
  pull_request:

permissions:
  contents: read
  pull-requests: write

jobs:
  review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: ashita-ai/tessera@v2
`

type initResult struct {
	Directory     string          `json:"directory"`
	Services      int             `json:"services"`
	Contracts     int             `json:"contracts"`
	Dependencies  int             `json:"dependencies"`
	GitReady      bool            `json:"git_ready"`
	CIExists      bool            `json:"ci_exists"`
	AgentsReady   bool            `json:"agents_ready"`
	AgentsFile    string          `json:"agents_file"`
	MCPConfig     json.RawMessage `json:"mcp_config"`
	AgentsSnippet string          `json:"agents_snippet"`
	WrittenFiles  []string        `json:"written_files"`
	SkippedFiles  []string        `json:"skipped_files"`
}

func newInitCmd() *cobra.Command {
	var writeCI, writeAgents, force bool
	var agentsFile, dockerImage, serverURL, environment, format string

	cmd := &cobra.Command{
		Use:   "init [dir]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Inspect a project and generate ready-to-use MCP, agent, and CI setup",
		Long:  "Inspect a local repository without modifying any files and print a ready-to-use MCP client configuration, coding-agent instructions, and next steps. Pass --ci and/or --agents to opt into writing project files.",
		Example: `  tessera init
  tessera init ./my-repo --docker tessera:local
  tessera init --ci --agents
  tessera init --agents --agents-file CLAUDE.md
  tessera init --server https://tessera.internal --format json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "text" && format != "json" {
				return errors.New("--format must be text or json")
			}
			if cmd.Flags().Changed("docker") {
				if err := validateDockerImage(dockerImage); err != nil {
					return err
				}
			}
			serverCfg, err := buildOptionalServerConfig(cmd, serverURL, "", environment)
			if err != nil {
				return err
			}
			var printedServer, printedEnv string
			if serverCfg != nil {
				printedServer = serverCfg.URL
				printedEnv = serverCfg.Environment
			}

			rawDir := "."
			if len(args) == 1 {
				rawDir = args[0]
			}
			if strings.TrimSpace(rawDir) == "" {
				return errors.New("directory path must not be empty")
			}
			dirInfo, err := os.Stat(rawDir)
			if err != nil {
				return fmt.Errorf("cannot inspect %q: %w", rawDir, err)
			}
			if !dirInfo.IsDir() {
				return fmt.Errorf("%q is not a directory", rawDir)
			}
			resolvedDir, err := filepath.EvalSymlinks(rawDir)
			if err != nil {
				return fmt.Errorf("cannot resolve %q: %w", rawDir, err)
			}
			absDir, err := filepath.Abs(resolvedDir)
			if err != nil {
				return fmt.Errorf("cannot resolve absolute path for %q: %w", rawDir, err)
			}

			cleanAgentsRel, err := validateRelativeProjectFile(agentsFile, "--agents-file")
			if err != nil {
				return err
			}

			agentsPath, agentsInfo, agentsErr := inspectSafeProjectFile(absDir, cleanAgentsRel)
			if agentsErr != nil {
				if writeAgents || cmd.Flags().Changed("agents-file") {
					return agentsErr
				}
			}

			ciPath, ciInfo, ciErr := inspectSafeProjectFile(absDir, ciWorkflowRelPath)
			if ciErr != nil && writeCI {
				return ciErr
			}
			if writeCI && ciInfo != nil && !force {
				return fmt.Errorf("%s already exists (pass --force to overwrite)", ciWorkflowRelPath)
			}

			var mcpBuf bytes.Buffer
			if err := writeMCPConfig(&mcpBuf, mcpConfigOptions{
				LocalPaths:  []string{absDir},
				SingleDir:   true,
				Server:      printedServer,
				Environment: printedEnv,
				DockerImage: dockerImage,
			}); err != nil {
				return err
			}
			mcpJSON := bytes.TrimSpace(mcpBuf.Bytes())

			detected, err := discovery.AutoDetectWithOptions(absDir, discovery.AutoDetectOptions{
				SynthesizeContracts: true,
			})
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			_, gitErr := localreview.ResolveBase(ctx, absDir, "HEAD")
			if ctx.Err() != nil {
				return ctx.Err()
			}
			gitReady := gitErr == nil

			ciExists := ciErr == nil && ciInfo != nil
			agentsReady := false
			var existingAgents []byte
			if agentsErr == nil && agentsInfo != nil {
				existingAgents, err = os.ReadFile(agentsPath)
				if err != nil {
					if writeAgents {
						return fmt.Errorf("cannot read %s: %w", cleanAgentsRel, err)
					}
				} else {
					agentsReady = bytes.Contains(existingAgents, []byte(agentsGuidanceMarker))
				}
			}

			writtenFiles := []string{}
			skippedFiles := []string{}

			if writeCI {
				if err := os.MkdirAll(filepath.Dir(ciPath), 0o755); err != nil {
					return fmt.Errorf("cannot create %s: %w", filepath.ToSlash(filepath.Dir(ciWorkflowRelPath)), err)
				}
				perm := os.FileMode(0o644)
				if ciInfo != nil {
					perm = ciInfo.Mode().Perm()
				}
				if err := os.WriteFile(ciPath, []byte(ciWorkflowTemplate), perm); err != nil {
					return fmt.Errorf("cannot write %s: %w", ciWorkflowRelPath, err)
				}
				ciExists = true
				writtenFiles = append(writtenFiles, ciWorkflowRelPath)
			}

			if writeAgents {
				if agentsInfo != nil && agentsReady {
					skippedFiles = append(skippedFiles, cleanAgentsRel)
				} else {
					if err := os.MkdirAll(filepath.Dir(agentsPath), 0o755); err != nil {
						return fmt.Errorf("cannot create parent directory for %s: %w", cleanAgentsRel, err)
					}
					var content []byte
					perm := os.FileMode(0o644)
					if agentsInfo == nil {
						content = []byte(agentsGuidanceSnippet + "\n")
					} else {
						perm = agentsInfo.Mode().Perm()
						content = appendAgentsGuidance(existingAgents, agentsGuidanceSnippet)
					}
					if err := os.WriteFile(agentsPath, content, perm); err != nil {
						return fmt.Errorf("cannot write %s: %w", cleanAgentsRel, err)
					}
					agentsReady = true
					writtenFiles = append(writtenFiles, cleanAgentsRel)
				}
			}

			res := initResult{
				Directory:     absDir,
				Services:      len(detected.Services),
				Contracts:     len(detected.Specs),
				Dependencies:  len(detected.Dependencies),
				GitReady:      gitReady,
				CIExists:      ciExists,
				AgentsReady:   agentsReady,
				AgentsFile:    cleanAgentsRel,
				MCPConfig:     json.RawMessage(mcpJSON),
				AgentsSnippet: agentsGuidanceSnippet,
				WrittenFiles:  writtenFiles,
				SkippedFiles:  skippedFiles,
			}

			if format == "json" {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				enc.SetEscapeHTML(false)
				if err := enc.Encode(res); err != nil {
					return err
				}
			} else {
				printInitSummary(cmd.OutOrStdout(), res, dockerImage != "")
			}

			if serverCfg != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "Note: API keys are omitted from the generated config. Set TESSERA_API_KEY in your MCP client environment if the server requires authentication.")
				if dockerImage != "" && isLoopbackServerURL(serverCfg.URL) {
					fmt.Fprintln(cmd.ErrOrStderr(), loopbackDockerHint(serverCfg.URL))
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&writeCI, "ci", false, "Write .github/workflows/tessera.yml for GitHub Actions pull request reviews")
	cmd.Flags().BoolVar(&writeAgents, "agents", false, "Write or append Tessera guidance to AGENTS.md (or --agents-file)")
	cmd.Flags().StringVar(&agentsFile, "agents-file", defaultAgentsFile, "Project-relative file path for --agents (e.g. CLAUDE.md)")
	cmd.Flags().BoolVar(&force, "force", false, "Allow overwriting an existing .github/workflows/tessera.yml when --ci is set")
	cmd.Flags().StringVar(&dockerImage, "docker", "", "Generate Docker-based MCP stdio config using this image, e.g. tessera:local")
	cmd.Flags().StringVar(&serverURL, "server", "", "Optional Tessera server URL for read-only cross-repo consumer enrichment")
	cmd.Flags().StringVar(&environment, "environment", "", "Optional Tessera server environment filter (requires --server)")
	cmd.Flags().StringVarP(&format, "format", "f", "text", "Output format (text|json)")
	return cmd
}

func validateRelativeProjectFile(raw, flagName string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", fmt.Errorf("%s must be a non-empty project-relative path", flagName)
	}
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%s must not contain control characters", flagName)
	}
	if strings.Contains(raw, "\\") {
		return "", fmt.Errorf("%s must use forward slashes and be a project-relative path", flagName)
	}
	if strings.HasSuffix(raw, "/") {
		return "", fmt.Errorf("%s must name a file, not a directory", flagName)
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || filepath.VolumeName(raw) != "" {
		return "", fmt.Errorf("%s must be a project-relative path, not an absolute path", flagName)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%s must not contain '..' path traversal", flagName)
		}
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("%s must not target .git", flagName)
		}
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%s must be a project-relative file path", flagName)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == ".." || strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("%s must stay inside the project directory", flagName)
		}
	}
	return cleaned, nil
}

// inspectSafeProjectFile verifies that cleanRel resolves strictly within absDir
// and that neither the target nor any existing intermediate directory is a symlink.
// Returns (fullPath, info, nil) where info is nil if the file does not exist yet.
func inspectSafeProjectFile(absDir, cleanRel string) (string, os.FileInfo, error) {
	parts := strings.Split(cleanRel, "/")
	cur := absDir
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return filepath.Join(absDir, filepath.FromSlash(cleanRel)), nil, nil
		}
		if err != nil {
			return "", nil, fmt.Errorf("cannot inspect %s: %w", cleanRel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", nil, fmt.Errorf("refusing to use symlinked path %q", cleanRel)
		}
		isLast := i == len(parts)-1
		if !isLast {
			if !info.IsDir() {
				return "", nil, fmt.Errorf("parent path for %q is not a directory", cleanRel)
			}
		} else {
			if info.IsDir() {
				return "", nil, fmt.Errorf("target path %q is a directory", cleanRel)
			}
			if !info.Mode().IsRegular() {
				return "", nil, fmt.Errorf("target path %q is not a regular file", cleanRel)
			}
			return cur, info, nil
		}
	}
	return "", nil, fmt.Errorf("invalid target path %q", cleanRel)
}

func appendAgentsGuidance(existing []byte, snippet string) []byte {
	var out bytes.Buffer
	out.Write(existing)
	switch {
	case len(existing) == 0:
		// Empty file: write snippet directly with no leading blank lines.
	case bytes.HasSuffix(existing, []byte("\n\n")) || bytes.HasSuffix(existing, []byte("\r\n\r\n")):
		// Already separated by a blank line.
	case bytes.HasSuffix(existing, []byte("\n")):
		out.WriteByte('\n')
	default:
		out.WriteString("\n\n")
	}
	out.WriteString(snippet)
	out.WriteByte('\n')
	return out.Bytes()
}

func printInitSummary(out io.Writer, res initResult, useDocker bool) {
	fmt.Fprintf(out, "Tessera Init: %s\n", filepath.Base(res.Directory))
	gitStatus := "not found (source-only mode; commit files to enable diff review)"
	if res.GitReady {
		gitStatus = "ready (HEAD)"
	}
	fmt.Fprintf(out, "Discovered: %d service(s), %d contract(s), %d dependency edge(s) | Git: %s\n",
		res.Services, res.Contracts, res.Dependencies, gitStatus)

	ciStatus := "not configured"
	if res.CIExists {
		ciStatus = "present"
	}
	agentsStatus := "not configured"
	if res.AgentsReady {
		agentsStatus = "configured"
	}
	fmt.Fprintf(out, "Files:      %s (%s), %s (%s)\n", ciWorkflowRelPath, ciStatus, res.AgentsFile, agentsStatus)

	if len(res.WrittenFiles) == 0 && len(res.SkippedFiles) == 0 {
		fmt.Fprintln(out, "Preview only — no files were written.")
	} else {
		for _, f := range res.WrittenFiles {
			fmt.Fprintf(out, "Written:    %s\n", f)
		}
		for _, f := range res.SkippedFiles {
			fmt.Fprintf(out, "Unchanged:  %s (already contains Tessera guidance)\n", f)
		}
	}

	fmt.Fprintln(out)
	if useDocker {
		fmt.Fprintln(out, "MCP client config (Docker — paste into Claude Code, Codex, Cursor, or Antigravity):")
	} else {
		fmt.Fprintln(out, "MCP client config (paste into Claude Code, Codex, Cursor, or Antigravity):")
	}
	fmt.Fprintln(out, string(res.MCPConfig))

	fmt.Fprintln(out)
	fmt.Fprintf(out, "Coding-agent instructions (add to %s):\n", res.AgentsFile)
	fmt.Fprintln(out, res.AgentsSnippet)

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Next steps:")
	fmt.Fprintln(out, "  tessera preflight        # Inspect changes and caller evidence as JSON")
	fmt.Fprintln(out, "  tessera explore .        # Inspect the local service & API map in your browser")
	if res.CIExists {
		fmt.Fprintf(out, "  tessera init --ci        # %s already exists (use --force to overwrite)\n", ciWorkflowRelPath)
	} else {
		fmt.Fprintf(out, "  tessera init --ci        # Write %s for pull request reviews\n", ciWorkflowRelPath)
	}
	if res.AgentsReady {
		fmt.Fprintf(out, "  tessera init --agents    # %s already includes Tessera guidance\n", res.AgentsFile)
	} else {
		fmt.Fprintf(out, "  tessera init --agents    # Append Tessera guidance to %s\n", res.AgentsFile)
	}
}
