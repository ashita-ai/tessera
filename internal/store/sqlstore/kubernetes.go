package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
)

// ReplaceKubernetesBindings swaps the DNS and workload names from one completed
// import. Empty namespace means an all-namespaces scan. Old traffic and service
// IDs remain intact when a Service selector changes.
func (s *SQLStore) ReplaceKubernetesBindings(ctx context.Context, namespace string, serviceIDs map[domain.KubernetesResource]string) error {
	if s.db != s.pool {
		return fmt.Errorf("cannot refresh Kubernetes identities inside a service transaction")
	}
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.dialect == DialectPostgres {
		// Prevent overlapping all-namespace and scoped refreshes from mixing.
		if _, err := tx.ExecContext(ctx, "LOCK TABLE kubernetes_bindings IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, s.rebind("DELETE FROM kubernetes_bindings WHERE ? = '' OR namespace = ?"), namespace, namespace); err != nil {
		return err
	}
	if len(serviceIDs) > 0 {
		stmt, err := tx.PrepareContext(ctx, s.rebind("INSERT INTO kubernetes_bindings (namespace, kind, name, service_id) VALUES (?, ?, ?, ?)"))
		if err != nil {
			return err
		}
		defer stmt.Close()
		for key, id := range serviceIDs {
			if key.Namespace == "" || (namespace != "" && key.Namespace != namespace) || key.Kind == "" || key.Name == "" {
				return fmt.Errorf("invalid Kubernetes resource in namespace %q", namespace)
			}
			if _, err := stmt.ExecContext(ctx, key.Namespace, key.Kind, key.Name, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *SQLStore) GetKubernetesBinding(ctx context.Context, resource domain.KubernetesResource) (*domain.KubernetesBinding, error) {
	q := s.rebind(`SELECT s.id, s.kind
		FROM kubernetes_bindings b JOIN services s ON s.id = b.service_id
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
