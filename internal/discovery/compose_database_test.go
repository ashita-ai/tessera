package discovery_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestComposeCustomDatabaseEvidence(t *testing.T) {
	const stack = `services:
  orders:
    build: ./orders
    environment: {MONGO_HOST: "records-db:27017"}
  records-db:
    image: registry.example:5000/team/records-db:stable
  accounting:
    image: example/accounting
  ledger-database:
    image: example/ledger-database:latest
    environment:
      - MYSQL_DATABASE=ledger
      - MYSQL_ROOT_PASSWORD=private-value
`
	r := markerApps(t, map[string]string{"compose.yaml": stack})
	checkMarkerNames(t, r, "accounting", "orders")
	var databases []string
	for _, s := range r.Services {
		if s.Kind == domain.NodeDatabase {
			databases = append(databases, s.Name)
		}
	}
	if !slices.Equal(databases, []string{"ledger-database", "records-db"}) || len(r.Services) != 4 {
		t.Fatalf("got database names %v in %+v", databases, r.Services)
	}
	if len(r.Dependencies) != 1 || r.Dependencies[0].Consumer != "orders" || r.Dependencies[0].Producer != "records-db" ||
		r.Dependencies[0].Source != "docker-compose:env" {
		t.Fatalf("only the declared client endpoint should generate a dependency: %+v", r.Dependencies)
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "private-value") {
		t.Fatalf("configuration value leaked or response could not be marshaled: %v", err)
	}
}

func TestComposeCustomDatabaseNeedsAgreement(t *testing.T) {
	const endpoint = "MONGO_HOST=records-db:27017"
	const stack = `services:
  client:
    image: example/client
    environment: [MONGO_HOST=records-db:27017]
  records-db:
    image: example/records-db
`
	for _, tc := range []struct {
		name, replace, with, path, extra string
	}{
		{"no hints", endpoint, "", "", ""},
		{"ordinary app port", endpoint, "MONGO_HOST=records-db:8080", "", ""},
		{"generic address", "MONGO_HOST", "APP_HOST", "", ""},
		{"remote address", endpoint, "MONGO_HOST=records-db.example.com:27017", "", ""},
		{"other image", "example/records-db", "example/adapter", "", ""},
		{"local build", "image: example/records-db", "image: example/records-db\n    build: ./app", "", ""},
		{"explicit project", "", "", "services/records-db/tessera.yaml", "service: records-db"},
		{"local code", "", "", "services/records-db/index.js", "app.get('/books',handler)"},
		{"unrelated stack", endpoint, "", "other/compose.yaml", "services: {client: {image: example/client, environment: [MONGO_HOST=records-db:27017]}}"},
		{"conflicting image", "", "", "compose.override.yaml", "services: {records-db: {image: example/adapter}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"compose.yaml": strings.Replace(stack, tc.replace, tc.with, 1)}
			if tc.path != "" {
				files[tc.path] = tc.extra
			}
			checkMarkerNames(t, markerApps(t, files), "client", "records-db")
		})
	}
}
