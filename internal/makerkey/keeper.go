package makerkey

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// Where the key in use came from.
const (
	SourceDashboard = "dashboard"
	SourceDeploy    = "deploy"
)

// The kinds of refusal; the routes answer each with its own status.
var (
	ErrOff     = errors.New("key changes are off")
	ErrInput   = errors.New("not a key request")
	ErrConfirm = errors.New("not confirmed")
	ErrNothing = errors.New("nothing to change")
	ErrRefused = errors.New("refused by GitHub")
	ErrGitHub  = errors.New("GitHub out of reach")
	ErrBusy    = errors.New("too many key requests")
	// ErrNotInstalled is a maker App made from the dashboard that isn't
	// installed on the organisation yet: new projects wait for it.
	ErrNotInstalled = errors.New("the maker App is not installed")
)

// Error is a refusal: its kind (errors.Is) and its words.
type Error struct {
	Kind  error
	Msg   string
	wait  time.Duration
	stray *Stray
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Kind }

func fail(kind error, format string, args ...any) error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}

// Wait is how long a request turned away for being one too many must
// wait; 0 for any other error.
func Wait(err error) time.Duration {
	var e *Error
	if errors.As(err, &e) {
		return e.wait
	}
	return 0
}

const (
	defaultLimit  = 10
	defaultWindow = time.Hour
	historyLen    = 10
)

// Keeper is the maker App's key while the service runs: the deploy's,
// or one set from the dashboard and kept in Store, which wins. It
// replaces the key in the App in place, so a new project being made
// carries on with the new one: GitHub said it is the same App's.
//
// It keeps the maker App itself too, when one was made from the
// dashboard (app.go): that App, its key and its installation win over
// the deploy's, and removing it goes back to the deploy's.
type Keeper struct {
	App    *github.App
	Deploy *rsa.PrivateKey // the deploy's key (CODER_MAKER_APP_KEY); nil when it has none
	Store  *Store          // nil: key changes are off, and Off says why
	Off    string
	// Owner is the organisation new projects are made in
	// (new_repo_owner): an App made from the dashboard must be on it.
	Owner string
	// CodingID is the coding App's id: an App made from the dashboard
	// must be another.
	CodingID string
	// DeployID and DeployInstallation are the deploy's maker App
	// (CODER_MAKER_APP_ID, CODER_MAKER_INSTALLATION_ID), "" when the
	// deploy names none. Both empty: the App's ids when Start first runs.
	DeployID           string
	DeployInstallation string
	// Dir is the data folder, to say so when Store is nil and a key set
	// from the dashboard is stored there all the same.
	Dir    string
	Limit  int           // key requests per Window; 0 means 10
	Window time.Duration // 0 means an hour
	Logger *slog.Logger
	Now    func() time.Time

	writing    sync.Mutex // one change at a time, GitHub's answer included
	mu         sync.Mutex // the fields below
	source     string     // SourceDashboard, SourceDeploy, or "" for no key
	current    *Sealed    // the dashboard's key, when it is in use
	prev       *Sealed    // the dashboard key it replaced, until GitHub refuses that one
	deployFP   string
	problem    string
	recent     []time.Time
	resolved   bool       // deployID and deployInst are set
	deployID   string     // the deploy's maker App, "" for none
	deployInst string     // and its installation
	app        *AppRecord // the App made from the dashboard, when it is in use
	appID      string     // and its id
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *Keeper) log() *slog.Logger {
	if k.Logger != nil {
		return k.Logger
	}
	return slog.Default()
}

