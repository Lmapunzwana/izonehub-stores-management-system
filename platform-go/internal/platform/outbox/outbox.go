// Package outbox queues emails in the database and delivers them from a worker with retries.
package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/izonehub/platform/internal/platform/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Message struct {
	ID, To, Subject, Text, HTML string
}

// Sender delivers one message.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// LogSender prints messages (development).
type LogSender struct{}

func (LogSender) Send(_ context.Context, m Message) error {
	slog.Info("EMAIL", "to", m.To, "subject", m.Subject, "text", m.Text)
	return nil
}

// ResendSender sends through the Resend HTTP API.
type ResendSender struct{ APIKey, From string }

func (s ResendSender) Send(ctx context.Context, m Message) error {
	payload := map[string]any{"from": s.From, "to": []string{m.To}, "subject": m.Subject, "text": m.Text}
	if m.HTML != "" {
		payload["html"] = m.HTML
	}
	b, _ := json.Marshal(payload)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("resend: status %d", resp.StatusCode)
	}
	return nil
}

// Enqueue stores an email. Priority 1 is for sign-in codes; dedupeKey (optional) makes it idempotent.
func Enqueue(ctx context.Context, q db.Querier, to, subject, text string, priority int, dedupeKey string) error {
	_, err := q.Exec(ctx, `INSERT INTO email_outbox (to_address, subject, body_text, priority, dedupe_key)
		VALUES ($1,$2,$3,$4,NULLIF($5,'')) ON CONFLICT (dedupe_key) DO NOTHING`, to, subject, text, priority, dedupeKey)
	return err
}

// Worker delivers due emails. Safe to run on several replicas (FOR UPDATE SKIP LOCKED).
func Worker(ctx context.Context, pool *pgxpool.Pool, s Sender, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		for n := 1; n > 0; {
			var err error
			if n, err = deliverBatch(ctx, pool, s); err != nil {
				slog.Error("outbox", "err", err)
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func deliverBatch(ctx context.Context, pool *pgxpool.Pool, s Sender) (int, error) {
	count := 0
	err := db.Tx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text, to_address, subject, body_text, COALESCE(body_html,''), attempts
			FROM email_outbox WHERE status='PENDING' AND next_attempt_at <= now()
			ORDER BY priority, next_attempt_at LIMIT 10 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return err
		}
		type item struct {
			m        Message
			attempts int
		}
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.m.ID, &it.m.To, &it.m.Subject, &it.m.Text, &it.m.HTML, &it.attempts); err != nil {
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		for _, it := range items {
			count++
			if serr := s.Send(ctx, it.m); serr != nil {
				next := time.Duration(1<<min(it.attempts, 6)) * 30 * time.Second
				status := "PENDING"
				if it.attempts+1 >= 8 {
					status = "FAILED"
				}
				if _, err := tx.Exec(ctx, `UPDATE email_outbox SET attempts=attempts+1, last_error=$2, status=$3, next_attempt_at=now()+$4::interval
					WHERE id=$1::uuid`, it.m.ID, serr.Error(), status, fmt.Sprintf("%d seconds", int(next.Seconds()))); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE email_outbox SET status='SENT', sent_at=now(), attempts=attempts+1 WHERE id=$1::uuid`, it.m.ID); err != nil {
				return err
			}
		}
		return nil
	})
	return count, err
}
