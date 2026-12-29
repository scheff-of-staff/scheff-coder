package makerkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// The maker App made from the dashboard (README, "Making the maker App
// from the dashboard"), by GitHub's App manifest flow. The dashboard's
// page posts Manifest to GitHub's new-App form; GitHub makes the App and
// sends the operator back with a code; Create trades the code for the
// App and its key. The key goes from GitHub to this service, is sealed
// like a key set from the dashboard and is in use at once, the App with
// it; GitHub is asked where the App is installed when that is first
// needed. An App on another owner, with other permissions, or the
// coding App itself is refused and named, so it can be deleted on
// GitHub.

// maxAppName is the longest App name GitHub takes.
const maxAppName = 34

// maxReturn is the longest return address a manifest takes.
const maxReturn = 512

// noOwner is why no App can be made without an organisation for new
// projects.
const noOwner = "new projects have no organisation: new_repo_owner is not set in the settings"

// Manifest is what the dashboard's page posts to GitHub: the form's
// address, and the manifest as the form's manifest field takes it.
type Manifest struct {
	PostTo string
	JSON   string
	Owner  string
	Name   string // the App's name, which the operator can change on GitHub's page
}

// Made is the maker App GitHub made from the manifest, now in use.
type Made struct {
	ID          string
	Slug        string
	Name        string
	Owner       string
	HTMLURL     string
	SettingsURL string
	InstallURL  string
	Fingerprint string // its key's
	Replaced    string // the App in use before, "" for none
}

// Stray is an App GitHub made that this service won't use: its name, its
// owner, and the settings page to delete it on.
type Stray struct {
	Slug        string
	Owner       string
	SettingsURL string
}

// StrayApp is the App a refusal names, or nil.
func StrayApp(err error) *Stray {
	var e *Error
	if errors.As(err, &e) && e.stray != nil {
		s := *e.stray
		return &s
	}
	return nil
}

// appWritesLocked says whether an App can be made from the dashboard:
// "on", or "off: " and why.
func (k *Keeper) appWritesLocked() string {
	switch {
	case k.Store == nil:
		return "off: " + k.offReason()
	case k.Owner == "":
		return "off: " + noOwner
	}
	return "on"
}

func (k *Keeper) appWrites() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.appWritesLocked()
}

// Manifest is the maker App's manifest for GitHub's new-App form on the
// owner, sending the operator back to redirectURL. It changes nothing
// and asks GitHub nothing: GitHub makes the App when the operator says
// so on GitHub's own page.
func (k *Keeper) Manifest(redirectURL string) (Manifest, error) {
	if w := k.appWrites(); w != "on" {
		return Manifest{}, fail(ErrOff, "making the maker App here is %s", w)
	}
	if !validReturn(redirectURL) {
		return Manifest{}, fail(ErrInput, "the return address must be an https address with a host, no user, query or fragment, at most %d characters", maxReturn)
	}
	k.mu.Lock()
	owner := k.Owner
	k.mu.Unlock()
	postTo := github.NewAppURL(owner)
	if postTo == "" {
		return Manifest{}, fail(ErrOff, "making the maker App here is off: new_repo_owner %q is not an organisation name", owner)
	}
	name := k.appName(owner)
	raw, err := json.Marshal(github.MakerManifest(name, redirectURL))
	if err != nil {
		return Manifest{}, err
	}
	return Manifest{PostTo: postTo, JSON: string(raw), Owner: owner, Name: name}, nil
}

