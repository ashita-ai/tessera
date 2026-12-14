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
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func inEnvironment(path, environment string) string {
	if environment == "" {
		return path
	}
	return path + "?environment=" + url.QueryEscape(environment)
}

// Cobra includes string defaults in help. Never print the API key.
func addAPIKeyFlag(cmd *cobra.Command, key *string) {
	flags := cmd.PersistentFlags()
	flags.StringVar(key, "api-key", os.Getenv("TESSERA_API_KEY"), "Tessera API key (defaults to TESSERA_API_KEY)")
	flags.Lookup("api-key").DefValue = ""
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
				return fmt.Errorf("HTTP 401: %s. Set TESSERA_API_KEY or pass --api-key", problem.Error)
			}
			if problem.Code != "" {
				return fmt.Errorf("HTTP %d %s: %s", resp.StatusCode, problem.Code, problem.Error)
			}
			return fmt.Errorf("HTTP %s: %s", resp.Status, problem.Error)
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
