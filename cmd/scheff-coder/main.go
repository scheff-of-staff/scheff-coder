// scheff-coder — the coding agent's service for Scheff of Staff.
//
//	POST /propose   {"title","repo","prompt",…}  a coding task, in `proposed`
//	POST /approve   {"slug"}                     proposed → approved; runs when a slot is free
//	GET  /tasks     every coding project with its state
//	GET  /healthz   liveness, version, slots, queue
//
// Env-only configuration (config.example.env); the repository allowlist
// and the limits come from coder.json (coder.example.json). Logs are
// JSON and carry metadata only — slugs, states, counts, spend — never
// prompts, diffs or model output.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/api"
	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// version is set at build time: -ldflags "-X main.version=…" (Makefile
// VERSION, passed through the Dockerfile). A plain go build says "dev".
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

	token := os.Getenv("CODER_TOKEN")
	if token == "" && env("CODER_ALLOW_NO_TOKEN", "") != "1" {
		logger.Error("CODER_TOKEN is required (CODER_ALLOW_NO_TOKEN=1 for local dev only)")
		os.Exit(2)
	}
	vaultPath := env("CODER_VAULT_PATH", "/vault/ScheffVault")
	if st, err := os.Stat(vaultPath); err != nil || !st.IsDir() {
		logger.Error("vault path not found", "path", vaultPath)
		os.Exit(2)
	}
	cfgPath := env("CODER_CONFIG", "/config/coder.json")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("settings rejected", "path", cfgPath, "err", err.Error())
		os.Exit(2)
	}

	v := vaultfs.New(vaultPath)

	// The run step (sandbox, LiteLLM key, GitHub) is the next part of C1.
	// Until it lands, approving a task records the approval and nothing
	// runs; /healthz says so.
	logger.Warn("coder.runs_off", "reason", "the run step is not built yet (C1 in progress)")
	state := func() ([]string, int) {
		approved, _ := v.ListWithStatus(vaultfs.StatusApproved)
		return nil, len(approved)
	}

	dashTok, why := api.DashboardToken(token, os.Getenv("CODER_DASHBOARD_TOKEN"))
	if why != "" {
		logger.Warn(why)
	}
	mux := http.NewServeMux()
	api.Service{
		Vault:   v,
		Config:  cfg,
		Enqueue: func(string) bool { return false },
		Tokens:  []string{token, dashTok},
		Version: version,
		Logger:  logger,
		State:   state,
		Sandbox: func() string { return "unconfigured" },
	}.Register(mux)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	})

	srv := &http.Server{Addr: env("CODER_LISTEN", ":8080"), Handler: mux, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		logger.Info("coder.listen", "addr", srv.Addr, "version", version, "vault", vaultPath, "config", cfgPath,
			"repos", len(cfg.Repos), "model", cfg.Model, "max_runs", cfg.MaxRuns)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("coder.serve", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
}
