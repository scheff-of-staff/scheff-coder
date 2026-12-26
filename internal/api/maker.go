package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/projects"
)

// The maker App, for the dashboard's setup page: what is configured
// (ids and the owner, never the key) and, on request, GitHub's word
// that the key and the installation are what the settings say, and that
// the coding App could run a project made there. The key itself is
// managed where it lives: made and revoked on GitHub's App page, carried
// to the server's secrets store by `make coder-maker-app`. No route here
// takes or shows a key.

// makerCheckTimeout bounds the maker App's two GitHub calls; the coding
// App's reach check that follows brings its own bound.
const makerCheckTimeout = 20 * time.Second

// registerMaker adds GET /maker and POST /maker/check.
func (s Service) registerMaker(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}

	mux.HandleFunc("GET /maker", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		if s.Projects == nil {
			writeJSON(w, 200, map[string]any{"on": false, "off": s.projectsOff()})
			return
		}
		created := 0
		if s.Config.Created != nil {
			created = len(s.Config.Created())
		}
		m := s.Projects.Maker
		writeJSON(w, 200, map[string]any{"on": true, "app_id": m.App.ID, "installation_id": m.App.InstallationID, "owner": m.Owner,
			"key": "set", "created": created})
	})

	mux.HandleFunc("POST /maker/check", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		if s.Projects == nil {
			writeJSON(w, 503, map[string]string{"error": "new projects are off: " + s.projectsOff()})
			return
		}
		m := s.Projects.Maker
		ctx, cancel := context.WithTimeout(r.Context(), makerCheckTimeout)
		defer cancel()
		info, err := m.App.Identity(ctx)
		if err != nil {
			s.logger().Warn("coder.maker_check", "ok", false, "step", "app", "err", err.Error())
			writeJSON(w, 502, map[string]any{"ok": false, "error": "GitHub didn't accept the maker App's key: " + err.Error()})
			return
		}
		app := map[string]any{"id": info.ID, "slug": info.Slug, "name": info.Name, "owner": info.Owner.Login, "url": info.HTMLURL,
			"settings_url": info.SettingsURL(), "permissions": info.Permissions}
		inst, err := m.App.Installation(ctx, m.App.InstallationID)
		if err != nil {
			s.logger().Warn("coder.maker_check", "ok", false, "step", "installation", "err", err.Error())
			writeJSON(w, 502, map[string]any{"ok": false, "app": app, "error": "GitHub has no installation " + m.App.InstallationID + " for this App: " + err.Error()})
			return
		}
		var notes []string
		if !strings.EqualFold(inst.Account.Login, m.Owner) {
			notes = append(notes, "the installation is on "+inst.Account.Login+", not on "+m.Owner+" (new_repo_owner)")
		}
		for _, p := range []struct{ name, level string }{{"administration", "write"}, {"contents", "write"}, {"metadata", "read"}} {
			if got := info.Permissions[p.name]; got != p.level && !(p.level == "read" && got == "write") {
				notes = append(notes, "the App lacks "+p.name+": "+p.level+" (has "+orNone(got)+")")
			}
		}
		if inst.RepositorySelection != "all" {
			notes = append(notes, "installed on selected repositories only: a repository it creates may be outside them")
		}
		// The coding App runs what this App creates, so whether it could
		// reach a new project belongs in the same answer: the question
		// Create's first step asks.
		if err := s.Projects.Reach(m.Owner); err != nil {
			s.logger().Warn("coder.maker_check", "step", "coding app", "err", err.Error())
			notes = append(notes, projects.ReachNote(m.Owner, err))
		}
		if notes == nil {
			notes = []string{}
		}
		s.logger().Info("coder.maker_check", "ok", len(notes) == 0, "notes", len(notes), "app", info.Slug)
		writeJSON(w, 200, map[string]any{"ok": len(notes) == 0, "app": app, "notes": notes, "checked_at": s.now().UTC().Format(time.RFC3339),
			"installation": map[string]any{"id": inst.ID, "account": inst.Account.Login, "repository_selection": inst.RepositorySelection, "permissions": inst.Permissions}})
	})
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
