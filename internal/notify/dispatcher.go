package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// Event represents a Tessera coordination notification event.
type Event struct {
	Type      string         `json:"event"`
	Timestamp time.Time      `json:"timestamp"`
	Service   string         `json:"service,omitempty"`
	Summary   string         `json:"summary"`
	Payload   map[string]any `json:"payload"`
}

// Dispatcher delivers signed webhooks and Slack Block Kit notifications.
type Dispatcher struct {
	store          store.Store
	client         *http.Client
	defaultSecret  string
	allowedDomains []string
	allowPrivate   bool
	logger         *slog.Logger
	sem            chan struct{}
	wg             sync.WaitGroup
}

// SetLogger configures structured logging for asynchronous webhook delivery failures.
func (d *Dispatcher) SetLogger(l *slog.Logger) {
	if l != nil {
		d.logger = l
	}
}

func (d *Dispatcher) log() *slog.Logger {
	if d.logger != nil {
		return d.logger
	}
	return slog.Default()
}

// Close waits for in-flight asynchronous webhook deliveries to finish or ctx to expire.
func (d *Dispatcher) Close(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewDispatcher creates a notification dispatcher.
func NewDispatcher(st store.Store, defaultSecret string, allowedDomains []string, allowPrivate bool) *Dispatcher {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !allowPrivate {
		dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve webhook host: %w", err)
			}
			for _, ip := range ips {
				if isBlockedIP(ip.IP) {
					return nil, fmt.Errorf("webhook host %q resolves to blocked private IP %s", host, ip.IP)
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("webhook host %q resolved to no addresses", host)
		}
	}
	return &Dispatcher{
		store: st,
		client: &http.Client{
			Timeout:       8 * time.Second,
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		defaultSecret:  defaultSecret,
		allowedDomains: allowedDomains,
		allowPrivate:   allowPrivate,
		sem:            make(chan struct{}, 16),
	}
}

// Emit delivers an Event asynchronously to all matching webhooks and affected team Slack channels.
func (d *Dispatcher) Emit(ctx context.Context, ev Event, teamIDs []string) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	seenURLs := map[string]bool{}
	var targets []domain.WebhookConfig

	// Gather global webhooks + per-team webhooks + team Slack webhooks.
	teamSet := map[string]bool{"": true}
	for _, id := range teamIDs {
		if id != "" {
			teamSet[id] = true
		}
	}
	// The empty filter lists every webhook. Restrict delivery to global
	// subscriptions and explicitly affected teams before deduplicating.
	hooks, err := d.store.ListWebhooks(ctx, "")
	if err == nil {
		for _, h := range hooks {
			if !teamSet[h.TeamID] || !h.Enabled || seenURLs[h.URL] || !eventMatches(h.Events, ev.Type) {
				continue
			}
			seenURLs[h.URL] = true
			targets = append(targets, h)
		}
	}
	for tid := range teamSet {
		if tid != "" {
			if team, err := d.store.GetTeam(ctx, tid); err == nil && team.SlackWebhookURL != "" && !seenURLs[team.SlackWebhookURL] {
				seenURLs[team.SlackWebhookURL] = true
				targets = append(targets, domain.WebhookConfig{
					TeamID:  team.ID,
					Kind:    "slack",
					URL:     team.SlackWebhookURL,
					Enabled: true,
				})
			}
		}
	}

	for _, target := range targets {
		d.wg.Add(1)
		go func(w domain.WebhookConfig) {
			defer d.wg.Done()
			deliverCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			select {
			case d.sem <- struct{}{}:
				defer func() { <-d.sem }()
			case <-deliverCtx.Done():
				d.log().Warn("webhook delivery skipped: concurrency limit saturated", "event", ev.Type, "kind", w.Kind)
				return
			}
			if err := d.Deliver(deliverCtx, w, ev); err != nil {
				d.log().Warn("webhook delivery failed", "event", ev.Type, "kind", w.Kind, "err", err)
			}
		}(target)
	}
}

// Deliver sends one event to a single webhook target with SSRF protection, HMAC signing, and retry.
func (d *Dispatcher) Deliver(ctx context.Context, w domain.WebhookConfig, ev Event) error {
	if err := d.validateURL(ctx, w.URL); err != nil {
		return err
	}

	var body []byte
	var err error
	if w.Kind == "slack" {
		body, err = json.Marshal(FormatSlackPayload(ev))
	} else {
		body, err = json.Marshal(ev)
	}
	if err != nil {
		return err
	}

	secret := w.Secret
	if secret == "" {
		secret = d.defaultSecret
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * 200 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Tessera/2.0")
		req.Header.Set("X-Tessera-Event", ev.Type)
		if secret != "" && w.Kind != "slack" {
			req.Header.Set("X-Tessera-Signature", "sha256="+SignPayload(body, secret))
		}
		resp, err := d.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		lastErr = fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
		if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusRequestTimeout {
			return lastErr
		}
	}
	return lastErr
}

// SignPayload computes an HMAC-SHA256 hex digest for webhook verification.
func SignPayload(payload []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

// FormatSlackPayload builds a Slack Block Kit message for a Tessera coordination event.
func FormatSlackPayload(ev Event) map[string]any {
	if ev.Type == "operation.changed" {
		return map[string]any{
			"text": "Tessera detected changes to watched operations.",
			"blocks": []map[string]any{{
				"type": "section",
				"text": map[string]any{"type": "plain_text", "text": ev.Summary},
			}},
		}
	}
	emoji := ":information_source:"
	switch ev.Type {
	case "changeset.created":
		emoji = ":rotating_light:"
	case "changeset.resolved", "contract.published":
		emoji = ":white_check_mark:"
	case "contract.force_published":
		emoji = ":warning:"
	}
	header := fmt.Sprintf("%s Tessera: %s", emoji, ev.Type)
	if ev.Service != "" {
		header = fmt.Sprintf("%s [%s] %s", emoji, ev.Service, ev.Type)
	}
	return map[string]any{
		"text": fmt.Sprintf("%s — %s", header, ev.Summary),
		"blocks": []map[string]any{
			{
				"type": "header",
				"text": map[string]any{"type": "plain_text", "text": header},
			},
			{
				"type": "section",
				"text": map[string]any{"type": "mrkdwn", "text": ev.Summary},
			},
		},
	}
}

func (d *Dispatcher) validateURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid webhook URL: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("webhook URL must use http or https")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("webhook URL missing host")
	}
	if len(d.allowedDomains) > 0 {
		allowed := false
		for _, dom := range d.allowedDomains {
			if strings.EqualFold(host, dom) || strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(dom)) {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("webhook host %q not in allowed domains", host)
		}
	}
	if !d.allowPrivate {
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return fmt.Errorf("resolve webhook host: %w", err)
		}
		for _, ip := range ips {
			if isBlockedIP(ip.IP) {
				return fmt.Errorf("webhook host %q resolves to blocked private IP %s", host, ip.IP)
			}
		}
	}
	return nil
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if addr, ok := netip.AddrFromSlice(ip); ok && cgnatPrefix.Contains(addr.Unmap()) {
		return true
	}
	return false
}

func eventMatches(subscribed []string, evType string) bool {
	if len(subscribed) == 0 {
		return true
	}
	for _, s := range subscribed {
		if s == "*" || s == evType {
			return true
		}
	}
	return false
}
