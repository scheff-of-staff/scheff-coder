package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/makerkey"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
)

// The maker App, for the dashboard's setup page: what is configured
// (ids and the owner, and the key in use by its fingerprint, never the
// key), on request GitHub's word that the key and the installation are
// what the settings say and that the coding App could run a project
// made there, and a key pasted on the page (package makerkey): proven
// with GitHub before it is kept, sealed on the data folder, in use at
// once. Only the dashboard's token may change the key, with the login
// its sign-in let in; no route shows one. The dashboard can make the
// maker App itself the same way (POST /maker/app/manifest, then POST
// /maker/app with the code GitHub sends back): GitHub hands the App's
// key to this service, never to a page.

// OperatorHeader carries the login the dashboard's sign-in let in: a
// key change says who made it.
const OperatorHeader = "X-Coder-Operator"

// makerCheckTimeout bounds the maker App's GitHub calls (and a pasted
// key's); the coding App's reach check that follows brings its own
// bound.
const makerCheckTimeout = 20 * time.Second

// maxKeyBody is a key request's size: a PEM is under 4 KiB.
const maxKeyBody = 16 << 10

// maxAppBody is a maker App request's size: a return address or a code.
const maxAppBody = 4 << 10

// What keyAuth admits, for its words.
const (
	keyChanges = "key changes"
	appChanges = "maker App changes"
)

// operatorRe is a login as it can travel in a header: printable, no
// spaces.
var operatorRe = regexp.MustCompile(`^[\x21-\x7e]{1,254}$`)

