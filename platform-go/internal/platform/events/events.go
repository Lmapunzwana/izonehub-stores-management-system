// Package events writes domain events to the outbox table in the caller's transaction.
package events

import (
	"context"
	"encoding/json"

	"github.com/izonehub/platform/internal/platform/db"
)

func Publish(ctx context.Context, q db.Querier, typ, aggregateType, aggregateID string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO domain_event (type, aggregate_type, aggregate_id, payload) VALUES ($1,$2,$3::uuid,$4::jsonb)`,
		typ, aggregateType, aggregateID, string(b))
	return err
}
