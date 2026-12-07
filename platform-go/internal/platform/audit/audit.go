// Package audit writes audit_log rows inside the caller's transaction.
package audit

import (
	"context"

	"github.com/izonehub/platform/internal/platform/db"
)

// Record inserts an audit row; call it with the business transaction so both commit or neither does.
func Record(ctx context.Context, q db.Querier, entityType, entityID, action, actor, oldState, newState, description string) error {
	_, err := q.Exec(ctx, `INSERT INTO audit_log (id, entity_type, entity_id, action, old_state, new_state, performed_by, performed_at, description)
		VALUES (gen_random_uuid(), $1, $2, $3, NULLIF($4,''), NULLIF($5,''), $6, now(), $7)`,
		entityType, entityID, action, oldState, newState, actor, description)
	return err
}
