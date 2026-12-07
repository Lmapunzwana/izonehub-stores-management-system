package stores

import (
	"context"
	"fmt"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

// inv performs stock mutations. Every method is ONE guarded UPDATE: the condition and the change are evaluated
// atomically by the database, so concurrent requests cannot both pass a stale check (the Java version read,
// checked in memory, then wrote). The trg_inventory_ledger trigger records each change in stock_movement.
type inv struct{ tx pgx.Tx }

func positive(q decimal.Decimal) error {
	if !q.IsPositive() {
		return httpx.BadRequest("Quantity must be positive")
	}
	return nil
}

func (o inv) ensure(ctx context.Context, store, item string) error {
	_, err := o.tx.Exec(ctx, `INSERT INTO store_inventory (id, created_at, store_id, item_id, quantity_on_hand, quantity_in_transit,
		quantity_frozen, last_updated, quantity_damaged, quantity_reserved, quantity_consumed)
		VALUES (gen_random_uuid(), now(), $1::uuid, $2::uuid, 0,0,0, now(),0,0,0) ON CONFLICT (store_id, item_id) DO NOTHING`, store, item)
	return err
}

func (o inv) apply(ctx context.Context, store, item string, q decimal.Decimal, set, cond, what string) error {
	if err := positive(q); err != nil {
		return err
	}
	tag, err := o.tx.Exec(ctx, fmt.Sprintf(`UPDATE store_inventory SET %s, last_updated = now(), version = version + 1
		WHERE store_id = $1::uuid AND item_id = $2::uuid AND (%s)`, set, cond), store, item, q.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Unprocessable("%s", what)
	}
	return nil
}

func (o inv) Receive(ctx context.Context, store, item string, q decimal.Decimal) error {
	if err := o.ensure(ctx, store, item); err != nil {
		return err
	}
	return o.apply(ctx, store, item, q, "quantity_on_hand = quantity_on_hand + $3::numeric", "true", "")
}

func (o inv) ReceiveDamaged(ctx context.Context, store, item string, q decimal.Decimal) error {
	if err := o.ensure(ctx, store, item); err != nil {
		return err
	}
	return o.apply(ctx, store, item, q, "quantity_damaged = quantity_damaged + $3::numeric", "true", "")
}

// Consume removes available (on hand minus reserved) stock; Java allowed consuming reserved stock.
func (o inv) Consume(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q,
		"quantity_on_hand = quantity_on_hand - $3::numeric, quantity_consumed = quantity_consumed + $3::numeric",
		"quantity_on_hand - quantity_reserved >= $3::numeric", "Insufficient available stock to consume")
}

func (o inv) Reserve(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q, "quantity_reserved = quantity_reserved + $3::numeric",
		"quantity_on_hand - quantity_reserved >= $3::numeric", "Insufficient available stock")
}

func (o inv) Unreserve(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q, "quantity_reserved = quantity_reserved - $3::numeric",
		"quantity_reserved >= $3::numeric", "Insufficient reserved stock")
}

func (o inv) DispatchReserved(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q,
		"quantity_on_hand = quantity_on_hand - $3::numeric, quantity_reserved = quantity_reserved - $3::numeric, quantity_in_transit = quantity_in_transit + $3::numeric",
		"quantity_reserved >= $3::numeric AND quantity_on_hand >= $3::numeric", "Insufficient reserved stock to dispatch")
}

// CompleteTransit clears received goods from the sender's in-transit bucket. Java silently clamped at zero;
// here a shortfall is an error so inconsistent data surfaces instead of being hidden.
func (o inv) CompleteTransit(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q, "quantity_in_transit = quantity_in_transit - $3::numeric",
		"quantity_in_transit >= $3::numeric", "Insufficient in-transit stock recorded at the source store")
}

func (o inv) FreezeTransitVariance(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q,
		"quantity_in_transit = quantity_in_transit - $3::numeric, quantity_frozen = quantity_frozen + $3::numeric",
		"quantity_in_transit >= $3::numeric", "Insufficient in-transit stock to freeze")
}

func (o inv) FreezeGrnVariance(ctx context.Context, store, item string, q decimal.Decimal) error {
	if err := o.ensure(ctx, store, item); err != nil {
		return err
	}
	return o.apply(ctx, store, item, q, "quantity_frozen = quantity_frozen + $3::numeric", "true", "")
}