// Start puts the maker App and its key in use as the service starts:
// an App made from the dashboard when it is stored and its key opens
// with the seal; else the deploy's App, with the key set from the
// dashboard when it is stored for that App and opens, else the deploy's
// key. GitHub isn't asked: Check on GitHub does that.
func (k *Keeper) Start() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.resolved {
		k.deployID, k.deployInst = k.DeployID, k.DeployInstallation
		if k.deployID == "" && k.deployInst == "" {
			k.deployID, k.deployInst = k.App.IDs()
		}
		k.resolved = true
	}
	k.deployFP = github.Fingerprint(k.Deploy)
	k.current, k.prev, k.problem = nil, nil, ""
	k.useDeployLocked()
	switch {
	case k.Store == nil:
		if k.Dir != "" && Stranded(k.Dir) {
			k.problem = "a key or a maker App set from the dashboard is stored, but " + k.offReason() + k.fallback()
		}
	default:
		rec, err := k.Store.Load()
		switch {
		case err != nil:
			k.problem = "the key set from the dashboard can't be read (" + err.Error() + ")" + k.fallback()
		case rec == nil || rec.Key == nil:
		case rec.App != nil:
			key, err := k.Store.Unseal(rec.AppID, rec.Key)
			if err != nil {
				k.problem = "the maker App " + rec.App.Slug + " made on the dashboard has a key that doesn't open with this CODER_MAKER_KEY_SEAL (was it changed?)" + k.appFallback()
				break
			}
			a := *rec.App
			k.App.SetApp(rec.AppID, a.Installation, key)
			k.source, k.current, k.prev, k.app, k.appID = SourceDashboard, rec.Key, rec.Previous, &a, rec.AppID
		case rec.AppID != k.deployID:
			names := "names App " + k.deployID
			if k.deployID == "" {
				names = "names no maker App"
			}
			k.problem = fmt.Sprintf("the key set from the dashboard is for App %s, but the deploy %s%s", rec.AppID, names, k.fallback())
		default:
			key, err := k.Store.Unseal(rec.AppID, rec.Key)
			if err != nil {
				k.problem = "the key set from the dashboard doesn't open with this CODER_MAKER_KEY_SEAL (was it changed?)" + k.fallback()
				break
			}
			k.App.SetKey(key)
			k.source, k.current, k.prev = SourceDashboard, rec.Key, rec.Previous
		}
	}
	if k.problem != "" {
		k.log().Warn("coder.maker_key_set_aside", "reason", k.problem)
	}
	id, inst := k.App.IDs()
	k.log().Info("coder.maker_key_in_use", "source", k.source, "fingerprint", k.inUseLocked(), "writes", k.writesLocked(),
		"app", id, "app_source", k.appSourceLocked(), "installation", inst)
}

// useDeployLocked puts the deploy's App and key in use.
func (k *Keeper) useDeployLocked() {
	k.App.SetApp(k.deployID, k.deployInst, k.Deploy)
	k.source, k.app, k.appID = "", nil, ""
	if k.Deploy != nil {
		k.source = SourceDeploy
	}
}

// appSourceLocked is where the maker App in use came from: SourceDashboard,
// SourceDeploy, or "" for none.
func (k *Keeper) appSourceLocked() string {
	switch id, _ := k.App.IDs(); {
	case k.app != nil:
		return SourceDashboard
	case id != "":
		return SourceDeploy
	}
	return ""
}

func (k *Keeper) appFallback() string {
	if k.deployID != "" {
		return "; the deploy's App " + k.deployID + " is in use"
	}
	return "; no maker App is in use"
}

func (k *Keeper) fallback() string {
	if k.Deploy != nil {
		return "; the deploy's key is in use"
	}
	return "; no key is in use"
}

func (k *Keeper) offReason() string {
	if k.Off != "" {
		return k.Off
	}
	return "there is no key store"
}

func (k *Keeper) writesLocked() string {
	if k.Store == nil {
		return "off: " + k.offReason()
	}
	return "on"
}

func (k *Keeper) inUseLocked() string {
	switch k.source {
	case SourceDashboard:
		return k.current.Fingerprint
	case SourceDeploy:
		return k.deployFP
	}
	return ""
}

// Status is the key as the setup page shows it. Fingerprints only.
type Status struct {
	Source      string // SourceDashboard, SourceDeploy, or "" for no key
	Fingerprint string // the key in use
	SetAt       string // the dashboard's key: when and by whom
	SetBy       string
	Deploy      string // the deploy's key, in use or not
	Previous    string // the dashboard key the one in use replaced, until GitHub refuses it
	Writes      string // "on", or "off: " and why
	Problem     string // a stored key set aside, and why
	History     []Entry

	// The maker App in use: where it came from (SourceDashboard,
	// SourceDeploy, or "" for none), the App made from the dashboard when
	// it is that one, its id and installation, the deploy's App, and
	// whether an App can be made from the dashboard ("on", or "off: " and
	// why).
	AppSource    string
	App          *AppRecord
	AppID        string
	Installation string
	DeployApp    string
	AppWrites    string
}

