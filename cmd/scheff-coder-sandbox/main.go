// scheff-coder-sandbox — where the coding agent's engine runs.
//
//	POST   /run                start a run: slug, repo, base, branch, title, prompt, check, key, model, limits
//	GET    /run/{slug}         state, the engine's summary, the bundle, the checks; the final message once finished
//	POST   /run/{slug}/stop    end the engine; the commits so far are still bundled
//	GET    /run/{slug}/bundle  the git bundle holding coder/<slug>
//	DELETE /run/{slug}         forget a finished run and wipe its folder
//	GET    /healthz            liveness, version, engine version, slots
//
// Env-only configuration (sandbox.example.env). Logs are JSON and carry
// metadata only — slugs, states, counts, cost, durations — never prompts,
// keys, diffs or model output.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

// version is set at build time: -ldflags "-X main.version=…" (Makefile
// VERSION, passed through the Dockerfile). A plain go build says "dev".
var version = "dev"

// defaultEngineVersion is the pinned engine; the Makefile's ENGINE_VERSION
// and sandbox.example.env say the same.
const defaultEngineVersion = "2.1.337"

var versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(logger *slog.Logger, k string, def, lo, hi int) int {
	s := env(k, "")
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		logger.Error("bad setting", "name", k, "want", fmt.Sprintf("%d to %d", lo, hi))
		os.Exit(2)
	}
	return n
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	token := os.Getenv("SANDBOX_TOKEN")
	if token == "" && env("SANDBOX_ALLOW_NO_TOKEN", "") != "1" {
		logger.Error("SANDBOX_TOKEN is required (SANDBOX_ALLOW_NO_TOKEN=1 for local dev only)")
		os.Exit(2)
	}
	work := env("SANDBOX_WORK", "/work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		logger.Error("work folder", "path", work, "err", err.Error())
		os.Exit(2)
	}

	eng := sandbox.Engine{
		Binary:     env("SANDBOX_ENGINE", "claude"),
		BaseURL:    env("SANDBOX_BASE_URL", "http://litellm:4000"),
		SmallModel: env("SANDBOX_SMALL_MODEL", "coding-fast"),
		Proxy:      env("SANDBOX_PROXY", ""),
		NoProxy:    env("SANDBOX_NO_PROXY", "litellm,scheff-coder,localhost,127.0.0.1"),
		GitName:    env("SANDBOX_GIT_NAME", "scheff-coder[bot]"),
		GitEmail:   env("SANDBOX_GIT_EMAIL", "scheff-coder[bot]@users.noreply.github.com"),
		Path:       env("PATH", "/usr/local/bin:/usr/bin:/bin"),
	}
	if eng.Proxy == "" {
		logger.Warn("sandbox.no_proxy", "reason", "SANDBOX_PROXY is empty: git and the toolchains reach the network directly (local development only)")
	}

	// The engine is installed into its volume on the first start and when
	// the pin changes; an empty pin means "use SANDBOX_ENGINE from the PATH".
	if pin := strings.TrimSpace(os.Getenv("SANDBOX_ENGINE_VERSION")); pin != "" || os.Getenv("SANDBOX_ENGINE_VERSION") == "" {
		if pin == "" {
			pin = defaultEngineVersion
		}
		if !versionRe.MatchString(pin) {
			logger.Error("SANDBOX_ENGINE_VERSION must be x.y.z (or empty to use SANDBOX_ENGINE from the PATH)")
			os.Exit(2)
		}
		dir := env("SANDBOX_ENGINE_DIR", "/engine")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		bin, err := sandbox.InstallEngine(ctx, eng, dir, pin, "npm")
		cancel()
		if err != nil {
			logger.Error("sandbox.engine_install", "version", pin, "dir", dir, "err", err.Error())
			os.Exit(2)
		}
		eng.Binary = bin
		eng.Path = filepath.Dir(bin) + ":" + eng.Path
		logger.Info("sandbox.engine_ready", "version", pin, "dir", dir)
	}
	engineVersion := sandbox.ProbeEngine(eng)

	m := &sandbox.Manager{
		Engine:       eng,
		Work:         sandbox.Workspace{Root: work},
		MaxRuns:      envInt(logger, "SANDBOX_MAX_RUNS", 1, 1, 4),
		CheckTimeout: time.Duration(envInt(logger, "SANDBOX_CHECK_TIMEOUT_MIN", 10, 1, 120)) * time.Minute,
		Transcripts:  env("SANDBOX_TRANSCRIPTS", ""),
		// The repository's bundle, uploaded by the service for each run.
		MaxSourceBytes: int64(envInt(logger, "SANDBOX_MAX_SOURCE_MB", 1024, 1, 8192)) << 20,
		Logger:         logger,
	}
	api := &sandbox.Server{Manager: m, Token: token, Version: version, EngineVersion: engineVersion, Logger: logger}
	srv := &http.Server{Addr: env("SANDBOX_LISTEN", ":8081"), Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute}
	go func() {
		logger.Info("sandbox.listen", "addr", srv.Addr, "version", version, "engine_version", engineVersion, "work", work,
			"max_runs", m.MaxRuns, "gateway", eng.BaseURL, "proxy", eng.Proxy != "", "transcripts", m.Transcripts != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("sandbox.serve", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer scancel()
	m.Shutdown(sctx)
	_ = srv.Shutdown(sctx)
}
