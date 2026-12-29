// scheff-coder — the coding agent's service for Scheff of Staff.
//
//	POST /propose   {"title","repo","prompt",…}  a coding task, in `proposed`
//	POST /approve   {"slug"}                     proposed → approved; runs when a slot is free
//	GET  /tasks     every coding project with its state
//	POST /projects  {"name","description","claude_md","stack",…}  a new repository, on the allowlist
//	GET  /repos     the allowlist, both sources
//	GET  /stacks    what a new project may be made of
//	POST /validate  {"kind","text","model"?}      a text read for intent toward the agent
//	GET  /maker     the maker App as configured (ids, owner, the key's fingerprint; never the key)
//	POST /maker/check                            GitHub confirms the maker App's key and installation, and the coding App's reach
//	POST /maker/key {"pem","dry_run"|"confirm"}  the dashboard's: a new maker key, proven with GitHub, sealed, in use at once
//	DELETE /maker/key {"confirm"}                the dashboard's: back to the deploy's maker key (and App)
//	POST /maker/app/manifest {"redirect_url"}    the dashboard's: the maker App's manifest, for GitHub's new-App form
//	POST /maker/app {"code"}                     the dashboard's: the App GitHub made from it and its key, sealed, in use at once
//	GET  /healthz   liveness, version, slots, queue, the sandbox, new projects, the check
//
// Env-only configuration (config.example.env); the repository allowlist
// and the limits come from coder.json (coder.example.json), and the
// repositories the service created from repos.json on its data volume.
// Runs are on when the gateway, the sandbox and the GitHub App are
// configured; new projects when the maker App is too. Without them the
// service still takes proposals and approvals and says so in its log and
// on /healthz. Logs are JSON and carry metadata only — slugs, states,
// counts, spend — never prompts, diffs or model output.
package main

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/api"
	"github.com/scheff-of-staff/scheff-coder/internal/check"
	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
	"github.com/scheff-of-staff/scheff-coder/internal/makerkey"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
	"github.com/scheff-of-staff/scheff-coder/internal/queue"
	"github.com/scheff-of-staff/scheff-coder/internal/runner"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandboxclient"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// version is set at build time: -ldflags "-X main.version=…" (Makefile
// VERSION, passed through the Dockerfile). A plain go build says "dev".
var version = "dev"