// Status says which key is in use and what changed it lately.
func (k *Keeper) Status() Status {
	k.mu.Lock()
	st := Status{Source: k.source, Fingerprint: k.inUseLocked(), Deploy: k.deployFP, Writes: k.writesLocked(), Problem: k.problem,
		AppSource: k.appSourceLocked(), DeployApp: k.deployID, AppWrites: k.appWritesLocked()}
	st.AppID, st.Installation = k.App.IDs()
	if k.app != nil {
		a := *k.app
		st.App = &a
	}
	if k.current != nil {
		st.SetAt, st.SetBy = k.current.SetAt, k.current.SetBy
	}
	if k.prev != nil {
		st.Previous = k.prev.Fingerprint
	}
	k.mu.Unlock()
	st.History = []Entry{}
	if k.Store != nil {
		h, err := k.Store.History(historyLen)
		if err != nil {
			k.log().Warn("coder.maker_key_history", "err", err.Error())
		} else {
			st.History = h
		}
	}
	return st
}

// allow counts a key request against the limit, refused ones too.
func (k *Keeper) allow() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	limit, window := k.Limit, k.Window
	if limit <= 0 {
		limit = defaultLimit
	}
	if window <= 0 {
		window = defaultWindow
	}
	now := k.now()
	kept := k.recent[:0]
	for _, t := range k.recent {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	k.recent = kept
	if len(k.recent) >= limit {
		wait := window - now.Sub(k.recent[0])
		per := "an hour"
		if window != time.Hour {
			per = "in " + window.String()
		}
		mins := int((wait + time.Minute - 1) / time.Minute)
		return &Error{Kind: ErrBusy, Msg: fmt.Sprintf("too many key requests: at most %d %s; try again in %d min", limit, per, mins), wait: wait}
	}
	k.recent = append(k.recent, now)
	return nil
}

// Request is a key pasted on the dashboard: dry run first, then the
// same key with the fingerprint the dry run showed as Confirm.
type Request struct {
	PEM     string
	By      string // the operator's login, from the dashboard's sign-in
	Confirm string
	DryRun  bool
}

// Result is what a key request did.
type Result struct {
	Changed     bool
	DryRun      bool
	App         github.AppInfo // GitHub's word on whose key it is
	Fingerprint string         // the pasted key's
	InUse       string         // the key in use afterwards
	Previous    string         // the key it replaced, when Changed
}

