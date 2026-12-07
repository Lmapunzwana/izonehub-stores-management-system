// Command gateway is the single public entry point.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/izonehub/platform/internal/gateway"
	"github.com/izonehub/platform/internal/platform/config"
	"github.com/izonehub/platform/internal/platform/security"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	authURL := config.Str("AUTH_URL", "http://localhost:8081")
	gw, err := gateway.New(gateway.Config{
		Routes: config.Str("GATEWAY_ROUTES",
			"/.well-known="+authURL+",/api/auth="+authURL+",/api/users="+authURL+",/api="+config.Str("STORES_URL", "http://localhost:8082")),
		AllowedOrigins:  append(config.List("ALLOWED_ORIGINS"), config.Str("PUBLIC_URL", "")),
		TrustedIPHeader: config.Str("TRUSTED_IP_HEADER", ""),
		PerMinute:       config.Int("RATE_PER_MINUTE", 600), Burst: config.Int("RATE_BURST", 120),
		Verifier: security.NewRemoteVerifier(authURL+"/.well-known/jwks.json", config.Str("TOKEN_ISSUER", "izonehub-auth")),
	})
	if err != nil {
		slog.Error("gateway", "err", err)
		os.Exit(1)
	}
	s := &http.Server{Addr: config.Str("ADDR", ":8080"), Handler: gw.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 20 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = s.Shutdown(c)
	}()
	slog.Info("gateway listening", "addr", s.Addr)
	cert, key := config.Str("TLS_CERT_FILE", ""), config.Str("TLS_KEY_FILE", "")
	if cert != "" && key != "" {
		err = s.ListenAndServeTLS(cert, key)
	} else {
		err = s.ListenAndServe() // normally TLS is terminated by the platform load balancer
	}
	if err != nil && err != http.ErrServerClosed {
		slog.Error("server", "err", err)
		os.Exit(1)
	}
}
