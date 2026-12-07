// Command stores runs the Stores domain service.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // zone data for Africa/Harare in minimal container images

	"github.com/izonehub/platform/internal/platform/config"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/idem"
	"github.com/izonehub/platform/internal/platform/migrate"
	"github.com/izonehub/platform/internal/platform/outbox"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/stores"
	"github.com/izonehub/platform/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, config.Str("DATABASE_URL", ""), int32(config.Int("DB_MAX_CONNS", 25)))
	if err != nil {
		slog.Error("database", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	if config.Bool("RUN_MIGRATIONS", true) {
		if err := migrate.Run(ctx, pool, migrations.FS); err != nil {
			slog.Error("migrate", "err", err)
			os.Exit(1)
		}
	}

	authURL := config.Str("AUTH_URL", "http://localhost:8081")
	verifier := security.NewRemoteVerifier(authURL+"/.well-known/jwks.json", config.Str("TOKEN_ISSUER", "izonehub-auth"))
	srv := stores.New(pool, verifier, &security.PoolUserState{Pool: pool, TTL: 15 * time.Second})

	srv.SetAllowReset(config.Bool("ALLOW_SYSTEM_RESET", false))

	var sender outbox.Sender = outbox.LogSender{}
	if k := config.Str("RESEND_API_KEY", ""); k != "" {
		sender = outbox.ResendSender{APIKey: k, From: config.Str("EMAIL_FROM", "Stores <no-reply@localhost>")}
	}
	if config.Bool("RUN_WORKERS", true) {
		go outbox.Worker(ctx, pool, sender, 3*time.Second)
		if config.Bool("RUN_JOBS", true) {
			go srv.RunJobs(ctx) // safe on several replicas: each job takes a database lock and records its last run
		}
		go func() {
			for range time.Tick(time.Hour) {
				_ = idem.Cleanup(ctx, pool)
			}
		}()
	}

	origins := append(config.List("ALLOWED_ORIGINS"), config.Str("PUBLIC_URL", ""))
	h := srv.Handler(httpx.WithRequestID, httpx.Recover, httpx.AccessLog, httpx.SecurityHeaders, security.CSRF(origins, nil))
	s := &http.Server{Addr: config.Str("ADDR", ":8082"), Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = s.Shutdown(c)
	}()
	slog.Info("stores listening", "addr", s.Addr)
	if err := s.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("server", "err", err)
		os.Exit(1)
	}
}
