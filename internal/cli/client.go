package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func addView(path, view string) string {
	if strings.Contains(path, "?") {
		return path + "&view=" + view
	}
	return path + "?view=" + view
}

func inEnvironment(path, environment string) string {
	if environment == "" {
		return path
	}
	return path + "?environment=" + url.QueryEscape(environment)
}

// Cobra includes string defaults in help. Keep credentials and configured
// server URLs out of the generated help text.
func addServerFlags(cmd *cobra.Command, server, key *string) {
	flags := cmd.PersistentFlags()
	flags.StringVar(server, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL (defaults to TESSERA_URL or http://localhost:9440)")
	flags.Lookup("server").DefValue = ""
	flags.StringVar(key, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key (defaults to TESSERA_API_KEY)")
	flags.Lookup("api-key").DefValue = ""
}

// addOptionalServerFlags adds opt-in read-only server enrichment flags for
// local commands (review, mcp). Unlike addServerFlags, --server defaults to
// empty so local commands remain strictly offline unless requested.
func addOptionalServerFlags(cmd *cobra.Command, server, key, environment *string) {
	flags := cmd.Flags()
	flags.StringVar(server, "server", "", "Optional Tessera server URL for read-only cross-repo consumer enrichment")
	flags.StringVar(key, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key for --server (defaults to TESSERA_API_KEY)")
	flags.Lookup("api-key").DefValue = ""
	flags.StringVar(environment, "environment", "", "Optional Tessera server environment filter (requires --server)")
}

func buildOptionalServerConfig(cmd *cobra.Command, serverURL, apiKey, environment string) (*localreview.ServerConfig, error) {
	if strings.TrimSpace(serverURL) == "" {
		if cmd.Flags().Changed("server") {
			return nil, errors.New("--server requires an http:// or https:// Tessera server URL")
		}
		if cmd.Flags().Changed("environment") || strings.TrimSpace(environment) != "" {
			return nil, errors.New("--environment requires --server")
		}
		if cmd.Flags().Changed("api-key") {
			return nil, errors.New("--api-key requires --server")
		}
		return nil, nil
	}
	normalized, err := localreview.ValidateServerURL(serverURL)
	if err != nil {
		return nil, err
	}
	if err := localreview.ValidateServerAPIKey(apiKey); err != nil {
		return nil, err
	}
	env, err := localreview.ValidateServerEnvironment(environment)
	if err != nil {
		return nil, err
	}
	return &localreview.ServerConfig{
		URL:         normalized,
		APIKey:      apiKey,
		Environment: env,
	}, nil
}

var displayableServer = regexp.MustCompile(`^https?://[a-zA-Z0-9./:_\[\]-]+$`)

// Keep copyable commands on the same server, including demos on a free
// port. Never reproduce userinfo, query parameters or shell syntax.
func serverHint(cmd *cobra.Command) string {
	flag := cmd.Flags().Lookup("server")
	if flag == nil || !flag.Changed {
		return ""
	}
	server := strings.TrimRight(flag.Value.String(), "/")
	if !displayableServer.MatchString(server) {
		return " --server SERVER_URL"
	}
	if strings.Contains(server, "[") {
		server = "'" + server + "'"
	}
	return " --server " + server
}

func serverJSON(ctx context.Context, method, baseURL, apiKey, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(baseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	// Never forward the API key or proposal data to another origin.
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 || next.URL.Host != req.URL.Host || next.URL.Scheme != req.URL.Scheme || next.Method != req.Method {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return fmt.Errorf("cannot reach Tessera at %s. Start tessera serve or set --server or TESSERA_URL: %w", req.URL.Host, err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
		if err != nil {
			return err
		}
		var problem struct{ Code, Error string }
		if json.Unmarshal(raw, &problem) == nil && problem.Error != "" {
			if resp.StatusCode == http.StatusUnauthorized {
				problem.Error += ". Set TESSERA_API_KEY or pass --api-key"
			}
			return &commandError{Code: problem.Code, Message: problem.Error, Status: resp.StatusCode}
		}
		if resp.StatusCode == http.StatusNotFound && strings.HasSuffix(path, "/release-condition") {
			return &commandError{Code: "RELEASE_CONDITION_UNAVAILABLE", Message: "Check that the server supports release conditions and the declaration still exists.", Status: resp.StatusCode}
		}
		if method == http.MethodPost && resp.StatusCode == http.StatusNotFound && strings.HasSuffix(req.URL.Path, "/finalize") {
			return &commandError{Code: "FINALIZATION_UNAVAILABLE", Message: "Check that the server supports producer confirmation and the ChangeSet still exists. Leave the proposal pending.", Status: resp.StatusCode}
		}
		if resp.StatusCode == http.StatusNotFound && strings.HasSuffix(req.URL.Path, "/approve-with-evidence") {
			return &commandError{Code: "SIGNED_APPROVAL_UNAVAILABLE", Message: "Check that the server supports signed approvals and the ChangeSet still exists. Keep the signed checks attached.", Status: resp.StatusCode}
		}
		if resp.StatusCode == http.StatusNotFound && strings.HasSuffix(req.URL.Path, "/release-status") {
			return &commandError{Code: "RELEASE_STATUS_UNAVAILABLE", Message: "Check the server version and contract ID. The recorded receipt alone cannot confirm current status.", Status: resp.StatusCode}
		}
		if resp.StatusCode == http.StatusNotFound && (strings.HasSuffix(req.URL.Path, "/transition") || strings.HasSuffix(req.URL.Path, "/rollout") || strings.HasSuffix(req.URL.Path, "/rollout/respond")) {
			return &commandError{Code: "ROLLOUT_UNAVAILABLE", Message: "Check the contract ID and server version. Direct rollout reviews require an upgraded registry. Keep deployment on hold.", Status: resp.StatusCode}
		}
		return fmt.Errorf("server returned HTTP %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid response from %s: %w", path, err)
	}
	return nil
}

func validateFormat(format string) error {
	if format != "table" && format != "json" {
		return fmt.Errorf("--format must be table or json")
	}
	return nil
}

func writeJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
