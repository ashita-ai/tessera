package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ashita-ai/tessera/internal/domain"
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
