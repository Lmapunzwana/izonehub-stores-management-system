// Command auth runs the identity service. `auth create-admin -email x -name y` bootstraps an administrator.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/izonehub/platform/internal/auth"
	"github.com/izonehub/platform/internal/platform/config"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/idem"
	"github.com/izonehub/platform/internal/platform/migrate"
	"github.com/izonehub/platform/internal/platform/outbox"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dev := config.Str("ENV", "production") == "dev"
	pool, err := db.Open(ctx, config.Str("DATABASE_URL", ""), int32(config.Int("DB_MAX_CONNS", 10)))
	if err != nil {
		fatal("database", err)
	}
	defer pool.Close()
	if err := migrate.Run(ctx, pool, migrations.FS); err != nil {
		fatal("migrate", err)
	}

	if len(os.Args) > 1 && os.Args[1] == "create-admin" {
		fs := flag.NewFlagSet("create-admin", flag.ExitOnError)
		email, name := fs.String("email", "", "administrator email"), fs.String("name", "System Administrator", "full name")
		_ = fs.Parse(os.Args[2:])
		if err := auth.CreateAdmin(ctx, pool, *email, *name); err != nil {
			fatal("create-admin", err)
		}
		slog.Info("administrator ready", "email", *email)
		return
	}

	pepper := config.Str("AUTH_PEPPER", "")
	if pepper == "" {
		if !dev {
			fatal("config", os.ErrInvalid)
		}
		pepper = "dev-pepper-change-me"
	}
	publicURL := config.Str("PUBLIC_URL", "http://localhost:8080")
	signer, err := security.NewSigner(config.Str("AUTH_SIGNING_KEY_PEM", ""), config.Str("TOKEN_ISSUER", "izonehub-auth"))
	if err != nil {
		fatal("signing key", err)
	}
	if config.Str("AUTH_SIGNING_KEY_PEM", "") == "" {
		slog.Warn("using an EPHEMERAL signing key: all sessions die on restart; set AUTH_SIGNING_KEY_PEM")
	}

	oidc := map[string]*auth.OIDCProvider{}
	if id := config.Str("OIDC_GOOGLE_CLIENT_ID", ""); id != "" {
		oidc["google"] = auth.GoogleProvider(id, config.Str("OIDC_GOOGLE_CLIENT_SECRET", ""))
	}
	if id, tenant := config.Str("OIDC_MS_CLIENT_ID", ""), config.Str("OIDC_MS_TENANT_ID", ""); id != "" && tenant != "" {
		oidc["microsoft"] = auth.MicrosoftProvider(tenant, id, config.Str("OIDC_MS_CLIENT_SECRET", ""))
	}
	origins := append(config.List("ALLOWED_ORIGINS"), publicURL)
	srv := auth.New(pool, signer, auth.Config{
		PublicURL: publicURL, FrontendURL: config.Str("FRONTEND_URL", "http://localhost:5173"),
		CookieDomain: config.Str("COOKIE_DOMAIN", ""), CookieSecure: config.Bool("COOKIE_SECURE", !dev),
		Pepper: []byte(pepper), AllowedOrigins: origins, TrustProxy: config.Bool("TRUST_PROXY", true), OIDC: oidc,
	})

	var sender outbox.Sender = outbox.LogSender{}
	if k := config.Str("RESEND_API_KEY", ""); k != "" {
		sender = outbox.ResendSender{APIKey: k, From: config.Str("EMAIL_FROM", "Stores <no-reply@localhost>")}
	}
	go outbox.Worker(ctx, pool, sender, 2*time.Second)
	go func() {
		for range time.Tick(time.Hour) {
			_ = idem.Cleanup(ctx, pool)
			_, _ = pool.Exec(ctx, `DELETE FROM auth_challenge WHERE expires_at < now() - interval '1 day'`)
			_, _ = pool.Exec(ctx, `DELETE FROM auth_session WHERE expires_at < now() - interval '7 days'`)
		}
	}()

	h := srv.Handler(httpx.WithRequestID, httpx.Recover, httpx.AccessLog, httpx.SecurityHeaders,
		security.CSRF(origins, []string{"/api/auth/otp/", "/api/auth/magic/confirm", "/api/auth/refresh", "/api/auth/logout"}))
	run(ctx, config.Str("ADDR", ":8081"), h)
}

func run(ctx context.Context, addr string, h http.Handler) {
	s := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = s.Shutdown(c)
	}()
	slog.Info("listening", "addr", addr)
	if err := s.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fatal("server", err)
	}
}

func fatal(what string, err error) {
	slog.Error(what, "err", err)
	if strings.Contains(what, "config") {
		slog.Error("AUTH_PEPPER is required outside ENV=dev")
	}
	os.Exit(1)
}