// reservation rows give traceability per request; rows for requests created by the Java app do not exist, so
// a missing row is not an error (the counter in store_inventory remains the source of truth).
func reserveRow(ctx context.Context, tx pgx.Tx, refID, store, item string, q decimal.Decimal) error {
	_, err := tx.Exec(ctx, `INSERT INTO reservation (store_id, item_id, ref_type, ref_id, quantity)
		VALUES ($1::uuid,$2::uuid,'MATERIAL_REQUEST',$3::uuid,$4::numeric) ON CONFLICT (ref_type, ref_id, store_id, item_id) DO NOTHING`,
		store, item, refID, q.String())
	return err
}

func releaseRow(ctx context.Context, tx pgx.Tx, refID, store, item string, q decimal.Decimal, consumed bool) error {
	final := "RELEASED"
	if consumed {
		final = "CONSUMED"
	}
	_, err := tx.Exec(ctx, `UPDATE reservation SET released_quantity = LEAST(quantity, released_quantity + $4::numeric),
		status = CASE WHEN released_quantity + $4::numeric >= quantity THEN $5 ELSE status END, updated_at = now()
		WHERE ref_type='MATERIAL_REQUEST' AND ref_id=$1::uuid AND store_id=$2::uuid AND item_id=$3::uuid`,
		refID, store, item, q.String(), final)
	return err
}

// Issue takes available stock out of usable stock into the in-transit bucket (issued to a project, or on its way
// back to the central store). It is the Java `dispatch`: on hand falls, in transit rises, and reserved stock is protected.
func (o inv) Issue(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q, "quantity_on_hand = quantity_on_hand - $3::numeric, quantity_in_transit = quantity_in_transit + $3::numeric",
		"quantity_on_hand - quantity_reserved >= $3::numeric", "Insufficient available stock")
}

// ReturnFromTransit brings issued stock back: out of in transit, into usable (serviceable) or damaged (unserviceable).
func (o inv) ReturnFromTransit(ctx context.Context, store, item string, q decimal.Decimal, serviceable bool) error {
	target := "quantity_damaged = quantity_damaged + $3::numeric"
	if serviceable {
		target = "quantity_on_hand = quantity_on_hand + $3::numeric"
	}
	return o.apply(ctx, store, item, q, "quantity_in_transit = quantity_in_transit - $3::numeric, "+target,
		"quantity_in_transit >= $3::numeric", "Insufficient issued stock recorded as outstanding at this store")
}

// WriteOffTransit turns issued-and-not-returned stock into consumed stock.
func (o inv) WriteOffTransit(ctx context.Context, store, item string, q decimal.Decimal) error {
	return o.apply(ctx, store, item, q, "quantity_in_transit = quantity_in_transit - $3::numeric, quantity_consumed = quantity_consumed + $3::numeric",
		"quantity_in_transit >= $3::numeric", "Insufficient issued stock recorded as outstanding at this store")
}

// ReleaseFrozen settles frozen stock: recovered units become usable, otherwise they are written off.
func (o inv) ReleaseFrozen(ctx context.Context, store, item string, q decimal.Decimal, recovered bool) error {
	set := "quantity_frozen = quantity_frozen - $3::numeric"
	if recovered {
		set += ", quantity_on_hand = quantity_on_hand + $3::numeric"
	}
	return o.apply(ctx, store, item, q, set, "quantity_frozen >= $3::numeric", "Insufficient frozen stock to release")
}

// AdjustDelta applies a signed correction to usable stock and never lets it fall below what is reserved.
func (o inv) AdjustDelta(ctx context.Context, store, item string, delta decimal.Decimal) error {
	if delta.IsZero() {
		return httpx.BadRequest("The adjustment changes nothing")
	}
	if err := o.ensure(ctx, store, item); err != nil {
		return err
	}
	tag, err := o.tx.Exec(ctx, `UPDATE store_inventory SET quantity_on_hand = quantity_on_hand + $3::numeric, last_updated = now(), version = version + 1
		WHERE store_id = $1::uuid AND item_id = $2::uuid AND quantity_on_hand + $3::numeric >= quantity_reserved AND quantity_on_hand + $3::numeric >= 0`, store, item, delta.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Unprocessable("The adjustment would take usable stock below zero or below the quantity reserved for requests")
	}
	return nil
}
