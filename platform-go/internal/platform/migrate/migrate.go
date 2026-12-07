// Package migrate applies embedded SQL migrations. Versions up to BaselineVersion are the legacy Flyway
// schema: they are applied only to an empty database and are otherwise recorded as already present.
package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
)

const BaselineVersion = 26

var nameRe = regexp.MustCompile(`^V(\d+)__(.+)\.sql$`)

type migration struct {
	version int
	name    string
	file    string
}

func Run(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(727274)`); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock(727274)`) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS go_schema_migrations (
		version INT PRIMARY KEY, name TEXT NOT NULL, applied_at TIMESTAMPTZ NOT NULL DEFAULT now(), baseline BOOLEAN NOT NULL DEFAULT false)`); err != nil {
		return err
	}
	var legacyPresent bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.store') IS NOT NULL`).Scan(&legacyPresent); err != nil {
		return err
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return err
	}
	var ms []migration
	for _, e := range entries {
		if m := nameRe.FindStringSubmatch(e.Name()); m != nil {
			v, _ := strconv.Atoi(m[1])
			ms = append(ms, migration{v, m[2], e.Name()})
		}
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })

	for _, m := range ms {
		var done bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM go_schema_migrations WHERE version=$1)`, m.version).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		if m.version <= BaselineVersion && legacyPresent {
			if _, err := conn.Exec(ctx, `INSERT INTO go_schema_migrations(version,name,baseline) VALUES($1,$2,true)`, m.version, m.name); err != nil {
				return err
			}
			continue
		}
		sql, err := fs.ReadFile(fsys, m.file)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return fmt.Errorf("migration %s: %w", m.file, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO go_schema_migrations(version,name) VALUES($1,$2)`, m.version, m.name); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		slog.Info("migration applied", "version", m.version, "name", m.name)
	}
	return nil
}
