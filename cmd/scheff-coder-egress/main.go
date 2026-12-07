// scheff-coder-egress — the sandbox's way out: a CONNECT proxy with a
// hostname allowlist (egress.example.env).
//
//	CONNECT host:443   tunnelled when host is on the allowlist and resolves to a public address
//	GET /healthz       ok, version, the allowlist, counts of tunnels, refusals and failures
//	anything else      403
//
// Logs are JSON and carry hostnames, ports, byte counts and durations;
// the proxy never terminates TLS and never sees content.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/egress"
)

// version is set at build time: -ldflags "-X main.version=…".
var version = "dev"

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	egress.Version = version

	allow, err := egress.ParseAllowlist(env("EGRESS_ALLOW", egress.DefaultAllow))
	if err != nil {
		logger.Error("EGRESS_ALLOW rejected", "err", err.Error())
		os.Exit(2)
	}
	ports := map[string]bool{}
	for _, p := range strings.Split(env("EGRESS_PORTS", "443"), ",") {
		p = strings.TrimSpace(p)
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			logger.Error("EGRESS_PORTS must list port numbers", "got", p)
			os.Exit(2)
		}
		ports[p] = true
	}
	timeout, err := strconv.Atoi(env("EGRESS_DIAL_TIMEOUT_S", "10"))
	if err != nil || timeout < 1 || timeout > 120 {
		logger.Error("EGRESS_DIAL_TIMEOUT_S must be 1 to 120")
		os.Exit(2)
	}
	allowPrivate := env("EGRESS_ALLOW_PRIVATE", "") == "1"
	if allowPrivate {
		logger.Warn("egress.allow_private", "reason", "EGRESS_ALLOW_PRIVATE=1: tunnels to non-public addresses are allowed (local development only)")
	}

	p := &egress.Proxy{Allow: allow, Ports: ports, AllowPrivate: allowPrivate, DialTimeout: time.Duration(timeout) * time.Second, Logger: logger}
	srv := &http.Server{
		Addr:              env("EGRESS_LISTEN", ":3128"),
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
		// No idle or write timeouts: a tunnel lives as long as the clone.
	}
	go func() {
		logger.Info("egress.listen", "addr", srv.Addr, "version", version, "hosts", allow.Hosts(), "ports", len(ports))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("egress.serve", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	s := p.Snapshot()
	logger.Info("egress.stop", "allowed", s.Allowed, "denied", s.Denied, "failed", s.Failed)
}
