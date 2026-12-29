// Package api holds the service's HTTP handlers: proposing and approving
// coding tasks, listing them, the thread (reply, close, stop, the brief,
// one task with its thread) and the health check. Tokens are compared
// in constant time; every answer is JSON; logs carry metadata only.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/check"
	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/makerkey"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// Header is the token header, as the runner's X-Runner-Token.
const Header = "X-Coder-Token"

// Service is what the handlers need.
type Service struct {
	Vault  *vaultfs.Vault
	Config *config.Config
	// Enqueue nudges the queue after an approval; it reports whether the
	// slug was newly queued.
	Enqueue func(slug string) bool
	// Tokens accepted in X-Coder-Token: the service token and the
	// dashboard's. Any of them is accepted on every route here.
	Tokens  []string
	Version string
	Logger  *slog.Logger
	// State reports the queue: running slugs and the pending count.
	State func() (running []string, pending int)
	// Sandbox reports the sandbox's reachability for /healthz.
	Sandbox func() string
	// Stop asks the sandbox to stop a slug's run; Live reads its status.
	// Both are nil when runs are off.
	Stop func(ctx context.Context, slug string) error
	Live func(ctx context.Context, slug string) (sandbox.Status, error)
	Now  func() time.Time
	// Projects creates repositories (POST /projects); nil when the maker
	// App isn't configured, and ProjectsOff says why. A creator with no
	// maker App yet (one to make on the dashboard), an App without a key
	// yet, or one without an installation yet is off too, until it has
	// all three (projectsOn).
	Projects    *projects.Creator
	ProjectsOff string
	// Keys replaces the maker App's key from the dashboard (POST and
	// DELETE /maker/key) and keeps the maker App made there (POST
	// /maker/app); nil when there is no creator. Dashboard is the
	// dashboard's token, the only one a key or App change is taken with.
	Keys      *makerkey.Keeper
	Dashboard string
	// Check is the model half of POST /validate; nil when the gateway key
	// isn't set, and ChecksOff says why. The rules run regardless.
	Check     *check.Model
	ChecksOff string
}

// DashboardToken returns the dashboard's token to accept, or "" and the
// reason to log. It must differ from the service token: the same value
// would make the two indistinguishable.
func DashboardToken(service, dashboard string) (string, string) {
	switch {
	case dashboard == "":
		return "", "CODER_DASHBOARD_TOKEN not set; only CODER_TOKEN is accepted"
	case subtle.ConstantTimeCompare([]byte(dashboard), []byte(service)) == 1:
		return "", "CODER_DASHBOARD_TOKEN equals CODER_TOKEN; ignoring it (set a different value)"
	}
	return dashboard, ""
}

// authed accepts any of tokens in X-Coder-Token, in constant time.
func authed(tokens []string, r *http.Request) bool {
	got := []byte(r.Header.Get(Header))
	ok := false
	for _, t := range tokens {
		if t != "" && subtle.ConstantTimeCompare(got, []byte(t)) == 1 {
			ok = true
		}
	}
	return ok
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// decode reads a small JSON body strictly: unknown keys and wrong types
// are errors, so a misspelled field never passes silently.
func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON body")
	}
	return nil
}

// task is one row of GET /tasks: the project's metadata, never its prompt.
type task struct {
	Slug          string  `json:"slug"`
	Title         string  `json:"title"`
	CodingStatus  string  `json:"coding_status"`
	Status        string  `json:"status"`
	Repo          string  `json:"repo"`
	Base          string  `json:"base"`
	Branch        string  `json:"branch,omitempty"`
	BudgetUSD     float64 `json:"budget_usd"`
	SpendUSD      float64 `json:"spend_usd"`
	TimeLimitMin  int     `json:"time_limit_min"`
	Created       string  `json:"created"`
	ApprovedAt    string  `json:"approved_at,omitempty"`
	Started       string  `json:"started,omitempty"`
	Finished      string  `json:"finished,omitempty"`
	PRURL         string  `json:"pr_url,omitempty"`
	PRNumber      string  `json:"pr_number,omitempty"`
	BlockedReason string  `json:"blocked_reason,omitempty"`
	Commits       string  `json:"commits,omitempty"`
	FilesChanged  string  `json:"files_changed,omitempty"`
	// What the next run uses: the gateway alias and the engine's effort
	// ("" for its default).
	Model  string `json:"model"`
	Effort string `json:"effort"`
	// The thread: its budget (the effective one), runs so far, runs in a
	// row without the operator, how the last run ended, the branch head,
	// and since when it has been the operator's turn.
	ThreadBudgetUSD float64 `json:"thread_budget_usd"`
	Runs            int     `json:"runs"`
	AutoRuns        int     `json:"auto_runs"`
	Outcome         string  `json:"outcome,omitempty"`
	Head            string  `json:"head,omitempty"`
	YourTurn        bool    `json:"your_turn"`
	YourTurnSince   string  `json:"your_turn_since,omitempty"`
}

