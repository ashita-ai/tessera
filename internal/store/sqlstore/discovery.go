package sqlstore

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// ReplaceDiscovery swaps a completed scan's evidence atomically. A dependency
// has one public row, even when several checkouts or a cluster all found it.
func (s *SQLStore) ReplaceDiscovery(ctx context.Context, snapshot store.DiscoverySnapshot) error {
	if s.db != s.pool || snapshot.Origin == "" {
		return fmt.Errorf("discovery requires an origin and a separate transaction")
	}
	if snapshot.Origin != store.KubernetesOrigin && snapshot.Namespaces != nil {
		return fmt.Errorf("repository discovery must replace its entire scope")
	}
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.dialect == DialectPostgres {
		// Different origins may share edges. Serialize writers without
		// blocking topology readers or ingestion of independent OTLP rows.
		if _, err := tx.ExecContext(ctx, "LOCK TABLE static_dependency_origins IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	scoped := *s
	scoped.db = tx
	scopes := []string{""}
	if snapshot.Namespaces != nil {
		scopes = slices.Sorted(maps.Keys(snapshot.Namespaces))
	}
	removed := map[string]bool{}
	for _, ns := range scopes {
		if snapshot.Namespaces != nil && ns == "" {
			return fmt.Errorf("empty Kubernetes namespace")
		}
		if err := scoped.removeOrigin(ctx, snapshot.Origin, ns, removed); err != nil {
			return err
		}
	}
	namespaces := map[string]string{}
	if snapshot.Origin == store.KubernetesOrigin {
		if err := s.insertKubernetesBindings(ctx, tx, snapshot.Namespaces, snapshot.Bindings); err != nil {
			return err
		}
		for key, id := range snapshot.Bindings {
			namespaces[id] = key.Namespace
		}
	} else if err := scoped.replaceRepoBindings(ctx, snapshot); err != nil {
		return err
	}

	q := s.rebind(`INSERT INTO static_dependency_origins
		(dependency_id, origin, namespace, call_site, confidence) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(dependency_id, origin, namespace) DO UPDATE
		SET call_site = excluded.call_site, confidence = excluded.confidence`)
	for _, dep := range snapshot.Dependencies {
		ns := namespaces[dep.ConsumerServiceID]
		if dep.Source != domain.SourceStatic || (snapshot.Origin == store.KubernetesOrigin && ns == "") {
			return fmt.Errorf("invalid inferred dependency in discovery snapshot")
		}
		if err := scoped.UpsertDependency(ctx, &dep); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, q, dep.ID, snapshot.Origin, ns, dep.CallSite, dep.Confidence); err != nil {
			return err
		}
		delete(removed, dep.ID)
	}
	for id := range removed {
		if err := scoped.restoreOrigin(ctx, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Remove only records that this importer previously claimed. Older databases
// may also contain static rows without provenance. Never sweep those globally.
func (s *SQLStore) removeOrigin(ctx context.Context, origin, namespace string, removed map[string]bool) error {
	if origin == store.KubernetesOrigin {
		// Completing even an empty cluster import retires repository fallback.
		if _, err := s.db.ExecContext(ctx, s.rebind("INSERT INTO kubernetes_discovery_scopes(namespace) VALUES (?) ON CONFLICT DO NOTHING"), namespace); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, s.rebind("DELETE FROM kubernetes_bindings WHERE ? = '' OR namespace = ?"), namespace, namespace); err != nil {
			return err
		}
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`DELETE FROM static_dependency_origins
		WHERE origin = ? AND (? = '' OR namespace = ?) RETURNING dependency_id`), origin, namespace, namespace)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		removed[id] = true
	}
	return rows.Err()
}

// Preserve the original dependency ID and report a remaining call site when
// another source still observes the edge.
func (s *SQLStore) restoreOrigin(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM service_dependencies
		WHERE id = ? AND source = 'static'
		AND NOT EXISTS (SELECT 1 FROM static_dependency_origins WHERE dependency_id = ?)`), id, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.rebind(`UPDATE service_dependencies
		SET (call_site, confidence) = (SELECT call_site, confidence FROM static_dependency_origins
			WHERE dependency_id = ? ORDER BY confidence DESC, origin, namespace LIMIT 1)
		WHERE id = ? AND source = 'static'`), id, id)
	return err
}