// validReturn says raw is a plain https address, as it would be written
// out again: GitHub sends the code there.
func validReturn(raw string) bool {
	if raw == "" || len(raw) > maxReturn {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	return u.String() == raw
}

// appName is the new App's name: <owner>-maker, dated when an App is in
// use already, so the two are told apart on GitHub; the owner is cut
// short to keep within GitHub's 34 characters.
func (k *Keeper) appName(owner string) string {
	suffix := "-maker"
	if id, _ := k.App.IDs(); id != "" {
		suffix += "-" + k.now().UTC().Format("20060102")
	}
	if len(owner)+len(suffix) > maxAppName {
		owner = strings.TrimRight(owner[:maxAppName-len(suffix)], "-")
	}
	return owner + suffix
}

// Create trades GitHub's code for the App it made and the App's key, and
// puts both in use: the key sealed on the data folder with the App,
// audited, the installation still to find. An App this service can't
// use is refused, audited and named (StrayApp), and nothing changes.
func (k *Keeper) Create(ctx context.Context, code, by string) (Made, error) {
	if w := k.appWrites(); w != "on" {
		return Made{}, fail(ErrOff, "making the maker App here is %s", w)
	}
	if err := k.allow(); err != nil {
		return Made{}, err
	}
	if by == "" {
		return Made{}, fail(ErrInput, "the request doesn't say who asked")
	}
	if !github.CodeRe.MatchString(code) {
		return Made{}, fail(ErrInput, "that isn't a code as GitHub gives them")
	}

	k.writing.Lock()
	defer k.writing.Unlock()
	conv, err := k.App.Convert(ctx, code)
	switch {
	case github.IsNotFound(err):
		return Made{}, fail(ErrRefused, "GitHub doesn't know this code: it was used already, or it is more than an hour old. Make the App again from the setup page (if GitHub made one, delete it on its page)")
	case err != nil:
		k.log().Warn("coder.maker_app", "action", "create", "ok", false, "step", "github", "by", by, "err", err.Error())
		return Made{}, fail(ErrGitHub, "couldn't collect the App from GitHub: %s", err.Error())
	}
	id := strconv.FormatInt(conv.ID, 10)
	stray := &Stray{Slug: conv.Slug, Owner: conv.Owner.Login, SettingsURL: github.AppSettingsURL(conv.Owner.Login, conv.Owner.Type, conv.Slug)}
	why := k.refuse(conv, id)
	key, kerr := github.ParseKey(conv.PEM)
	if why == "" && kerr != nil {
		why = "its key doesn't read (" + strings.TrimPrefix(kerr.Error(), "github app key: ") + ")"
	}
	if why != "" {
		reason := "GitHub made the App " + conv.Slug + ", but " + why + ". This service won't use it: delete it on its settings page"
		k.audit(Entry{Action: "app-refused", By: by, App: id, Slug: conv.Slug, Reason: reason})
		return Made{}, &Error{Kind: ErrRefused, Msg: reason, stray: stray}
	}
	fp := github.Fingerprint(key)

	box, err := k.Store.Seal(id, key, k.now(), by)
	if err != nil {
		return Made{}, fmt.Errorf("sealing the App's key: %w (GitHub made the App %s: delete it on its settings page and make it again)", err, conv.Slug)
	}
	a := AppRecord{Slug: conv.Slug, Name: conv.Name, Owner: conv.Owner.Login, CreatedAt: k.now().UTC().Format(time.RFC3339), CreatedBy: by}
	saved := a
	k.mu.Lock()
	replaced, _ := k.App.IDs()
	before := k.app
	if err := k.Store.Save(&Record{AppID: id, Key: box, App: &saved}); err != nil {
		k.mu.Unlock()
		return Made{}, fmt.Errorf("storing the App's key: %w (GitHub made the App %s: delete it on its settings page and make it again)", err, conv.Slug)
	}
	k.App.SetApp(id, "", key)
	k.source, k.current, k.prev, k.app, k.appID, k.problem = SourceDashboard, box, nil, &a, id, ""
	k.mu.Unlock()

	e := Entry{Action: "app-created", By: by, App: id, Slug: conv.Slug, Fingerprint: fp, OK: true}
	switch {
	case replaced != "" && before != nil:
		e.Reason = "in use instead of App " + replaced + " (" + before.Slug + "), made on the dashboard before: delete that one on GitHub"
	case replaced != "":
		e.Reason = "in use instead of the deploy's App " + replaced + ", which stays configured: removing this App goes back to it"
	}
	k.audit(e)
	return Made{ID: id, Slug: conv.Slug, Name: conv.Name, Owner: conv.Owner.Login, HTMLURL: "https://github.com/apps/" + conv.Slug,
		SettingsURL: stray.SettingsURL, InstallURL: github.InstallURL(conv.Slug), Fingerprint: fp, Replaced: replaced}, nil
}

// refuse says why the App GitHub made isn't one this service uses, or "".
func (k *Keeper) refuse(conv github.Conversion, id string) string {
	k.mu.Lock()
	owner, coding := k.Owner, k.CodingID
	k.mu.Unlock()
	switch {
	case coding != "" && id == coding:
		return "it is the coding App, which stays apart from the maker"
	case conv.Owner.Type != "Organization":
		return "it is on the account " + conv.Owner.Login + ", not on an organisation: new projects are made in the organisation " + owner
	case !strings.EqualFold(conv.Owner.Login, owner):
		return "it is on " + conv.Owner.Login + ", and new projects are made in " + owner
	}
	if diff := permDiff(conv.Permissions, github.MakerPermissions()); diff != "" {
		return "its permissions aren't the maker's (" + diff + ")"
	}
	return ""
}

// permDiff names each permission got has that want doesn't, or at
// another level, and each one it lacks; "" when they are the same.
func permDiff(got, want map[string]string) string {
	var names []string
	for n := range got {
		names = append(names, n)
	}
	for n := range want {
		if _, ok := got[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var parts []string
	for _, n := range names {
		g, w := got[n], want[n]
		switch {
		case g == w:
		case w == "":
			parts = append(parts, n+": "+g+" not asked for")
		case g == "":
			parts = append(parts, n+": "+w+" missing")
		default:
			parts = append(parts, n+": "+g+" instead of "+w)
		}
	}
	return strings.Join(parts, "; ")
}

// Installation is GitHub's word on where the maker App in use is
// installed. An App made from the dashboard is looked up on its
// organisation, and the installation found is recorded and used from
// then on (ErrNotInstalled until it is installed there); the deploy's App
// is asked by the installation the deploy names.
func (k *Keeper) Installation(ctx context.Context) (github.InstallationInfo, error) {
	k.mu.Lock()
	app, appID := k.appCopyLocked(), k.appID
	k.mu.Unlock()
	id, inst := k.App.IDs()
	if app == nil {
		if id == "" {
			return github.InstallationInfo{}, fail(ErrNothing, "there is no maker App yet: make it on the Coding setup page")
		}
		return k.App.Installation(ctx, inst)
	}
	info, err := k.App.OrgInstallation(ctx, app.Owner)
	switch {
	case github.IsNotFound(err):
		return github.InstallationInfo{}, fail(ErrNotInstalled, "the maker App %s isn't installed on %s yet: install it on GitHub (All repositories), then Check on GitHub", app.Slug, app.Owner)
	case err != nil:
		return github.InstallationInfo{}, err
	}
	if got := strconv.FormatInt(info.ID, 10); got != inst {
		k.recordInstallation(appID, got, info)
	}
	return info, nil
}

// EnsureInstallation finds the installation of an App made from the
// dashboard when none is known yet; otherwise it asks GitHub nothing.
func (k *Keeper) EnsureInstallation(ctx context.Context) error {
	k.mu.Lock()
	dashboard := k.app != nil
	k.mu.Unlock()
	if _, inst := k.App.IDs(); !dashboard || inst != "" {
		return nil
	}
	_, err := k.Installation(ctx)
	return err
}

// recordInstallation puts the installation found in use and in the
// record, and audits it, unless the App changed meanwhile.
func (k *Keeper) recordInstallation(appID, inst string, info github.InstallationInfo) {
	k.writing.Lock()
	defer k.writing.Unlock()
	k.mu.Lock()
	if k.app == nil || k.appID != appID || k.app.Installation == inst {
		k.mu.Unlock()
		return
	}
	a := *k.app
	a.Installation = inst
	saved := a
	if err := k.Store.Save(&Record{AppID: appID, Key: k.current, Previous: k.prev, App: &saved}); err != nil {
		// In use all the same: GitHub said so. The next start finds it again.
		k.log().Error("coder.maker_app", "action", "installed", "ok", false, "err", err.Error())
	}
	k.app = &a
	k.App.SetInstallation(inst)
	k.mu.Unlock()
	selection := info.RepositorySelection
	if selection == "" {
		selection = "not said"
	}
	k.audit(Entry{Action: "installed", App: appID, Slug: a.Slug, OK: true,
		Reason: fmt.Sprintf("installed on %s as installation %s (repositories: %s)", info.Account.Login, inst, selection)})
}

// MadeApp is the App made from the dashboard while it is in use (a
// copy), or nil: the deploy's App, or none.
func (k *Keeper) MadeApp() *AppRecord {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.appCopyLocked()
}