func (s Service) toTask(p *vaultfs.Project) task {
	model := p.Model
	if model == "" {
		model = s.Config.Model
	}
	t := task{Slug: p.Slug, Title: p.Title, CodingStatus: p.Status, Status: p.FM["status"], Repo: p.Repo, Base: p.Base,
		Branch: p.Branch, BudgetUSD: p.BudgetUSD, SpendUSD: p.SpendUSD, TimeLimitMin: p.TimeLimitMin, Created: p.FM["created"],
		ApprovedAt: p.FM["approved_at"], Started: p.FM["started"], Finished: p.FM["finished"], PRURL: p.FM["pr_url"],
		PRNumber: p.FM["pr_number"], BlockedReason: p.FM["blocked_reason"], Commits: p.FM["commits"], FilesChanged: p.FM["files_changed"],
		Model: model, Effort: p.Effort,
		ThreadBudgetUSD: s.Config.ThreadBudget(p.ThreadBudgetUSD), Runs: p.Runs, AutoRuns: p.AutoRuns, Outcome: p.FM["outcome"],
		Head: p.FM["head"], YourTurn: vaultfs.YourTurn(p.Status)}
	if t.YourTurn {
		t.YourTurnSince = p.FM["your_turn_since"]
	}
	return t
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s Service) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// Register adds the routes to mux.
func (s Service) Register(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		running, pending := []string{}, 0
		if s.State != nil {
			var r []string
			r, pending = s.State()
			if r != nil {
				sort.Strings(r)
				running = r
			}
		}
		sandbox := "unconfigured"
		if s.Sandbox != nil {
			sandbox = s.Sandbox()
		}
		projectsState := "on"
		if !s.projectsOn() {
			projectsState = "off: " + s.projectsOff()
		}
		checksState := "on"
		if s.Check == nil {
			checksState = "off: " + s.checksOff()
		}
		writeJSON(w, 200, map[string]any{"ok": true, "version": s.Version, "running": running, "pending": pending,
			"max_runs": s.Config.MaxRuns, "model": s.Config.Model, "repos": len(s.Config.AllRepos()), "sandbox": sandbox, "projects": projectsState,
			"checks": checksState})
	})

	mux.HandleFunc("POST /propose", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug            string  `json:"slug"`
			Title           string  `json:"title"`
			Repo            string  `json:"repo"`
			Base            string  `json:"base"`
			Prompt          string  `json:"prompt"`
			BudgetUSD       float64 `json:"budget_usd"`
			TimeLimitMin    int     `json:"time_limit_min"`
			ThreadBudgetUSD float64 `json:"thread_budget_usd"`
			Source          string  `json:"source"`
		}
		if err := decode(w, r, 64<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with title, repo, prompt and optionally slug, base, budget_usd, time_limit_min, thread_budget_usd"})
			return
		}
		title := strings.Join(strings.Fields(body.Title), " ")
		if title == "" || len(title) > 200 {
			writeJSON(w, 400, map[string]string{"error": "title must be 1 to 200 characters"})
			return
		}
		slug := body.Slug
		if slug == "" {
			slug = config.Slugify(title)
		}
		if !vaultfs.SlugRe.MatchString(slug) {
			writeJSON(w, 400, map[string]string{"error": "slug must be 1-40 lower-case letters, digits and hyphens (give one when the title yields none)"})
			return
		}
		p, err := s.Config.Normalize(config.Proposal{Repo: body.Repo, Base: body.Base, Prompt: body.Prompt, BudgetUSD: body.BudgetUSD, TimeLimitMin: body.TimeLimitMin,
			ThreadBudgetUSD: body.ThreadBudgetUSD})
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		source := "form"
		if body.Source == "file" || body.Source == "email" {
			source = body.Source
		}
		err = s.Vault.Create(slug, vaultfs.NewProject{Title: title, Request: p.Prompt, Repo: p.Repo, Base: p.Base, Model: s.Config.Model,
			Effort: s.Config.Effort, Source: source, BudgetUSD: p.BudgetUSD, TimeLimitMin: p.TimeLimitMin, ThreadBudgetUSD: p.ThreadBudgetUSD})
		switch {
		case errors.Is(err, vaultfs.ErrExists):
			writeJSON(w, 409, map[string]string{"error": "a project with that slug exists", "slug": slug})
			return
		case err != nil:
			s.logger().Error("coder.propose_write", "slug", slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not write the project"})
			return
		}
		s.logger().Info("coder.propose", "slug", slug, "repo", p.Repo, "base", p.Base, "budget_usd", p.BudgetUSD, "time_limit_min", p.TimeLimitMin, "thread_budget_usd", p.ThreadBudgetUSD, "source", source)
		writeJSON(w, 201, map[string]any{"slug": slug, "coding_status": vaultfs.StatusProposed, "repo": p.Repo, "base": p.Base,
			"budget_usd": p.BudgetUSD, "time_limit_min": p.TimeLimitMin, "thread_budget_usd": p.ThreadBudgetUSD})
	})

	mux.HandleFunc("POST /approve", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug string `json:"slug"`
		}
		if err := decode(w, r, 4096, &body); err != nil || body.Slug == "" {
			writeJSON(w, 400, map[string]string{"error": `body must be {"slug": "<project-slug>"}`})
			return
		}
		if !vaultfs.SlugRe.MatchString(body.Slug) {
			writeJSON(w, 400, map[string]string{"error": "invalid slug"})
			return
		}
		p, err := s.Vault.Load(body.Slug)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, vaultfs.ErrNotCoding) {
				writeJSON(w, 404, map[string]string{"error": "coding project not found"})
				return
			}
			s.logger().Error("coder.approve_read", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not read the project"})
			return
		}
		now := s.now().Format(time.RFC3339)
		err = s.Vault.Transition(body.Slug, vaultfs.StatusProposed, vaultfs.StatusApproved, map[string]string{"approved_at": now}, "dashboard")
		switch {
		case errors.Is(err, vaultfs.ErrState):
			writeJSON(w, 409, map[string]string{"error": "project is " + p.Status + ", not proposed", "coding_status": p.Status})
			return
		case err != nil:
			s.logger().Error("coder.approve_write", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not update the project"})
			return
		}
		queued := false
		if s.Enqueue != nil {
			queued = s.Enqueue(body.Slug)
		}
		s.logger().Info("coder.approve", "slug", body.Slug, "queued", queued)
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "coding_status": vaultfs.StatusApproved, "queued": queued})
	})

	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		slugs, err := s.Vault.ListCoding()
		if err != nil {
			s.logger().Error("coder.tasks", "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not list projects"})
			return
		}
		tasks := []task{}
		for _, slug := range slugs {
			if p, err := s.Vault.Load(slug); err == nil {
				tasks = append(tasks, s.toTask(p))
			}
		}
		sort.SliceStable(tasks, func(i, j int) bool {
			if tasks[i].Created != tasks[j].Created {
				return tasks[i].Created > tasks[j].Created
			}
			return tasks[i].Slug < tasks[j].Slug
		})
		writeJSON(w, 200, map[string]any{"tasks": tasks})
	})

	s.registerThread(mux)
	s.registerProjects(mux)
	s.registerCheck(mux)
	s.registerMaker(mux)
}
