package discovery

import (
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestDependencySiteOnlyCopiesSourceLocations(t *testing.T) {
	for _, tc := range []struct {
		source, evidence string
		allowed          bool
	}{
		{"code:http", "src/订单 [id]/client.ts:9", true},
		{"code:grpc", "client.go:1", true},
		{"code:env", "src/web/app.py:61", true},
		{"code:database", "src/Db.java:12", true},
		{"code:database", "database dependency: mysql", false},
		{"code:env", "env:API_KEY", false},
		{"code:env", "postgres://user:pass@orders/file.py:22", false},
		{"code:http", "https://user@host/file.go:12", false},
		{"code:http", "/tmp/client.go:5", false},
		{"code:grpc", "../parent/old.go:1", false},
		{"code:env", "app.py:5\n", false},
		{"code:env", "src/config.yaml:10", false},
		{"code:env", "settings.py:0", false},
		{"kubernetes:env", "app.py:55", false},
	} {
		got := dependencySite(domain.InferredDepInfo{Source: tc.source, OperationKey: "*", Evidence: tc.evidence})
		if tc.allowed && got != tc.evidence || !tc.allowed && got != "" {
			t.Errorf("unexpected site %q for %+v", got, tc)
		}
	}
}
