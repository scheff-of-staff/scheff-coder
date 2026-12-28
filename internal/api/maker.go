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
// its sign-in let in; no route shows one.

// OperatorHeader carries the login the dashboard's sign-in let in: a
// key change says who made it.
const OperatorHeader = "X-Coder-Operator"

// makerCheckTimeout bounds the maker App's GitHub calls (and a pasted
// key's); the coding App's reach check that follows brings its own
// bound.
const makerCheckTimeout = 20 * time.Second

// maxKeyBody is a key request's size: a PEM is under 4 KiB.
const maxKeyBody = 16 << 10

// operatorRe is a login as it can travel in a header: printable, no
// spaces.
var operatorRe = regexp.MustCompile(`^[\x21-\x7e]{1,254}$`)

// registerMaker adds GET /maker, POST /maker/check, and POST and DELETE
// /maker/key.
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
			out = map[string]any{"on": s.projectsOn(), "app_id": m.App.ID, "installation_id": m.App.InstallationID, "owner": m.Owner,
				"key": "", "created": created}
			if s.projectsOn() {
				out["key"] = "set"
			} else {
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
		if !s.projectsOn() {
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
		inst, err := m.App.Installation(ctx, m.App.InstallationID)
		if err != nil {
			s.logger().Warn("coder.maker_check", "ok", false, "step", "installation", "err", err.Error())
			writeJSON(w, 502, map[string]any{"ok": false, "app": app, "error": "GitHub has no installation " + m.App.InstallationID + " for this App: " + err.Error(),
				"held": s.heldKeys(ctx)})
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
		by, ok := s.keyAuth(w, r)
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
		by, ok := s.keyAuth(w, r)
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
}

// keyAuth admits a key change, or answers the request itself: the
// dashboard's token, never the service's, with the login the
// dashboard's sign-in let in.
func (s Service) keyAuth(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !authed(s.Tokens, r) {
		writeJSON(w, 401, map[string]string{"error": "missing or invalid " + Header})
		return "", false
	}
	if s.Dashboard == "" {
		writeJSON(w, 503, map[string]string{"error": "key changes are off: they are taken with the dashboard's token, and CODER_DASHBOARD_TOKEN is not set"})
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(Header)), []byte(s.Dashboard)) != 1 {
		writeJSON(w, 403, map[string]string{"error": "key changes are taken with the dashboard's token only, from its signed-in page"})
		return "", false
	}
	by := r.Header.Get(OperatorHeader)
	if !operatorRe.MatchString(by) {
		writeJSON(w, 400, map[string]string{"error": OperatorHeader + " must name the signed-in operator: 1 to 254 printable characters, no spaces"})
		return "", false
	}
	if s.Keys == nil {
		why := s.projectsOff()
		if s.Projects != nil {
			why = "this service keeps no key of its own"
		}
		writeJSON(w, 503, map[string]string{"error": "key changes are off: " + why})
		return "", false
	}
	return by, true
}

// keyStatus adds the key's status to GET /maker's answer. key_writes is
// always there: a dashboard tells by it that this service takes keys.
func (s Service) keyStatus(out map[string]any) {
	if s.Keys == nil {
		why := s.projectsOff()
		if s.Projects != nil {
			why = "this service keeps no key of its own"
		}
		out["key_writes"] = "off: " + why
		return
	}
	st := s.Keys.Status()
	writes := st.Writes
	if writes == "on" && s.Dashboard == "" {
		writes = "off: CODER_DASHBOARD_TOKEN is not set"
	}
	out["key_writes"] = writes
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
