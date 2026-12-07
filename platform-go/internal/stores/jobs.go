package stores

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/jackc/pgx/v5"
)

// RunJobs checks every five minutes which scheduled jobs are due. It is safe on any number of replicas: each job
// takes a database lock and records its last run, so it runs once however many servers are up.
func (s *Server) RunJobs(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		s.TickJobs(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) TickJobs(ctx context.Context, now time.Time) {
	if _, err := s.EscalateDiscrepancies(ctx, now); err != nil {
		slog.Error("job escalate_discrepancies", "err", err)
	}
	if _, err := s.FlagOverdueReceipts(ctx, now); err != nil {
		slog.Error("job flag_overdue_receipts", "err", err)
	}
}

// startJob takes the job's lock for this transaction and reports whether it should run.
func startJob(ctx context.Context, tx pgx.Tx, name string, due func(last *time.Time, lastDay *time.Time) bool) (bool, error) {
	var got bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, "job:"+name).Scan(&got); err != nil || !got {
		return false, err
	}
	var last, day *time.Time
	if err := tx.QueryRow(ctx, `SELECT (SELECT last_run_at FROM job_run WHERE job_name=$1), (SELECT last_run_day::timestamptz FROM job_run WHERE job_name=$1)`, name).Scan(&last, &day); err != nil {
		return false, err
	}
	return due(last, day), nil
}

func finishJob(ctx context.Context, tx pgx.Tx, name string, now time.Time, day string) error {
	var d any
	if day != "" {
		d = day
	}
	_, err := tx.Exec(ctx, `INSERT INTO job_run (job_name,last_run_at,last_run_day) VALUES ($1,$2,$3::date)
		ON CONFLICT (job_name) DO UPDATE SET last_run_at=EXCLUDED.last_run_at, last_run_day=EXCLUDED.last_run_day`, name, now, d)
	return err
}

// EscalateDiscrepancies (hourly) tells Central about discrepancies still open after 48 hours, once per discrepancy.
// The Java job re-sent a notice to every manager for every open discrepancy every hour.
func (s *Server) EscalateDiscrepancies(ctx context.Context, now time.Time) (int, error) {
	n := 0
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		run, err := startJob(ctx, tx, "escalate_discrepancies", func(last, _ *time.Time) bool { return last == nil || now.Sub(*last) >= 55*time.Minute })
		if err != nil || !run {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO discrepancy_escalation (discrepancy_id) SELECT id FROM discrepancy WHERE status='OPEN' AND created_at < $1::timestamptz - interval '48 hours' ON CONFLICT DO NOTHING`, now)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		if n > 0 {
			if err := notifyUsers(ctx, tx, centralManagers(ctx, tx, ""), "DISCREPANCY_OPENED", "Stores System — Discrepancies unresolved after 48 hours",
				fmt.Sprintf("%d discrepancy(ies) have been open for more than 48 hours.", n)); err != nil {
				return err
			}
		}
		return finishJob(ctx, tx, "escalate_discrepancies", now, "")
	})
	return n, err
}

// FlagOverdueReceipts (daily from 07:00 Harare, Monday to Saturday) marks expected receipts that are past their
// date as DELAYED and tells Central once, with a single summary.
func (s *Server) FlagOverdueReceipts(ctx context.Context, now time.Time) (int, error) {
	local := now.In(harare)
	if local.Hour() < 7 || local.Weekday() == time.Sunday {
		return 0, nil
	}
	today := local.Format("2006-01-02")
	n := 0
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		run, err := startJob(ctx, tx, "flag_overdue_receipts", func(_, day *time.Time) bool { return day == nil || day.UTC().Format("2006-01-02") < today })
		if err != nil || !run {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE expected_receipt SET status='DELAYED', version=version+1 WHERE status='AWAITING_GRN' AND expected_date < $1::date RETURNING id::text, supplier_name`, today)
		if err != nil {
			return err
		}
		var suppliers []string
		var idsList []string
		for rows.Next() {
			var id, sup string
			if err := rows.Scan(&id, &sup); err != nil {
				return err
			}
			idsList, suppliers = append(idsList, id), append(suppliers, sup)
		}
		rows.Close()
		n = len(idsList)
		for _, id := range idsList {
			if err := audit.Record(ctx, tx, "EXPECTED_RECEIPT", id, "MARKED_DELAYED", "SYSTEM", "AWAITING_GRN", "DELAYED", "Past its expected date"); err != nil {
				return err
			}
		}
		if n > 0 {
			if len(suppliers) > 5 {
				suppliers = append(suppliers[:5], "…")
			}
			if err := notifyUsers(ctx, tx, centralManagers(ctx, tx, ""), "EXPECTED_RECEIPT_OVERDUE", "Stores System — Expected receipts overdue",
				fmt.Sprintf("%d expected receipt(s) are overdue (%s).", n, strings.Join(suppliers, ", "))); err != nil {
				return err
			}
		}
		return finishJob(ctx, tx, "flag_overdue_receipts", now, today)
	})
	return n, err
}