// Replace proves a pasted key with GitHub, signing GET /app with it: it
// is taken only when GitHub answers as this App. A dry run stops there;
// otherwise the key is sealed, stored and put in use at once, and the
// change is audited. Nothing changes unless all of it works.
func (k *Keeper) Replace(ctx context.Context, req Request) (Result, error) {
	if k.Store == nil {
		return Result{}, fail(ErrOff, "key changes are off: %s", k.offReason())
	}
	if id, _ := k.App.IDs(); id == "" {
		return Result{}, fail(ErrNothing, "there is no maker App yet to set a key for: make it on the Coding setup page first")
	}
	if err := k.allow(); err != nil {
		return Result{}, err
	}
	if req.By == "" {
		return Result{}, fail(ErrInput, "the request doesn't say who asked")
	}
	key, err := github.ParseKey(req.PEM)
	if err != nil {
		return Result{}, fail(ErrInput, "that isn't a private key as GitHub makes them (%s)", strings.TrimPrefix(err.Error(), "github app key: "))
	}
	fp := github.Fingerprint(key)

	k.writing.Lock()
	defer k.writing.Unlock()
	k.mu.Lock()
	inUse := k.inUseLocked()
	k.mu.Unlock()
	id, _ := k.App.IDs()
	if id == "" {
		return Result{}, fail(ErrNothing, "there is no maker App yet to set a key for: make it on the Coding setup page first")
	}
	if fp == inUse {
		return Result{}, fail(ErrNothing, "this is the key in use already (%s)", fp)
	}
	if !req.DryRun && req.Confirm != fp {
		return Result{}, fail(ErrConfirm, "confirm with the fingerprint the check showed: this key is %s", fp)
	}
	info, err := k.App.IdentityWith(ctx, key)
	switch {
	case github.Refused(err):
		reason := "GitHub didn't accept this key for App " + id + ": it isn't one of that App's keys, or it was deleted on the App's page"
		k.audit(Entry{Action: "refused", By: req.By, Fingerprint: fp, Reason: reason})
		return Result{}, fail(ErrRefused, "%s", reason)
	case err != nil:
		k.log().Warn("coder.maker_key", "action", "replace", "ok", false, "step", "github", "by", req.By, "fingerprint", fp, "err", err.Error())
		return Result{}, fail(ErrGitHub, "couldn't ask GitHub about this key: %s", err.Error())
	case strconv.FormatInt(info.ID, 10) != id:
		reason := fmt.Sprintf("GitHub says this key is App %d's, not App %s's", info.ID, id)
		k.audit(Entry{Action: "refused", By: req.By, Fingerprint: fp, Reason: reason})
		return Result{}, fail(ErrRefused, "%s", reason)
	}
	res := Result{DryRun: req.DryRun, App: info, Fingerprint: fp, InUse: inUse}
	if req.DryRun {
		return res, nil
	}

	box, err := k.Store.Seal(id, key, k.now(), req.By)
	if err != nil {
		return Result{}, fmt.Errorf("sealing the key: %w", err)
	}
	k.mu.Lock()
	var prev *Sealed
	if k.source == SourceDashboard {
		prev = k.current
	}
	if err := k.Store.Save(&Record{AppID: id, Key: box, Previous: prev, App: k.appCopyLocked()}); err != nil {
		k.mu.Unlock()
		return Result{}, fmt.Errorf("storing the key: %w", err)
	}
	k.App.SetKey(key)
	k.source, k.current, k.prev = SourceDashboard, box, prev
	k.mu.Unlock()
	k.audit(Entry{Action: "replace", By: req.By, Fingerprint: fp, Previous: inUse, OK: true})
	res.Changed, res.InUse, res.Previous = true, fp, inUse
	return res, nil
}

// Remove goes back to the deploy's key: the key set from the dashboard
// is deleted from the data folder. confirm is its fingerprint, as the
// page showed it. Without a deploy key the App is left with none, and
// new projects stop until a key comes. With an App made from the
// dashboard in use, it goes back to the deploy's App and key the same
// way (the App stays on GitHub, to delete there), or to no App.
func (k *Keeper) Remove(by, confirm string) (Result, error) {
	if k.Store == nil {
		return Result{}, fail(ErrOff, "key changes are off: %s", k.offReason())
	}
	if err := k.allow(); err != nil {
		return Result{}, err
	}
	if by == "" {
		return Result{}, fail(ErrInput, "the request doesn't say who asked")
	}
	k.writing.Lock()
	defer k.writing.Unlock()
	k.mu.Lock()
	if k.source != SourceDashboard {
		k.mu.Unlock()
		return Result{}, fail(ErrNothing, "no key set from the dashboard is in use: there is nothing to remove")
	}
	cur := k.current.Fingerprint
	if confirm != cur {
		k.mu.Unlock()
		return Result{}, fail(ErrConfirm, "confirm with the fingerprint of the key in use (%s)", cur)
	}
	if err := k.Store.Remove(); err != nil {
		k.mu.Unlock()
		return Result{}, fmt.Errorf("removing the stored key: %w", err)
	}
	e := Entry{Action: "remove", By: by, Previous: cur, OK: true}
	if k.app != nil {
		e.App, e.Slug = k.appID, k.app.Slug
		e.Reason = "the maker App " + k.app.Slug + " made on the dashboard is no longer used (it stays on GitHub); " + strings.TrimPrefix(k.appFallback(), "; ")
		k.useDeployLocked()
	} else {
		k.App.SetKey(k.Deploy)
		k.source = ""
		if k.Deploy != nil {
			k.source = SourceDeploy
		}
	}
	k.current, k.prev = nil, nil
	deploy := k.deployFP
	k.mu.Unlock()
	e.Fingerprint = deploy
	k.audit(e)
	return Result{Changed: true, InUse: deploy, Previous: cur}, nil
}

