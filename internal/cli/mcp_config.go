package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/discovery"
)

type mcpConfigOptions struct {
	GitRoot         bool
	RecordUsage     bool
	LocalPaths      []string
	SingleDir       bool
	WorkspaceFile   string
	WorkspaceInputs []discovery.WorkspaceInput
	Base            string
	Head            string
	Server          string
	Environment     string
	DockerImage     string
}

// A global client entry must never silently fall back to scanning the launch
// directory, which can be the user's home. Resolve the root once per process.
func currentGitRoot(ctx context.Context) (string, error) {
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		if os.Getenv(key) != "" {
			return "", fmt.Errorf("--git-root requires an unambiguous checkout. Unset %s", key)
		}
	}
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", errors.New("--git-root requires Git and a working tree. Start the MCP client inside a checkout or specify --local")
	}
	root := filepath.Clean(strings.TrimSuffix(string(out), "\n"))
	if !filepath.IsAbs(root) || root == filepath.Dir(root) {
		return "", errors.New("--git-root refused an invalid worktree root")
	}
	// A repository's core.worktree may point somewhere else entirely.
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, cwd); err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("--git-root refused a worktree outside the launch directory's ancestors")
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return "", errors.New("--git-root requires a checkout with Git metadata")
	}
	if home, err := os.UserHomeDir(); err == nil {
		if real, err := filepath.EvalSymlinks(home); err == nil && real == root {
			return "", errors.New("--git-root refused the home directory. Use --local to choose it explicitly")
		}
	}
	return root, nil
}

func validateDockerImage(image string) error {
	if image == "" {
		return errors.New("--docker requires a container image name, e.g. tessera:local")
	}
	if len(image) > 256 {
		return errors.New("--docker image name must be at most 256 characters")
	}
	if !utf8.ValidString(image) {
		return errors.New("--docker image name must be valid UTF-8")
	}
	if strings.HasPrefix(image, "-") {
		return errors.New("--docker image name must not start with '-'")
	}
	if strings.IndexFunc(image, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("--docker image name must not contain whitespace or control characters")
	}
	return nil
}

func validateDockerHostPath(raw string) (string, error) {
	absolute, err := filepath.Abs(raw)
	if err != nil || !utf8.ValidString(absolute) {
		return "", errors.New("cannot represent the local path as an absolute UTF-8 path")
	}
	if strings.IndexFunc(absolute, unicode.IsControl) >= 0 {
		return "", errors.New("local path contains control characters and cannot be mounted into Docker")
	}
	withoutVol := strings.TrimPrefix(absolute, filepath.VolumeName(absolute))
	if strings.Contains(withoutVol, ":") {
		return "", errors.New("local path contains ':' and cannot be mounted with Docker -v")
	}
	return absolute, nil
}

func isLoopbackServerURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func loopbackDockerHint(raw string) string {
	scheme := "http"
	port := "9440"
	if u, err := url.Parse(raw); err == nil {
		if u.Scheme != "" {
			scheme = u.Scheme
		}
		if p := u.Port(); p != "" {
			port = p
		} else if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return fmt.Sprintf("Note: %s points to loopback; inside Docker Desktop on macOS/Windows, use %s://host.docker.internal:%s to reach a server on the host.", raw, scheme, port)
}

func appendMCPExtraArgs(args []string, opts mcpConfigOptions) []string {
	if opts.RecordUsage {
		args = append(args, "--record-usage")
	}
	if opts.Base != "" {
		args = append(args, "--base", opts.Base)
	}
	if opts.Head != "" {
		args = append(args, "--head", opts.Head)
	}
	if opts.Server != "" {
		args = append(args, "--server", opts.Server)
	}
	if opts.Environment != "" {
		args = append(args, "--environment", opts.Environment)
	}
	return args
}

func encodeMCPConfig(out io.Writer, command string, args []string) error {
	config := map[string]any{"mcpServers": map[string]any{"tessera": map[string]any{"command": command, "args": args}}}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(config)
}

// Keep paths in individual arguments. A client can start Tessera from any
// directory, without shell quoting or a shared PATH. Include only local
// inputs, explicitly selected revisions, and non-secret read-only server URLs,
// never API keys, database settings, or environment secrets.
func writeMCPConfig(out io.Writer, opts mcpConfigOptions) error {
	if opts.DockerImage != "" {
		return writeDockerMCPConfig(out, opts)
	}
	executable, err := os.Executable()
	if err != nil || !filepath.IsAbs(executable) || !utf8.ValidString(executable) {
		return errors.New("cannot determine the absolute path of the running Tessera executable")
	}
	args := []string{"mcp"}
	if opts.GitRoot {
		args = append(args, "--git-root")
	} else if opts.WorkspaceFile != "" {
		absolute, err := filepath.Abs(opts.WorkspaceFile)
		if err != nil || !utf8.ValidString(absolute) {
			return errors.New("cannot represent the workspace path as an absolute UTF-8 path")
		}
		args = append(args, "--workspace", absolute)
	} else {
		for _, localPath := range opts.LocalPaths {
			absolute, err := filepath.Abs(localPath)
			if err != nil || !utf8.ValidString(absolute) {
				return errors.New("cannot represent the local path as an absolute UTF-8 path")
			}
			args = append(args, "--local", absolute)
		}
	}
	args = appendMCPExtraArgs(args, opts)
	return encodeMCPConfig(out, executable, args)
}

func writeDockerMCPConfig(out io.Writer, opts mcpConfigOptions) error {
	if err := validateDockerImage(opts.DockerImage); err != nil {
		return err
	}

	var mountArgs []string
	mcpArgs := []string{"mcp"}

	switch {
	case len(opts.WorkspaceInputs) > 0:
		for i, input := range opts.WorkspaceInputs {
			abs, err := validateDockerHostPath(input.Path)
			if err != nil {
				return err
			}
			info, err := os.Lstat(abs)
			if err != nil {
				return fmt.Errorf("cannot inspect workspace input %q: %w", filepath.Base(abs), err)
			}
			var containerPath string
			if info.IsDir() {
				mountName := cmp.Or(input.Name, filepath.Base(abs))
				containerPath = path.Join("/workspace", strconv.Itoa(i), mountName)
			} else {
				base := filepath.Base(abs)
				ext := filepath.Ext(base)
				stem := strings.TrimSuffix(base, ext)
				if input.Name != "" && input.Name != stem {
					return fmt.Errorf("--docker cannot alias standalone API file %q as %q; omit name:, rename the file to %s%s, or run native tessera mcp --workspace", base, input.Name, input.Name, ext)
				}
				containerPath = path.Join("/workspace", strconv.Itoa(i), base)
			}
			mountArgs = append(mountArgs, "-v", fmt.Sprintf("%s:%s:ro", abs, containerPath))
			mcpArgs = append(mcpArgs, "--local", containerPath)
		}
	case opts.SingleDir && len(opts.LocalPaths) == 1:
		abs, err := validateDockerHostPath(opts.LocalPaths[0])
		if err != nil {
			return err
		}
		mountArgs = append(mountArgs, "-v", fmt.Sprintf("%s:/workspace:ro", abs))
		mcpArgs = append(mcpArgs, "--local", "/workspace")
	default:
		for i, localPath := range opts.LocalPaths {
			abs, err := validateDockerHostPath(localPath)
			if err != nil {
				return err
			}
			containerPath := path.Join("/workspace", strconv.Itoa(i), filepath.Base(abs))
			mountArgs = append(mountArgs, "-v", fmt.Sprintf("%s:%s:ro", abs, containerPath))
			mcpArgs = append(mcpArgs, "--local", containerPath)
		}
	}

	mcpArgs = appendMCPExtraArgs(mcpArgs, opts)

	args := make([]string, 0, 3+len(mountArgs)+1+len(mcpArgs))
	args = append(args, "run", "--rm", "-i")
	args = append(args, mountArgs...)
	args = append(args, opts.DockerImage)
	args = append(args, mcpArgs...)

	return encodeMCPConfig(out, "docker", args)
}
