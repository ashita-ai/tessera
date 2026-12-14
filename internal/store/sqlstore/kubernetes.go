package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// Refresh routing identities in the same transaction as inferred callers.
func (s *SQLStore) insertKubernetesBindings(ctx context.Context, tx *sql.Tx, namespaces map[string]bool, serviceIDs map[domain.KubernetesResource]string) error {
	if len(serviceIDs) > 0 {
		stmt, err := tx.PrepareContext(ctx, s.rebind("INSERT INTO kubernetes_bindings (namespace, kind, name, service_id) VALUES (?, ?, ?, ?)"))
		if err != nil {
			return err
		}
		defer stmt.Close()
		for key, id := range serviceIDs {
			if key.Namespace == "" || (namespaces != nil && !namespaces[key.Namespace]) || key.Kind == "" || key.Name == "" {
				return fmt.Errorf("invalid Kubernetes resource in namespace %q", key.Namespace)
			}
			if _, err := stmt.ExecContext(ctx, key.Namespace, key.Kind, key.Name, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// A repository only asserts a Service name within its namespace. Multiple
// checkouts must agree and a completed cluster import takes precedence,
// including when it removed the last Service in a namespace.
const resolvedBindings = `SELECT namespace, kind, name, service_id FROM kubernetes_bindings
 UNION ALL
 SELECT r.namespace, 'Service', r.name, MIN(r.service_id)
 FROM repo_service_bindings r
 WHERE NOT EXISTS (SELECT 1 FROM kubernetes_discovery_scopes k WHERE k.namespace IN ('', r.namespace))
 GROUP BY r.namespace, r.name HAVING MIN(r.service_id) = MAX(r.service_id)`

func (s *SQLStore) replaceRepoBindings(ctx context.Context, snapshot store.DiscoverySnapshot) error {
	if _, err := s.db.ExecContext(ctx, s.rebind("DELETE FROM repo_service_bindings WHERE origin = ?"), snapshot.Origin); err != nil {
		return err
	}
	q := s.rebind("INSERT INTO repo_service_bindings(origin,namespace,name,service_id) VALUES (?,?,?,?)")
	for key, id := range snapshot.Bindings {
		if key.Kind != "Service" || key.Namespace == "" || key.Name == "" || id == "" {
			return fmt.Errorf("invalid repository Service binding")
		}
		if _, err := s.db.ExecContext(ctx, q, snapshot.Origin, key.Namespace, key.Name, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLStore) GetKubernetesBinding(ctx context.Context, resource domain.KubernetesResource) (*domain.KubernetesBinding, error) {
	q := s.rebind(`SELECT s.id, s.kind
		FROM (` + resolvedBindings + `) b JOIN services s ON s.id = b.service_id
		WHERE b.namespace = ? AND b.kind = ? AND b.name = ? AND s.deleted_at IS NULL`)
	var binding domain.KubernetesBinding
	err := s.db.QueryRowContext(ctx, q, resource.Namespace, resource.Kind, resource.Name).Scan(&binding.ID, &binding.Kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NotFound("kubernetes resource", resource.Name)
	}
	if err != nil {
		return nil, err
	}
	return &binding, nil
}