// reachTimeout bounds the one GitHub call of a reach check (see
// projects.Reach). Short: the setup page's check adds it to the 20 s the
// maker App's own calls may take, and the dashboard waits 30 s.
const reachTimeout = 5 * time.Second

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
	store := openStore(cfg, logger)
	if len(cfg.AllRepos()) == 0 {
		logger.Warn("coder.no_repos", "reason", "the allowlist is empty: every proposal is refused until a repository is added or a project is created")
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
	// One gateway client for the runs and the text check: the check needs
	// the key alone, so it works on a deploy with runs still off.
	gateway := &litellm.Client{BaseURL: env("CODER_LITELLM_URL", "http://litellm:4000"), Key: os.Getenv("CODER_LITELLM_KEY")}
	checker, checksOff := buildChecker(cfg, gateway, logger)
	run, why := buildRunner(v, cfg, gateway, logger)
	var creator *projects.Creator
	projectsOff := "runs are off"
	if run == nil {
		logger.Warn("coder.runs_off", "reason", why)
	} else {
		creator, projectsOff = buildCreator(cfg, store, run.GitHub, logger)
		q := queue.New(v, run, cfg.MaxRuns, time.Minute, logger)
		go q.Run(ctx)
		enqueue, state = q.Enqueue, q.State
		stopRun, liveRun = run.Sandbox.Stop, run.Sandbox.Status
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
	// After the creator: the keeper may put a key set from the
	// dashboard in place of the deploy's.
	keys := buildKeeper(creator, logger)
	var makerID, makerInst string
	if creator != nil {
		makerID, makerInst = creator.Maker.App.IDs()
	}
	switch {
	case creator == nil:
		logger.Warn("coder.projects_off", "reason", projectsOff)
	case makerID == "":
		logger.Warn("coder.projects_off", "reason", "no maker App yet: create it on the dashboard's Coding setup page, or with make coder-maker-app and a deploy")
	case !creator.Maker.App.HasKey():
		logger.Warn("coder.projects_off", "reason", "the maker App has no key yet: paste one on the dashboard's Coding setup page, or set CODER_MAKER_APP_KEY",
			"maker_app", makerID)
	case makerInst == "":
		logger.Warn("coder.projects_off", "reason", "the maker App isn't installed yet: install it on GitHub, then Check on GitHub on the dashboard's Coding setup page",
			"maker_app", makerID)
	default:
		logger.Info("coder.projects_on", "owner", cfg.NewRepoOwner, "maker_app", makerID, "created", len(store.Repos()),
			"key", keys.Status().Source, "app", keys.Status().AppSource)
	}
	if checker == nil {
		logger.Warn("coder.checks_off", "reason", checksOff)
	} else {
		logger.Info("coder.checks_on", "model", cfg.CheckModel)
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

		Projects:    creator,
		ProjectsOff: projectsOff,
		Keys:        keys,
		Dashboard:   dashTok,
		Check:       checker,
		ChecksOff:   checksOff,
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
			"repos", len(cfg.AllRepos()), "model", cfg.Model, "max_runs", cfg.MaxRuns, "runs", run != nil, "projects", creator != nil, "checks", checker != nil)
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
func buildRunner(v *vaultfs.Vault, cfg *config.Config, gateway *litellm.Client, logger *slog.Logger) (*runner.Runner, string) {
	gwKey := gateway.Key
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
	key := loadKey("github app key", keyText, keyFile, logger)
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
		LiteLLM:   gateway,
		Sandbox:   &sandboxclient.Client{BaseURL: env("CODER_SANDBOX_URL", "http://scheff-coder-sandbox:8081"), Token: sbxToken},
		GitHub:    app,
		Work:      env("CODER_WORK", "/tmp/scheff-coder"),
		GitEnv:    gitEnv,
		CloneHost: env("CODER_GIT_HOST", "https://github.com"),
		SpendWait: time.Minute,
		Logger:    logger,
	}, ""
}

// buildChecker wires the model half of POST /validate, or says why it
// stays off. It needs the gateway key alone: the rules need nothing,
// and a deploy without the sandbox or the GitHub App yet still gets
// the model's reading.
func buildChecker(cfg *config.Config, gateway *litellm.Client, logger *slog.Logger) (*check.Model, string) {
	if gateway.Key == "" {
		return nil, "CODER_LITELLM_KEY is not set; the rules still run"
	}
	return &check.Model{Gateway: gateway, Alias: cfg.CheckModel, Logger: logger}, ""
}

// loadKey parses a GitHub App's private key from its text or its file.
// A key that is set but unreadable stops the service.
func loadKey(what, text, file string, logger *slog.Logger) *rsa.PrivateKey {
	if text == "" {
		b, err := os.ReadFile(file)
		if err != nil {
			logger.Error(what+" file", "path", file, "err", err.Error())
			os.Exit(2)
		}
		text = string(b)
	}
	key, err := github.ParseKey(text)
	if err != nil {
		logger.Error(what+" rejected", "err", err.Error())
		os.Exit(2)
	}
	return key
}

// openStore reads repos.json from the data folder: the repositories the
// service created, the allowlist's second source. No folder means the
// deploy mounted no volume: new projects stay off and the service says
// so. A file that doesn't parse stops the service.
func openStore(cfg *config.Config, logger *slog.Logger) *projects.Store {
	dataDir := env("CODER_DATA", "/data")
	if st, err := os.Stat(dataDir); err != nil || !st.IsDir() {
		logger.Warn("coder.no_data_dir", "path", dataDir, "reason", "no data folder: new projects are off and no created repository is listed")
		return nil
	}
	store, err := projects.Open(filepath.Join(dataDir, "repos.json"), cfg.NewRepoOwner)
	if err != nil {
		logger.Error("repos.json rejected", "err", err.Error())
		os.Exit(2)
	}
	cfg.Created = store.Repos
	if n, listed := len(store.Records()), len(store.Repos()); n > listed {
		// Half-made projects, or projects of an owner that isn't the
		// new-project owner any more (they are kept, not listed).
		logger.Warn("coder.created_unlisted", "records", n, "listed", listed, "owner", cfg.NewRepoOwner)
	}
	return store
}

// buildCreator wires POST /projects from the environment, or says why
// new projects stay off. The maker App is a second GitHub App, with the
// administration permission the coding App must never hold. Its key
// comes from the deploy, or from the dashboard (buildKeeper): with a
// seal and a data folder to keep one in, a maker App without a key yet
// gets its creator, and new projects wait, off, until a key is pasted.
// With no maker App in the deploy at all, the same seal and data folder
// and an organisation for new projects let the dashboard make the App:
// the creator waits with no App until it does.
func buildCreator(cfg *config.Config, store *projects.Store, coding *github.App, logger *slog.Logger) (*projects.Creator, string) {
	appID, instID := env("CODER_MAKER_APP_ID", ""), env("CODER_MAKER_INSTALLATION_ID", "")
	keyText, keyFile := os.Getenv("CODER_MAKER_APP_KEY"), env("CODER_MAKER_APP_KEY_FILE", "")
	deployKey := keyText != "" || keyFile != ""
	// The dashboard's key is kept on the data folder: without one, the
	// switch below says so.
	dashboardKey := env("CODER_MAKER_KEY_SEAL", "") != ""
	if appID == "" && instID == "" && !deployKey {
		if !dashboardKey || store == nil || cfg.NewRepoOwner == "" {
			return nil, "the maker App is not configured"
		}
		return newCreator(&github.App{BaseURL: env("CODER_GITHUB_API", ""), UserAgent: "scheff-coder/" + version}, cfg, store, coding, logger), ""
	}
	var missing []string
	for _, c := range []struct{ name, value string }{{"CODER_MAKER_APP_ID", appID}, {"CODER_MAKER_INSTALLATION_ID", instID}} {
		if c.value == "" {
			missing = append(missing, c.name)
		}
	}
	if !deployKey && !dashboardKey {
		missing = append(missing, "CODER_MAKER_APP_KEY (or CODER_MAKER_APP_KEY_FILE)")
	}
	switch {
	case len(missing) > 0:
		return nil, "missing " + strings.Join(missing, ", ")
	case store == nil:
		return nil, "no data folder (CODER_DATA)"
	case cfg.NewRepoOwner == "":
		return nil, "new_repo_owner is not set in the settings"
	}
	if appID == coding.ID {
		logger.Error("the maker App must be a second App", "reason", "CODER_MAKER_APP_ID equals CODER_GITHUB_APP_ID: the coding App must not hold the administration permission")
		os.Exit(2)
	}
	var key *rsa.PrivateKey
	if deployKey {
		key = loadKey("maker app key", keyText, keyFile, logger)
	}
	app := &github.App{ID: appID, InstallationID: instID, Key: key, BaseURL: env("CODER_GITHUB_API", ""), UserAgent: "scheff-coder/" + version}
	return newCreator(app, cfg, store, coding, logger), ""
}

func newCreator(app *github.App, cfg *config.Config, store *projects.Store, coding *github.App, logger *slog.Logger) *projects.Creator {
	return &projects.Creator{
		Maker: &github.Maker{App: app, Owner: cfg.NewRepoOwner},
		Store: store,
		// A new project is run by the coding App: its installation on the
		// owner must cover every repository there, a new one included.
		Reach:  projects.Reach(coding, reachTimeout),
		Logger: logger,
	}
}

// buildKeeper wires the maker key's changes from the dashboard (POST and
// DELETE /maker/key) and the maker App made there (POST /maker/app), or
// says, on the keeper, why they're off: a key is kept only sealed, so
// without CODER_MAKER_KEY_SEAL there are none. Not a reason to stop the
// service: runs don't depend on it, and the setup page says what is
// missing. nil without a creator. The keeper knows the deploy's App, to
// go back to; the organisation an App made there must be on; and the
// coding App, which it must not be.
func buildKeeper(creator *projects.Creator, logger *slog.Logger) *makerkey.Keeper {
	if creator == nil {
		return nil
	}
	app := creator.Maker.App
	k := &makerkey.Keeper{App: app, Deploy: app.CurrentKey(), Logger: logger, Owner: creator.Maker.Owner,
		CodingID: env("CODER_GITHUB_APP_ID", ""), DeployID: env("CODER_MAKER_APP_ID", ""), DeployInstallation: env("CODER_MAKER_INSTALLATION_ID", "")}
	dataDir := env("CODER_DATA", "/data")
	store, err := makerkey.Open(dataDir, env("CODER_MAKER_KEY_SEAL", ""))
	switch {
	case errors.Is(err, makerkey.ErrNoSeal):
		k.Off, k.Dir = "CODER_MAKER_KEY_SEAL is not set (the deploy generates it)", dataDir
	case err != nil:
		k.Off, k.Dir = err.Error(), dataDir
		logger.Warn("coder.maker_key_store", "err", err.Error())
	default:
		k.Store = store
	}
	k.Start()
	return k
}
