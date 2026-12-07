package stores

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// notifyUsers writes in-app notifications and queues an email for each recipient, in the caller's transaction.
func notifyUsers(ctx context.Context, tx pgx.Tx, userIDs []string, typ, subject, body string) error {
	if len(userIDs) == 0 {
		return nil
	}
	if len(body) > 1000 {
		body = body[:1000]
	}
	if _, err := tx.Exec(ctx, `INSERT INTO notification (id, created_at, user_id, type, message, read)
		SELECT gen_random_uuid(), now(), u.id, $2, $3, false FROM app_users u WHERE u.id = ANY($1::uuid[]) AND u.active`, userIDs, typ, body); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO email_outbox (to_address, subject, body_text, priority)
		SELECT email, $2, $3, 5 FROM app_users WHERE id = ANY($1::uuid[]) AND active`, userIDs, subject, body)
	return err
}

func storeManager(ctx context.Context, tx pgx.Tx, storeID string) []string {
	var id *string
	_ = tx.QueryRow(ctx, `SELECT manager_id::text FROM store WHERE id=$1::uuid`, storeID).Scan(&id)
	if id == nil {
		return nil
	}
	return []string{*id}
}

func centralManagers(ctx context.Context, tx pgx.Tx, exclude string) []string {
	rows, err := tx.Query(ctx, `SELECT DISTINCT g.user_id::text FROM access_grant g JOIN app_users u ON u.id=g.user_id AND u.active
		WHERE g.module='stores' AND g.role='CENTRAL_STORE_MANAGER' AND g.user_id::text <> $1`, exclude)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

func trim(s string) string { return strings.TrimSpace(s) }