// registerMaker adds GET /maker, POST /maker/check, POST and DELETE
// /maker/key, and POST /maker/app/manifest and /maker/app.
func (s Service) registerMaker(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}

	mux.HandleFunc("GET /maker", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		out := map[string]any{"on": false, "off": s.projectsOff()}
		if s.Projects != nil {
			created := 0
			if s.Config.Created != nil {
				created = len(s.Config.Created())
			}
			m := s.Projects.Maker
			id, inst := m.App.IDs()
			out = map[string]any{"on": s.projectsOn(), "app_id": id, "installation_id": inst, "installed": inst != "", "owner": m.Owner,
				"key": "", "created": created}
			if m.App.HasKey() {
				out["key"] = "set"
			}
			if !s.projectsOn() {
				out["off"] = s.projectsOff()
			}
		}
		s.keyStatus(out)
		writeJSON(w, 200, out)
	})

	mux.HandleFunc("POST /maker/check", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		// Not projectsOn: the check is how an App made on the dashboard
		// finds its installation.
		if !s.makerReady() {
			writeJSON(w, 503, map[string]string{"error": "new projects are off: " + s.projectsOff()})
			return
		}
		m := s.Projects.Maker
		ctx, cancel := context.WithTimeout(r.Context(), makerCheckTimeout)
		defer cancel()
		info, err := m.App.Identity(ctx)
		if err != nil {
			s.logger().Warn("coder.maker_check", "ok", false, "step", "app", "err", err.Error())
			writeJSON(w, 502, map[string]any{"ok": false, "error": "GitHub didn't accept the maker App's key: " + err.Error(), "held": s.heldKeys(ctx)})
			return
		}
		app := map[string]any{"id": info.ID, "slug": info.Slug, "name": info.Name, "owner": info.Owner.Login, "url": info.HTMLURL,
			"settings_url": info.SettingsURL(), "permissions": info.Permissions}
		inst, err := s.installation(ctx)
		if err != nil {
			s.logger().Warn("coder.maker_check", "ok", false, "step", "installation", "err", err.Error())
			out := map[string]any{"ok": false, "app": app, "held": s.heldKeys(ctx)}
			_, instID := m.App.IDs()
			switch {
			case errors.Is(err, makerkey.ErrNotInstalled):
				out["error"], out["install_url"] = err.Error(), github.InstallURL(info.Slug)
			case instID != "":
				out["error"] = "GitHub has no installation " + instID + " for this App: " + err.Error()
			default:
				out["error"] = "couldn't ask GitHub where the maker App is installed: " + err.Error()
			}
			writeJSON(w, 502, out)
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
		// The keys held besides the one in use: after one is deleted on
		// the App's page, this is where the page sees it took.
		held := s.heldKeys(ctx)
		s.logger().Info("coder.maker_check", "ok", len(notes) == 0, "notes", len(notes), "app", info.Slug, "held", len(held))
		writeJSON(w, 200, map[string]any{"ok": len(notes) == 0, "app": app, "notes": notes, "held": held, "checked_at": s.now().UTC().Format(time.RFC3339),
			"installation": map[string]any{"id": inst.ID, "account": inst.Account.Login, "repository_selection": inst.RepositorySelection, "permissions": inst.Permissions}})
	})

	mux.HandleFunc("POST /maker/key", func(w http.ResponseWriter, r *http.Request) {
		by, ok := s.keyAuth(w, r, keyChanges)
		if !ok {
			return
		}
		var body struct {
			PEM     string `json:"pem"`
			DryRun  bool   `json:"dry_run"`
			Confirm string `json:"confirm"`
		}
		if err := decode(w, r, maxKeyBody, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with pem, and dry_run or confirm (at most 16 KiB)"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), makerCheckTimeout)
		defer cancel()
		res, err := s.Keys.Replace(ctx, makerkey.Request{PEM: body.PEM, By: by, Confirm: body.Confirm, DryRun: body.DryRun})
		if err != nil {
			writeKeyError(w, err)
			return
		}
		writeJSON(w, 200, keyResult(res))
	})

	mux.HandleFunc("DELETE /maker/key", func(w http.ResponseWriter, r *http.Request) {
		by, ok := s.keyAuth(w, r, keyChanges)
		if !ok {
			return
		}
		var body struct {
			Confirm string `json:"confirm"`
		}
		if err := decode(w, r, maxKeyBody, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with confirm, the fingerprint of the key in use"})
			return
		}
		res, err := s.Keys.Remove(by, body.Confirm)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		writeJSON(w, 200, keyResult(res))
	})

	// The maker App's manifest, for the dashboard's page to post to
	// GitHub's new-App form. Nothing changes until GitHub sends the code.
	mux.HandleFunc("POST /maker/app/manifest", func(w http.ResponseWriter, r *http.Request) {
		by, ok := s.keyAuth(w, r, appChanges)
		if !ok {
			return
		}
		var body struct {
			RedirectURL string `json:"redirect_url"`
		}
		if err := decode(w, r, maxAppBody, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with redirect_url, the dashboard's address GitHub sends the code back to"})
			return
		}
		m, err := s.Keys.Manifest(body.RedirectURL)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		s.logger().Info("coder.maker_app", "action", "manifest", "by", by, "owner", m.Owner, "name", m.Name)
		writeJSON(w, 200, map[string]any{"post_to": m.PostTo, "manifest": m.JSON, "owner": m.Owner, "name": m.Name})
	})

	// The code GitHub sent back: the App it made and the App's key, kept
	// and in use at once. A refused App is named with its settings page,
	// to delete it there.
	mux.HandleFunc("POST /maker/app", func(w http.ResponseWriter, r *http.Request) {
		by, ok := s.keyAuth(w, r, appChanges)
		if !ok {
			return
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := decode(w, r, maxAppBody, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with code, the one GitHub sent back"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), makerCheckTimeout)
		defer cancel()
		made, err := s.Keys.Create(ctx, body.Code, by)
		if stray := makerkey.StrayApp(err); stray != nil {
			writeJSON(w, 422, map[string]any{"error": err.Error(), "app": map[string]any{"slug": stray.Slug, "owner": stray.Owner, "settings_url": stray.SettingsURL}})
			return
		}
		if err != nil {
			writeKeyError(w, err)
			return
		}
		id, _ := strconv.ParseInt(made.ID, 10, 64)
		writeJSON(w, 200, map[string]any{"ok": true, "changed": true, "fingerprint": made.Fingerprint, "replaced": made.Replaced,
			"app": map[string]any{"id": id, "slug": made.Slug, "name": made.Name, "owner": made.Owner, "url": made.HTMLURL,
				"settings_url": made.SettingsURL, "install_url": made.InstallURL}})
	})
}

// installation is GitHub's word on the maker App's installation: through
// the keeper, which finds and records an App made on the dashboard's,
// or by the deploy's id when there is no keeper.
func (s Service) installation(ctx context.Context) (github.InstallationInfo, error) {
	if s.Keys != nil {
		return s.Keys.Installation(ctx)
	}
	_, inst := s.Projects.Maker.App.IDs()
	return s.Projects.Maker.App.Installation(ctx, inst)
}

// keyAuth admits a key change or a maker App change (what names it),
// or answers the request itself: the dashboard's token, never the
// service's, with the login the dashboard's sign-in let in.
func (s Service) keyAuth(w http.ResponseWriter, r *http.Request, what string) (string, bool) {
	if !authed(s.Tokens, r) {
		writeJSON(w, 401, map[string]string{"error": "missing or invalid " + Header})
		return "", false
	}
	if s.Dashboard == "" {
		writeJSON(w, 503, map[string]string{"error": what + " are off: they are taken with the dashboard's token, and CODER_DASHBOARD_TOKEN is not set"})
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(Header)), []byte(s.Dashboard)) != 1 {
		writeJSON(w, 403, map[string]string{"error": what + " are taken with the dashboard's token only, from its signed-in page"})
		return "", false
	}
	by := r.Header.Get(OperatorHeader)
	if !operatorRe.MatchString(by) {
		writeJSON(w, 400, map[string]string{"error": OperatorHeader + " must name the signed-in operator: 1 to 254 printable characters, no spaces"})
		return "", false
	}
	if s.Keys == nil {
		writeJSON(w, 503, map[string]string{"error": what + " are off: " + s.keysOff()})
		return "", false
	}
	return by, true
}

// keysOff is why there is no keeper.
func (s Service) keysOff() string {
	if s.Projects != nil {
		return "this service keeps no key of its own"
	}
	return s.projectsOff()
}

// keyStatus adds the key's status to GET /maker's answer. key_writes is
// always there: a dashboard tells by it that this service takes keys.
func (s Service) keyStatus(out map[string]any) {
	if s.Keys == nil {
		out["key_writes"] = "off: " + s.keysOff()
		out["app_writes"] = "off: " + s.keysOff()
		return
	}
	st := s.Keys.Status()
	writes, appWrites := st.Writes, st.AppWrites
	if s.Dashboard == "" {
		if writes == "on" {
			writes = "off: CODER_DASHBOARD_TOKEN is not set"
		}
		if appWrites == "on" {
			appWrites = "off: CODER_DASHBOARD_TOKEN is not set"
		}
	}
	out["key_writes"] = writes
	out["app_writes"] = appWrites
	out["app_source"] = st.AppSource
	out["deploy_app_id"] = st.DeployApp
	if a := st.App; a != nil {
		out["app_slug"], out["app_name"], out["app_created_at"], out["app_created_by"] = a.Slug, a.Name, a.CreatedAt, a.CreatedBy
		out["settings_url"] = github.AppSettingsURL(a.Owner, "Organization", a.Slug)
		if st.Installation == "" {
			out["install_url"] = github.InstallURL(a.Slug)
		}
	}
	out["key_source"] = st.Source
	out["fingerprint"] = st.Fingerprint
	out["key_set_at"] = st.SetAt
	out["key_set_by"] = st.SetBy
	out["deploy_fingerprint"] = st.Deploy
	out["previous_fingerprint"] = st.Previous
	out["key_problem"] = st.Problem
	out["history"] = st.History
}

// heldKeys is GitHub's word on the keys held besides the one in use.
func (s Service) heldKeys(ctx context.Context) []makerkey.Held {
	if s.Keys == nil {
		return []makerkey.Held{}
	}
	return s.Keys.CheckHeld(ctx)
}

func keyResult(res makerkey.Result) map[string]any {
	out := map[string]any{"ok": true, "changed": res.Changed, "dry_run": res.DryRun, "in_use": res.InUse, "previous": res.Previous}
	if res.Fingerprint != "" {
		out["fingerprint"] = res.Fingerprint
	}
	if res.App.ID != 0 {
		out["app"] = map[string]any{"id": res.App.ID, "slug": res.App.Slug, "name": res.App.Name, "owner": res.App.Owner.Login,
			"url": res.App.HTMLURL, "settings_url": res.App.SettingsURL()}
	}
	return out
}

// writeKeyError answers a refused key request with its status.
func writeKeyError(w http.ResponseWriter, err error) {
	code, msg := 500, err.Error()
	switch {
	case errors.Is(err, makerkey.ErrOff):
		code = 503
	case errors.Is(err, makerkey.ErrInput):
		code = 400
	case errors.Is(err, makerkey.ErrConfirm), errors.Is(err, makerkey.ErrNothing):
		code = 409
	case errors.Is(err, makerkey.ErrRefused):
		code = 422
	case errors.Is(err, makerkey.ErrGitHub):
		code = 502
	case errors.Is(err, makerkey.ErrBusy):
		code = 429
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(makerkey.Wait(err).Seconds())))))
	default:
		msg = "the key couldn't be kept: " + msg
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
