package localreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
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
	case "JSON_STRICT_ADDITION":
		title = "An older strict reader can reject a new JSON key. Test the reader before sending it."
	case "GO_RESPONSE_READER_FIRST":
		title = "New client read. Test the updated client against the previous server."
	case "GO_RESPONSE_TYPE_CHANGED":
		title = "Go response value changed JSON type. Test both rollout orders."
	case "GO_RESPONSE_KEY_MADE_OPTIONAL":
		title = "Go response can omit this key. Check zero values."
	case "GO_RESPONSE_KEY_REMOVED":
		title = "Go response key disappeared. Test the previous client."
	case "REGISTRATION_MISSING":
		title = "HTTP registration disappeared. Check the caller before deploying."
	case "NEW_SDK_ROUTE":
		title = "Updated SDK request matches a new registration. Check usage and test against the previous server."
	case "NEW_ROUTE_CALL":
		title = "Updated client calls a newly registered route. Test against the previous server."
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

// A destination can have a hundred watches but only one short message.
// Keep the report in rule order and rank a separate list for each recipient.
func alertPriority(signal string) int {
	switch signal {
	case "breaking_contract":
		return 0
	case "missing_registration":
		return 1
	case "contract_change", "new_registration":
		return 2
	default:
		return 3
	}
}

func alertItem(r WatchResult) string {
	item := alertLine(r.Watch.Service+" · "+r.Watch.Operation, 240)
	if len(r.Reasons) > 0 {
		prefix := ""
		switch r.Signal {
		case "breaking_contract":
			prefix = "Contract break · "
		case "source_hint":
			prefix = "Source hint · "
		}
		item += "\n" + prefix + alertLine(alertReason(r.Reasons[0]), 260)
	}
	if len(r.Reasons) > 1 {
		item += fmt.Sprintf(" (+%d more)", len(r.Reasons)-1)
	}
	if len(r.Callers) > 0 {
		item += "\nCallers in source · " + alertLine(strings.Join(r.Callers, ", "), 180)
	}
	return item
}

func omittedAlerts(rest []WatchResult) string {
	breaks, missing := 0, 0
	for _, r := range rest {
		switch r.Signal {
		case "breaking_contract":
			breaks++
		case "missing_registration":
			missing++
		}
	}
	summary := fmt.Sprintf("\n%d more in the watch report", len(rest))
	if breaks > 0 || missing > 0 {
		summary += fmt.Sprintf(" · Remaining contract breaks %d · Missing registrations %d", breaks, missing)
	}
	return summary
}

func watchMessages(p WatchPreview) []WatchNotification {
	groups := map[string][]WatchResult{}
	var destinations []string
	for _, r := range p.Results {
		if r.Status != "changed" {
			continue
		}
		dst := r.Watch.Destination
		if len(groups[dst]) == 0 {
			destinations = append(destinations, dst)
		}
		groups[dst] = append(groups[dst], r)
	}
	slices.Sort(destinations)
	alerts := make([]WatchNotification, 0, len(destinations))
	target := "working tree"
	if p.HeadCommit != "" {
		target = fmt.Sprintf("%.12s", p.HeadCommit)
	}
	for _, dst := range destinations {
		items := groups[dst]
		slices.SortStableFunc(items, func(a, b WatchResult) int {
			return cmp.Compare(alertPriority(a.Signal), alertPriority(b.Signal))
		})
		heading := "1 watched operation flagged"
		if len(items) > 1 {
			heading = fmt.Sprintf("%d watched operations flagged", len(items))
		}
		text := fmt.Sprintf("Tessera · %s\n%.12s → %s", heading, p.BaseCommit, target)
		for i, result := range items {
			item := alertItem(result)
			if len(text)+len(item) > 2800 {
				text += omittedAlerts(items[i:])
				break
			}
			text += "\n\n" + item
		}
		alerts = append(alerts, WatchNotification{Destination: dst, Text: text})
	}
	return alerts
}

var slackIncoming = regexp.MustCompile(`^https://hooks\.slack\.com/services/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+$`)

func deliverWatchSlack(ctx context.Context, hook, text string) error {
	dispatcher := notify.NewDispatcher(nil, "", []string{"hooks.slack.com"}, false)
	return dispatcher.Deliver(ctx, domain.WebhookConfig{URL: hook, Kind: "slack"}, notify.Event{Type: "operation.changed", Summary: text})
}

// SendSlackAlerts delivers matching watch notifications to Slack incoming webhooks
// configured via TESSERA_SLACK_<DESTINATION> environment variables.
func SendSlackAlerts(ctx context.Context, alerts []WatchNotification) error {
	return sendWatchAlerts(ctx, alerts, os.LookupEnv, deliverWatchSlack)
}

// Validate every destination before sending. Never include the webhook or
// transport error in output. HTTP errors can echo secret URL paths.
func sendWatchAlerts(ctx context.Context, alerts []WatchNotification, lookup func(string) (string, bool), send func(context.Context, string, string) error) error {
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
