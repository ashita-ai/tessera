package cli

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/notify"
)

// Keep caller-provided text on one line. Slack delivery uses a plain_text
// block and a fixed fallback so repository contents cannot trigger mentions.
func alertLine(s string, max int) string {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return ' '
		}
		return r
	}, s))
	if len(runes) > max {
		return string(runes[:max-1]) + "…"
	}
	return string(runes)
}

// Preserve stable reason codes in the JSON report. Give the recipient
// a short explanation of what to verify, especially for source hints.
func alertReason(reason string) string {
	code, detail, _ := strings.Cut(reason, " ")
	var title string
	switch code {
	case "POSSIBLE_JSON_RENAMED", "JSON_RENAMED":
		title = "JSON field rename"
		if strings.HasPrefix(code, "POSSIBLE_") {
			title = "Possible JSON field rename"
		}
		detail = strings.TrimPrefix(detail, "in ")
	case "REGISTRATION_MISSING":
		title = "HTTP registration disappeared. Check the caller before deploying."
	case "REGISTRATION_ADDED":
		title = "New HTTP registration."
	case "CALLER_AND_ROUTE_FILE_EDITED":
		title = "Caller and route file both changed. Test both rollout orders."
	case "REGISTRATION_FILE_EDITED":
		title = "Registration file edited. This may be unrelated to the operation."
	default:
		if !strings.Contains(code, "_") || strings.ToUpper(code) != code {
			return reason
		}
		title = strings.ReplaceAll(strings.ToLower(code), "_", " ")
		title = strings.ReplaceAll(title, "json", "JSON")
		title = strings.ToUpper(title[:1]) + title[1:]
		title = strings.ReplaceAll(title, "Grpc ", "gRPC ")
	}
	detail = strings.TrimPrefix(detail, "at ")
	if detail == "" {
		return title
	}
	return title + " · " + detail
}

func watchMessages(p watchPreview) []watchNotification {
	groups := map[string][]string{}
	var destinations []string
	for _, r := range p.Results {
		if r.Status != "changed" {
			continue
		}
		dst := r.Watch.Destination
		if len(groups[dst]) == 0 {
			destinations = append(destinations, dst)
		}
		item := alertLine(r.Watch.Service+" · "+r.Watch.Operation, 240)
		if len(r.Reasons) > 0 {
			item += "\n" + alertLine(alertReason(r.Reasons[0]), 260)
		}
		if len(r.Reasons) > 1 {
			item += fmt.Sprintf(" (+%d more)", len(r.Reasons)-1)
		}
		if len(r.Callers) > 0 {
			item += "\nCallers in source · " + alertLine(strings.Join(r.Callers, ", "), 180)
		}
		groups[dst] = append(groups[dst], item)
	}
	slices.Sort(destinations)
	alerts := make([]watchNotification, 0, len(destinations))
	target := "working tree"
	if p.HeadCommit != "" {
		target = fmt.Sprintf("%.12s", p.HeadCommit)
	}
	for _, dst := range destinations {
		items := groups[dst]
		heading := "1 watched operation flagged"
		if len(items) > 1 {
			heading = fmt.Sprintf("%d watched operations flagged", len(items))
		}
		text := fmt.Sprintf("Tessera · %s\n%.12s → %s", heading, p.BaseCommit, target)
		for i, item := range items {
			if len(text)+len(item) > 2800 {
				text += fmt.Sprintf("\n%d more in the watch report", len(items)-i)
				break
			}
			text += "\n\n" + item
		}
		alerts = append(alerts, watchNotification{Destination: dst, Text: text})
	}
	return alerts
}

var slackIncoming = regexp.MustCompile(`^https://hooks\.slack\.com/services/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+$`)

func deliverWatchSlack(ctx context.Context, hook, text string) error {
	dispatcher := notify.NewDispatcher(nil, "", []string{"hooks.slack.com"}, false)
	return dispatcher.Deliver(ctx, domain.WebhookConfig{URL: hook, Kind: "slack"}, notify.Event{Type: "operation.changed", Summary: text})
}

// Validate every destination before sending. Never include the webhook or
// transport error in output. HTTP errors can echo secret URL paths.
func sendWatchAlerts(ctx context.Context, alerts []watchNotification, lookup func(string) (string, bool), send func(context.Context, string, string) error) error {
	hooks := make([]string, len(alerts))
	for i, alert := range alerts {
		key := "TESSERA_SLACK_" + strings.ToUpper(strings.ReplaceAll(alert.Destination, "-", "_"))
		hook, ok := lookup(key)
		if !ok || !slackIncoming.MatchString(hook) {
			return fmt.Errorf("missing or invalid Slack incoming webhook in %s", key)
		}
		hooks[i] = hook
	}
	var failures []error
	for i, alert := range alerts {
		if err := send(ctx, hooks[i], alert.Text); err != nil {
			failures = append(failures, fmt.Errorf("Slack delivery failed for %s", alert.Destination))
			continue
		}
		alerts[i].Delivered = true
	}
	return errors.Join(failures...)
}
