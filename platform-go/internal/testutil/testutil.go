// Package testutil builds throw-away databases and tokens for integration tests.
package testutil

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/migrate"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewBareDB creates an isolated EMPTY database (no migrations) and returns a pool.
func NewBareDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	ap, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("t_%d_%s", time.Now().UnixNano()%1e9, ids.Digits(4))
	if _, err := ap.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	cfg := ap.Config().ConnConfig
	pool, err := db.Open(ctx, fmt.Sprintf("postgres://%s@%s:%d/%s", cfg.User, cfg.Host, cfg.Port, name), 40)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = ap.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		ap.Close()
	})
	return pool
}

// NewDB creates an isolated database with every migration applied (Set TEST_DATABASE_URL; skipped when unset).
func NewDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := NewBareDB(t)
	if err := migrate.Run(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Signer returns a fresh signer and a verifier for it.
func Signer(t *testing.T) (*security.Signer, security.Verifier) {
	s, err := security.NewSigner("", "test")
	if err != nil {
		t.Fatal(err)
	}
	return s, security.LocalVerifier{S: s}
}

// Token mints an access token for sub with the given grants.
func Token(t *testing.T, s *security.Signer, sub, email string, tv int, grants ...security.Grant) string {
	now := time.Now()
	tok, err := s.Sign(&security.Claims{Sub: sub, SID: ids.NewUUID(), Email: email, Name: email, Grants: grants, TV: tv, Iat: now.Unix(), Exp: now.Add(10 * time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}
