// scheff-coder — the coding agent's service for Scheff of Staff.
//
//	POST /propose   {"title","repo","prompt",…}  a coding task, in `proposed`
//	POST /approve   {"slug"}                     proposed → approved; runs when a slot is free
//	GET  /tasks     every coding project with its state
//	GET  /healthz   liveness, version, slots, queue, the sandbox
//
// Env-only configuration (config.example.env); the repository allowlist
// and the limits come from coder.json (coder.example.json). Runs are on
// when the gateway, the sandbox and the GitHub App are configured;
// without them the service still takes proposals and approvals and says
// so in its log and on /healthz. Logs are JSON and carry metadata only —
// slugs, states, counts, spend — never prompts, diffs or model output.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/api"
	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
	"github.com/scheff-of-staff/scheff-coder/internal/queue"
	"github.com/scheff-of-staff/scheff-coder/internal/runner"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandboxclient"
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
	if len(cfg.Repos) == 0 {
		logger.Warn("coder.no_repos", "reason", "the allowlist is empty: every proposal is refused until a repository is added")
	}

	v := vaultfs.New(vaultPath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A previous instance may have died mid-run; those projects can never
	// finish on their own.
	if closed, err := runner.Recover(v, time.Now().UTC(), logger); err != nil {
		logger.Error("coder.recover", "err", err.Error())
	} else if len(closed) > 0 {
		logger.Warn("coder.recovered_runs", "count", len(closed))
	}

	enqueue := func(string) bool { return false }
	state := func() ([]string, int) {
		approved, _ := v.ListWithStatus(vaultfs.StatusApproved)
		return nil, len(approved)
	}
	sandboxState := func() string { return "unconfigured" }
	var stopRun func(context.Context, string) error
	var liveRun func(context.Context, string) (sandbox.Status, error)
	var projectGuide func(context.Context, string, string) (string, bool, error)
	run, why := buildRunner(v, cfg, logger)
	if run == nil {
		logger.Warn("coder.runs_off", "reason", why)
	} else {
		q := queue.New(v, run, cfg.MaxRuns, time.Minute, logger)
		go q.Run(ctx)
		enqueue, state = q.Enqueue, q.State
		stopRun, liveRun = run.Sandbox.Stop, run.Sandbox.Status
		projectGuide = run.ProjectGuide
		sandboxState = func() string {
			hctx, hcancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer hcancel()
			h, err := run.Sandbox.Health(hctx)
			if err != nil {
				return "unreachable"
			}
			return fmt.Sprintf("ok · engine %s · %d/%d running", h.EngineVersion, h.Running, h.MaxRuns)
		}
		logger.Info("coder.runs_on", "sandbox", run.Sandbox.BaseURL, "gateway", run.LiteLLM.BaseURL, "github_app", run.GitHub.ID,
			"installations", len(run.GitHub.Installations), "default_installation", run.GitHub.InstallationID != "", "max_runs", cfg.MaxRuns, "work", run.Work)
	}

	dashTok, dwhy := api.DashboardToken(token, os.Getenv("CODER_DASHBOARD_TOKEN"))
	if dwhy != "" {
		logger.Warn(dwhy)
	}
	mux := http.NewServeMux()
	api.Service{
		Vault:   v,
		Config:  cfg,
		Enqueue: enqueue,
		Tokens:  []string{token, dashTok},
		Version: version,
		Logger:  logger,
		State:   state,
		Sandbox: sandboxState,
		Stop:    stopRun,
		Live:    liveRun,

		ProjectGuide: projectGuide,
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
			"repos", len(cfg.Repos), "model", cfg.Model, "max_runs", cfg.MaxRuns, "runs", run != nil)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("coder.serve", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
}

// buildRunner wires the run step from the environment, or says why runs
// stay off. A setting that is present but wrong (an unreadable key) is a
// misconfiguration and stops the service: that must not pass quietly.
func buildRunner(v *vaultfs.Vault, cfg *config.Config, logger *slog.Logger) (*runner.Runner, string) {
	gwKey := os.Getenv("CODER_LITELLM_KEY")
	sbxToken := os.Getenv("CODER_SANDBOX_TOKEN")
	appID, instID := env("CODER_GITHUB_APP_ID", ""), env("CODER_GITHUB_INSTALLATION_ID", "")
	installs, err := github.ParseInstallations(os.Getenv("CODER_GITHUB_INSTALLATIONS"))
	if err != nil {
		logger.Error("CODER_GITHUB_INSTALLATIONS rejected", "err", err.Error())
		os.Exit(2)
	}
	installation := instID
	if installation == "" && len(installs) > 0 {
		installation = "set"
	}
	keyText, keyFile := os.Getenv("CODER_GITHUB_APP_KEY"), env("CODER_GITHUB_APP_KEY_FILE", "")
	var missing []string
	for _, c := range []struct{ name, value string }{
		{"CODER_LITELLM_KEY", gwKey}, {"CODER_SANDBOX_TOKEN", sbxToken}, {"CODER_GITHUB_APP_ID", appID},
		{"CODER_GITHUB_INSTALLATIONS (or CODER_GITHUB_INSTALLATION_ID)", installation},
	} {
		if c.value == "" {
			missing = append(missing, c.name)
		}
	}
	if keyText == "" && keyFile == "" {
		missing = append(missing, "CODER_GITHUB_APP_KEY (or CODER_GITHUB_APP_KEY_FILE)")
	}
	if len(missing) == 5 {
		return nil, "the gateway key, the sandbox token and the GitHub App are not configured; proposals and approvals are taken, nothing runs"
	}
	if len(missing) > 0 {
		return nil, "missing " + strings.Join(missing, ", ") + "; proposals and approvals are taken, nothing runs"
	}
	if keyText == "" {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			logger.Error("github app key file", "path", keyFile, "err", err.Error())
			os.Exit(2)
		}
		keyText = string(b)
	}
	key, err := github.ParseKey(keyText)
	if err != nil {
		logger.Error("github app key rejected", "err", err.Error())
		os.Exit(2)
	}
	app := &github.App{ID: appID, Installations: installs, InstallationID: instID, Key: key, BaseURL: env("CODER_GITHUB_API", ""), UserAgent: "scheff-coder/" + version}
	// A repository whose owner has no installation fails at its first run;
	// say so now.
	for _, r := range cfg.Repos {
		if _, err := app.InstallationFor(r.Name); err != nil {
			logger.Warn("coder.no_installation", "repo", r.Name, "err", err.Error())
		}
	}
	gitEnv := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + env("HOME", "/tmp"), "LANG=C.UTF-8", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "NO_PROXY", "no_proxy"} {
		if val := os.Getenv(k); val != "" {
			gitEnv = append(gitEnv, k+"="+val)
		}
	}
	return &runner.Runner{
		Vault:     v,
		Config:    cfg,
		LiteLLM:   &litellm.Client{BaseURL: env("CODER_LITELLM_URL", "http://litellm:4000"), Key: gwKey},
		Sandbox:   &sandboxclient.Client{BaseURL: env("CODER_SANDBOX_URL", "http://scheff-coder-sandbox:8081"), Token: sbxToken},
		GitHub:    app,
		Work:      env("CODER_WORK", "/tmp/scheff-coder"),
		GitEnv:    gitEnv,
		CloneHost: env("CODER_GIT_HOST", "https://github.com"),
		SpendWait: time.Minute,
		Logger:    logger,
	}, ""
}
