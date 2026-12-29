package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/makerkey"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// createTimeout bounds POST /projects: a token and a call or two per
// step, a dozen GitHub calls in all. The handler moves its own write
// deadline past it; a project that runs out of time is taken up where
// it stopped by the next request.
const createTimeout = 90 * time.Second

// maxProjectBody is the largest New project request: the guide (16 KiB)
// and the project brief (64 KiB) with every character escaped in up to
// six bytes (Go's encoder writes "<" as \u003c), 480 KiB, then the first
// task and the rest.
const maxProjectBody = 512 << 10

// registerProjects adds the New project routes: the allowlist, the
// stacks, and creating a repository.
func (s Service) registerProjects(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}

	mux.HandleFunc("GET /repos", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		writeJSON(w, 200, map[string]any{"repos": s.Config.AllRepos()})
	})

	mux.HandleFunc("GET /stacks", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		writeJSON(w, 200, map[string]any{"stacks": projects.Stacks()})
	})

	mux.HandleFunc("POST /projects", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		// An App made on the dashboard finds its installation here when
		// no check found it first.
		if s.Keys != nil && s.makerReady() {
			ctx, cancel := context.WithTimeout(r.Context(), makerCheckTimeout)
			err := s.Keys.EnsureInstallation(ctx)
			cancel()
			if err != nil && !errors.Is(err, makerkey.ErrNotInstalled) {
				s.logger().Warn("coder.project", "step", "installation", "err", err.Error())
				writeJSON(w, 502, map[string]string{"error": "couldn't ask GitHub where the maker App is installed: " + err.Error()})
				return
			}
		}
		if !s.projectsOn() {
			writeJSON(w, 503, map[string]string{"error": "new projects are off: " + s.projectsOff()})
			return
		}
		var req projects.Request
		if err := decode(w, r, maxProjectBody, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with name, description, claude_md, stack and optionally first_task_title, first_task, project_brief"})
			return
		}
		// The server's write timeout is sized for quick answers; this one
		// talks to GitHub a dozen times. Not every ResponseWriter supports
		// a deadline (the test recorder doesn't), so the error is ignored.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(createTimeout + 10*time.Second))
		ctx, cancel := context.WithTimeout(r.Context(), createTimeout)
		defer cancel()

		res, err := s.Projects.Create(ctx, req, s.proposeFirstTask)
		switch {
		case errors.Is(err, projects.ErrRequest):
			writeJSON(w, 400, map[string]string{"error": strings.TrimPrefix(err.Error(), projects.ErrRequest.Error()+": ")})
		case errors.Is(err, projects.ErrTaken):
			writeJSON(w, 409, map[string]any{"error": err.Error(), "repo": res.Repo, "steps": res.Steps, "complete": false})
		case errors.Is(err, projects.ErrStep):
			// The failed step's note says what to do; GitHub's own words (a
			// permission the App lacks, say) follow, with no token in them.
			writeJSON(w, 502, map[string]any{"error": strings.TrimPrefix(err.Error(), projects.ErrStep.Error()+" "), "repo": res.Repo, "url": res.URL,
				"base": res.Base, "steps": res.Steps, "complete": false})
		case err != nil:
			s.logger().Error("coder.project", "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not create the project"})
		default:
			s.logger().Info("coder.project", "repo", res.Repo, "stack", req.Stack, "first_task", res.Slug != "")
			writeJSON(w, 201, res)
		}
	})
}

// projectsOff says why POST /projects answers 503.
func (s Service) projectsOff() string {
	if s.Projects != nil {
		app := s.Projects.Maker.App
		id, inst := app.IDs()
		switch {
		case id == "":
			return "no maker App yet: create it on the dashboard's Coding setup page, or with make coder-maker-app and a deploy"
		case !app.HasKey():
			return "the maker App has no key: paste one on the dashboard's Coding setup page, or set CODER_MAKER_APP_KEY"
		case inst == "":
			name := "the maker App"
			if s.Keys != nil {
				if a := s.Keys.MadeApp(); a != nil {
					name += " " + a.Slug
				}
			}
			return name + " isn't installed on " + s.Projects.Maker.Owner + " yet: install it on GitHub (All repositories), then Check on GitHub on the dashboard's Coding setup page"
		}
	}
	if s.ProjectsOff != "" {
		return s.ProjectsOff
	}
	return "the maker App is not configured"
}

// projectsOn says new projects can be made now: a maker App with a key
// and an installation.
func (s Service) projectsOn() bool {
	if !s.makerReady() {
		return false
	}
	_, inst := s.Projects.Maker.App.IDs()
	return inst != ""
}

// makerReady says there is a maker App with a key: GitHub can be asked
// about it, whether or not its installation is known yet.
func (s Service) makerReady() bool {
	if s.Projects == nil {
		return false
	}
	id, _ := s.Projects.Maker.App.IDs()
	return id != "" && s.Projects.Maker.App.HasKey()
}

// proposeFirstTask proposes a new project's first task as POST /propose
// would: the defaults for budget and time, the settings' model and
// effort, the title's slug (or one from the repository's name when the
// title yields none).
func (s Service) proposeFirstTask(_ context.Context, repo, title, prompt string) (string, error) {
	slug := config.Slugify(title)
	if !vaultfs.SlugRe.MatchString(slug) {
		_, name, _ := strings.Cut(repo, "/")
		slug = config.Slugify(name + " first task")
	}
	if !vaultfs.SlugRe.MatchString(slug) {
		return "", errors.New("the first task's title yields no slug")
	}
	p, err := s.Config.Normalize(config.Proposal{Repo: repo, Prompt: prompt})
	if err != nil {
		return "", err
	}
	err = s.Vault.Create(slug, vaultfs.NewProject{Title: title, Request: p.Prompt, Repo: p.Repo, Base: p.Base, Model: s.Config.Model,
		Effort: s.Config.Effort, Source: "form", BudgetUSD: p.BudgetUSD, TimeLimitMin: p.TimeLimitMin, ThreadBudgetUSD: p.ThreadBudgetUSD})
	switch {
	case errors.Is(err, vaultfs.ErrExists):
		return slug, projects.ErrTaskExists
	case err != nil:
		return "", err
	}
	s.logger().Info("coder.propose", "slug", slug, "repo", p.Repo, "base", p.Base, "budget_usd", p.BudgetUSD, "time_limit_min", p.TimeLimitMin,
		"thread_budget_usd", p.ThreadBudgetUSD, "source", "form", "first_task", true)
	return slug, nil
}