// Held is a key the service holds besides the one in use, and GitHub's
// word on it.
type Held struct {
	// Role is "previous", the dashboard key the one in use replaced, or
	// "deploy", the deploy's key while the dashboard's is in use.
	Role        string `json:"role"`
	Fingerprint string `json:"fingerprint"`
	Accepted    bool   `json:"accepted"` // GitHub still takes it
	Dropped     bool   `json:"dropped"`  // GitHub refused it and the service deleted its copy
	Err         string `json:"error,omitempty"`
}

// CheckHeld asks GitHub about each key the service holds besides the
// one in use: after a key is deleted on the App's page, this is where
// the dashboard sees it took. A replaced dashboard key GitHub refuses is
// deleted; the deploy's key is the deploy's, and only reported.
func (k *Keeper) CheckHeld(ctx context.Context) []Held {
	k.mu.Lock()
	prev, dashboard, deployID := k.prev, k.source == SourceDashboard, k.deployID
	k.mu.Unlock()
	id, _ := k.App.IDs()
	out := []Held{}
	if prev != nil && k.Store != nil {
		h := Held{Role: "previous", Fingerprint: prev.Fingerprint}
		key, err := k.Store.Unseal(id, prev)
		if err != nil {
			h.Err = "the service's copy doesn't open: " + err.Error()
		} else {
			_, err = k.App.IdentityWith(ctx, key)
			switch {
			case err == nil:
				h.Accepted = true
			case github.Refused(err):
				h.Dropped = k.dropPrevious(prev)
			default:
				h.Err = err.Error()
			}
		}
		out = append(out, h)
	}
	if dashboard && k.Deploy != nil && deployID != "" {
		// Asked as the deploy's App, which need not be the one in use.
		h := Held{Role: "deploy", Fingerprint: k.deployFP}
		_, err := k.App.IdentityAs(ctx, deployID, k.Deploy)
		switch {
		case err == nil:
			h.Accepted = true
		case !github.Refused(err):
			h.Err = err.Error()
		}
		out = append(out, h)
	}
	return out
}

// dropPrevious deletes the replaced key once GitHub refuses it, and says
// whether it did: a change in the meantime leaves the record alone.
func (k *Keeper) dropPrevious(prev *Sealed) bool {
	k.writing.Lock()
	defer k.writing.Unlock()
	k.mu.Lock()
	if k.prev != prev || k.current == nil {
		k.mu.Unlock()
		return false
	}
	id, _ := k.App.IDs()
	if err := k.Store.Save(&Record{AppID: id, Key: k.current, App: k.appCopyLocked()}); err != nil {
		k.mu.Unlock()
		k.log().Error("coder.maker_key", "action", "previous-revoked", "ok", false, "err", err.Error())
		return false
	}
	k.prev = nil
	k.mu.Unlock()
	k.audit(Entry{Action: "previous-revoked", Fingerprint: prev.Fingerprint, OK: true, Reason: "GitHub refuses it; the service deleted its copy"})
	return true
}

// audit writes e to the log and to the audit file.
func (k *Keeper) audit(e Entry) {
	e.At = k.now().UTC().Format(time.RFC3339)
	if e.App == "" {
		e.App, _ = k.App.IDs()
	}
	attrs := []any{"action", e.Action, "by", e.By, "app", e.App, "fingerprint", e.Fingerprint, "previous", e.Previous, "ok", e.OK}
	if e.Slug != "" {
		attrs = append(attrs, "slug", e.Slug)
	}
	if e.Reason != "" {
		attrs = append(attrs, "reason", e.Reason)
	}
	if e.OK {
		k.log().Info("coder.maker_key", attrs...)
	} else {
		k.log().Warn("coder.maker_key", attrs...)
	}
	if k.Store != nil {
		if err := k.Store.Append(e); err != nil {
			k.log().Error("coder.maker_key_audit", "err", err.Error())
		}
	}
}

// appCopyLocked is a copy of the App made from the dashboard, for a
// record; nil when the deploy's App is in use.
func (k *Keeper) appCopyLocked() *AppRecord {
	if k.app == nil {
		return nil
	}
	a := *k.app
	return &a
}
