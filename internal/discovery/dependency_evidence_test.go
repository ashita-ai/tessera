package discovery_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestRuntimeNeedsDoNotInventCodeEvidence(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "compose.yaml"), `services:
  worker:
    build: ./worker
    depends_on: [archive, inbox, redis, directory]
  archive:
    image: postgres:16
  inbox:
    image: rabbitmq:3
  redis:
    image: redis:7
  directory:
    build: ./directory
`)
	mustWriteFile(t, filepath.Join(root, "worker", "tessera.yaml"), `service: worker
dependencies:
  - service: directory
    operations: ["GET /users", "GET /groups"]
    used_fields: [id]
`)
	mustWriteFile(t, filepath.Join(root, "worker", "main.go"), `package main
import "os"
func main() { _ = os.Getenv("REDIS_URL") }
`)
	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var needs *domain.RuntimeNeeds
	for _, s := range res.Services {
		if s.Name == "worker" {
			needs = s.RuntimeNeeds
		}
	}
	if needs == nil || !slices.Equal(needs.Databases, []string{"archive", "redis"}) || !slices.Equal(needs.Queues, []string{"inbox"}) {
		t.Fatalf("lost runtime requirements: %+v", needs)
	}
	var evidence []string
	for _, d := range res.Dependencies {
		if d.Consumer != "worker" {
			continue
		}
		if d.Source == "tessera.yaml" && (d.Evidence != "worker/tessera.yaml" || !slices.Equal(d.UsedFields, []string{"id"})) {
			t.Errorf("lost manifest evidence: %+v", d)
		}
		evidence = append(evidence, d.Producer+" "+d.Source+" "+d.OperationKey)
	}
	slices.Sort(evidence)
	want := []string{
		"archive docker-compose:depends_on *",
		"directory docker-compose:depends_on *",
		"directory tessera.yaml GET /groups",
		"directory tessera.yaml GET /users",
		"inbox docker-compose:depends_on *",
		"redis code:database *",
		"redis docker-compose:depends_on *",
	}
	if !slices.Equal(evidence, want) {
		t.Errorf("evidence = %q, want %q", evidence, want)
	}
}

func TestDriverEvidenceCannotChooseBetweenInstances(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "compose.yaml"), `services:
  worker: {build: ./worker, depends_on: [db-light]}
  db: {image: postgres:16}
  db-light: {image: postgres:17}
  kafka: {image: apache/kafka:latest}
  other: {image: apache/kafka:latest}
`)
	mustWriteFile(t, filepath.Join(root, "worker", "main.go"), `package main
import "os"
func main() {
  _ = os.Getenv("PGHOST")
  _ = os.Getenv("KAFKA_BROKERS")
}
`)
	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var needs *domain.RuntimeNeeds
	for _, svc := range res.Services {
		if svc.Name == "worker" {
			needs = svc.RuntimeNeeds
		}
		if svc.Name == "postgres" {
			t.Fatal("invented a third database")
		}
	}
	if needs == nil || !slices.Contains(needs.Databases, "postgres") || !slices.Contains(needs.Queues, "kafka") {
		t.Fatalf("lost runtime needs %+v", needs)
	}
	if len(res.Dependencies) != 1 || res.Dependencies[0].Producer != "db-light" || res.Dependencies[0].Source != "docker-compose:depends_on" {
		t.Fatalf("ambiguous driver attributed to an instance: %+v", res.Dependencies)
	}
}
