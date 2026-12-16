package discovery

import (
	"testing"
	"testing/fstest"
)

func TestJavaRouteSpans(t *testing.T) {
	const ctrl = `package com.acme.ledger;

import org.springframework.web.bind.annotation.*;

@RestController
@RequestMapping("/api/v1")
public class BalanceController {
    private final BalanceStore store;

    @PreAuthorize("hasRole('USER')")
    @GetMapping("/balances/{id}")
    @ResponseBody
    public Balance getBalance(@PathVariable String id) {
        String note = "brace } inside string";
        /* comment with { and } */
        if (id == null) {
            return null;
        }
        return store.find(id);
    }

    @PostMapping(value = {"/balances", "/accounts"})
    public Balance createBalance(@RequestBody Balance req) {
        return store.save(req);
    }
}
`
	tree := fstest.MapFS{
		"src/main/java/com/acme/ledger/BalanceController.java": {Data: []byte(ctrl)},
		"src/test/java/com/acme/ledger/BalanceControllerTest.java": {
			Data: []byte(ctrl),
		},
	}
	getLoc := "src/main/java/com/acme/ledger/BalanceController.java:11"
	postLoc := "src/main/java/com/acme/ledger/BalanceController.java:22"
	testLoc := "src/test/java/com/acme/ledger/BalanceControllerTest.java:11"

	got := JavaRouteSpans(tree, []string{getLoc, postLoc, testLoc, "invalid:0", "../escape.java:1"})
	if len(got) != 2 {
		t.Fatalf("expected 2 spans, got %+v", got)
	}
	wantGet := HandlerSpan{
		File:  "src/main/java/com/acme/ledger/BalanceController.java",
		Name:  "getBalance",
		Start: 10, // starts at first stacked annotation @PreAuthorize
		End:   20,
	}
	if got[getLoc] != wantGet {
		t.Errorf("GET span: got %+v, want %+v", got[getLoc], wantGet)
	}
	wantPost := HandlerSpan{
		File:  "src/main/java/com/acme/ledger/BalanceController.java",
		Name:  "createBalance",
		Start: 22,
		End:   25,
	}
	if got[postLoc] != wantPost {
		t.Errorf("POST span: got %+v, want %+v", got[postLoc], wantPost)
	}
	if _, ok := got[testLoc]; ok {
		t.Errorf("test file should be excluded: %+v", got[testLoc])
	}
}
