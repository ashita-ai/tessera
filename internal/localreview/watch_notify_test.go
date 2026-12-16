package localreview

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestWatchPreviewRanksWithinEachDestinationBeforeTruncation(t *testing.T) {
	var preview WatchPreview
	add := func(destination, key, signal, reason string) {
		preview.Results = append(preview.Results, WatchResult{Status: "changed", Signal: signal, Reasons: []string{reason}, Watch: OperationWatch{Destination: destination, Operation: "GET /" + key, Service: "shop"}})
	}
	for i := 0; i < 95; i++ {
		add("shop", "noise", "source_hint", "REGISTRATION_FILE_EDITED")
	}
	add("shop", "stable-first", "contract_change", "RESPONSE_FIELD_ADDED")
	add("other", "private", "breaking_contract", "OPERATION_REMOVED")
	add("shop", "stable-second", "new_registration", "REGISTRATION_ADDED")
	add("shop", "legacy", "missing_registration", "REGISTRATION_MISSING")
	add("shop", "orders", "breaking_contract", "RESPONSE_FIELD_REMOVED")
	original := slices.Clone(preview.Results)
	first := watchMessages(preview)
	if !reflect.DeepEqual(original, preview.Results) || !reflect.DeepEqual(first, watchMessages(preview)) {
		t.Fatal("preview changed the rule order or was unstable")
	}
	if len(first) != 2 || first[0].Destination != "other" || first[1].Destination != "shop" || strings.Contains(first[0].Text, "orders") || !strings.Contains(first[0].Text, "private") {
		t.Fatal(first)
	}
	text := first[1].Text
	if strings.Contains(text, "private") || len(text) > 3000 || !strings.Contains(text, "more in the watch report") {
		t.Fatal(text)
	}
	last := -1
	for _, want := range []string{"GET /orders", "Contract break", "GET /legacy", "GET /stable-first", "GET /stable-second", "GET /noise", "Source hint"} {
		at := strings.Index(text, want)
		if at <= last {
			t.Fatalf("missing or out of order %q: %s", want, text)
		}
		last = at
	}
}

func TestWatchPreviewCountsOmittedHighPriorityResults(t *testing.T) {
	var preview WatchPreview
	for i := 0; i < 100; i++ {
		signal := "breaking_contract"
		if i < 2 {
			signal = "missing_registration"
		}
		preview.Results = append(preview.Results, WatchResult{Status: "changed", Signal: signal, Reasons: []string{"RESPONSE_FIELD_REMOVED"}, Watch: OperationWatch{Destination: "team", Operation: "GET /" + strings.Repeat("界", 150), Service: "store"}})
	}
	alerts := watchMessages(preview)
	if len(alerts) != 1 {
		t.Fatal(alerts)
	}
	text := alerts[0].Text
	visible := strings.Count(text, "GET /")
	if visible == 0 || len(text) > 3000 || !strings.Contains(text, fmt.Sprintf("%d more in the watch report · Remaining contract breaks %d · Missing registrations 2", 100-visible, 98-visible)) {
		t.Fatal(text)
	}
}
