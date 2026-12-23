package repositorystore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ListNonClosedCanonicalLifecycles returns persisted canonical lifecycle values for to-dos whose
// lifecycle column is populated and neither "closed" nor "cancelled" (for example "delivered",
// "open", or "someday"). Callers combine this with legacy closed-for-good checks so lightweight
// recounts never prune non-closed canonical rows as cold history.
func (d *Store) ListNonClosedCanonicalLifecycles(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, lifecycle FROM todos WHERE lifecycle IS NOT NULL AND lifecycle <> '' AND lifecycle NOT IN ('closed', 'cancelled')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, lifecycle string
			if err := rows.Scan(&id, &lifecycle); err != nil {
				return err
			}
			out[id] = lifecycle
		}
		return rows.Err()
	})
	return out, err
}
