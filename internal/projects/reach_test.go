package projects

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// A new project is run by the coding App, so before anything is created
// its installation on the owner must be the owner's own and cover every
// repository there: one made a moment later is in no hand-picked list.

type fakeCoding struct {
	ids      map[string]string // owner, lower-case: its installation
	fallback string            // the default installation
	insts    map[string]github.InstallationInfo
	err      error
	asked    []string
	deadline bool
}

func (f *fakeCoding) InstallationFor(repo string) (string, error) {
	owner, _, _ := strings.Cut(repo, "/")
	if id := f.ids[strings.ToLower(owner)]; id != "" {
		return id, nil
	}
	if f.fallback != "" {
		return f.fallback, nil
	}
	return "", errors.New("github app: no installation for " + owner)
}

func (f *fakeCoding) Installation(ctx context.Context, id string) (github.InstallationInfo, error) {
	f.asked = append(f.asked, id)
	_, f.deadline = ctx.Deadline()
	if f.err != nil {
		return github.InstallationInfo{}, f.err
	}
	return f.insts[id], nil
}

func installation(id int64, login, kind, selection string) github.InstallationInfo {
	i := github.InstallationInfo{ID: id, RepositorySelection: selection}
	i.Account.Login, i.Account.Type = login, kind
	return i
}

func TestReach_PassesWhenTheInstallationCoversEveryRepositoryOfTheOwner(t *testing.T) {
	f := &fakeCoding{ids: map[string]string{"my-org": "55"}, insts: map[string]github.InstallationInfo{"55": installation(55, "My-Org", "Organization", "all")}}
	if err := Reach(f, time.Second)("my-org"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(f.asked) != 1 || f.asked[0] != "55" {
		t.Errorf("asked about %v, want the owner's installation, once", f.asked)
	}
	if !f.deadline {
		t.Error("GitHub was asked without a deadline")
	}
}

func TestReach_RefusesSelectedRepositoriesAndNamesThePage(t *testing.T) {
	f := &fakeCoding{ids: map[string]string{"my-org": "55"}, insts: map[string]github.InstallationInfo{"55": installation(55, "my-org", "Organization", "selected")}}
	err := Reach(f, time.Second)("my-org")
	var re *ReachError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a ReachError", err)
	}
	want := "the coding App is installed on selected repositories of my-org, so it couldn't reach a new one: open https://github.com/organizations/my-org/settings/installations/55 and set Repository access to All repositories"
	if re.Note != want {
		t.Errorf("note = %q\nwant   %q", re.Note, want)
	}
	if got := ReachNote("my-org", err); got != want {
		t.Errorf("ReachNote = %q", got)
	}
	// Anything but "all" is not all: a value GitHub adds later must not pass.
	f.insts["55"] = installation(55, "my-org", "Organization", "")
	if err := Reach(f, time.Second)("my-org"); !errors.As(err, &re) {
		t.Errorf("an installation that doesn't say all passed: %v", err)
	}
}

func TestReach_RefusesAnInstallationOnAnotherAccount(t *testing.T) {
	// No installation of its own, so the default one answers: someone else's.
	f := &fakeCoding{fallback: "11", insts: map[string]github.InstallationInfo{"11": installation(11, "someone", "User", "all")}}
	err := Reach(f, time.Second)("my-org")
	var re *ReachError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a ReachError", err)
	}
	want := "the coding App's installation 11 is on someone, not on my-org: install the App on my-org, on all repositories, and add my-org=<installation id> to CODER_GITHUB_INSTALLATIONS"
	if re.Note != want {
		t.Errorf("note = %q\nwant   %q", re.Note, want)
	}
	// An answer without an account is nobody's installation.
	f.insts["11"] = installation(11, "", "", "all")
	if err := Reach(f, time.Second)("my-org"); !errors.As(err, &re) || !strings.Contains(re.Note, "GitHub named no account for the coding App's installation 11") {
		t.Errorf("an installation without an account: %v", err)
	}
}

func TestReach_AGitHubFailureIsNotAdviceToInstall(t *testing.T) {
	f := &fakeCoding{ids: map[string]string{"my-org": "55"}, err: fmt.Errorf("%w: GET /app/installations/55 answered 404: Not Found", github.ErrGitHub)}
	err := Reach(f, time.Second)("my-org")
	var re *ReachError
	if !errors.As(err, &re) || re.Note != "could not ask GitHub about the coding App's installation on my-org" {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, github.ErrGitHub) || !strings.Contains(err.Error(), "answered 404") {
		t.Errorf("GitHub's own words are lost: %v", err)
	}
}

func TestReach_AnOwnerWithoutAnInstallationKeepsTheOldAdvice(t *testing.T) {
	f := &fakeCoding{}
	err := Reach(f, time.Second)("my-org")
	var re *ReachError
	if err == nil || errors.As(err, &re) {
		t.Fatalf("err = %v, want the App's own error", err)
	}
	if len(f.asked) != 0 {
		t.Errorf("GitHub was asked about %v", f.asked)
	}
	if got := ReachNote("my-org", err); got != "the coding App can't reach my-org; install it there first" {
		t.Errorf("ReachNote = %q", got)
	}
}

// With the real App: one GET of its own installation, signed with its
// JWT. No token is minted to find this out.
func TestReach_AsksGitHubOnceWithTheAppsJWTAndMintsNothing(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/installations/55":
			_, _ = io.WriteString(w, `{"id":55,"account":{"login":"my-org","type":"Organization"},"repository_selection":"selected","permissions":{"contents":"write"}}`)
		case "/app/installations/11":
			_, _ = io.WriteString(w, `{"id":11,"account":{"login":"someone","type":"User"},"repository_selection":"all","permissions":{"contents":"write"}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	rg := newRig(t)
	app := &github.App{ID: "4242", InstallationID: "11", Installations: map[string]string{"my-org": "55"}, Key: rg.c.Maker.App.Key, BaseURL: srv.URL}
	err := Reach(app, 5*time.Second)("my-org")
	var re *ReachError
	if !errors.As(err, &re) || !strings.Contains(re.Note, "selected repositories of my-org") || !strings.Contains(re.Note, "open https://github.com/organizations/my-org/settings/installations/55 and set") {
		t.Fatalf("err = %v", err)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "GET /app/installations/55 Bearer ") || strings.Count(calls[0], ".") != 2 {
		t.Fatalf("calls = %v, want one GET of the owner's installation with the App's JWT", calls)
	}
	// An owner without its own installation falls to the default one,
	// which is someone else's.
	if err := Reach(app, 5*time.Second)("other-org"); !errors.As(err, &re) || !strings.Contains(re.Note, "installation 11 is on someone, not on other-org") {
		t.Fatalf("the default installation: %v", err)
	}
}

func TestCreate_AReachErrorsNoteIsTheStepsNote(t *testing.T) {
	rg := newRig(t)
	note := "the coding App is installed on selected repositories of my-org, so it couldn't reach a new one: open https://github.com/organizations/my-org/settings/installations/55 and set Repository access to All repositories"
	rg.c.Reach = func(owner string) error { return &ReachError{Note: note} }
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if !errors.Is(err, ErrStep) || states(res) != "reach:failed name:pending create:pending files:pending protect:pending list:pending task:pending" {
		t.Fatalf("%v %s", err, states(res))
	}
	if res.Steps[0].Note != note {
		t.Errorf("the step's note = %q", res.Steps[0].Note)
	}
	// The note is the whole of it: the error says it once.
	if err.Error() != "step reach: "+note {
		t.Errorf("err = %q", err)
	}
	if calls, _ := rg.gh.Snapshot(); len(calls) != 0 {
		t.Errorf("GitHub was called: %v", calls)
	}
	if _, known := rg.store.Get("my-org/garden-log"); known {
		t.Error("a repository was recorded")
	}
}

// GitHub refusing the question follows the note, as any step's cause does.
func TestCreate_AReachErrorsCauseFollowsItsNote(t *testing.T) {
	rg := newRig(t)
	rg.c.Reach = func(owner string) error {
		return &ReachError{Note: "could not ask GitHub about the coding App's installation on " + owner,
			Err: fmt.Errorf("%w: GET /app/installations/55 answered 404: Not Found", github.ErrGitHub)}
	}
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if !errors.Is(err, ErrStep) || res.Steps[0].Note != "could not ask GitHub about the coding App's installation on my-org" {
		t.Fatalf("%v %+v", err, res.Steps[0])
	}
	if want := "step reach: could not ask GitHub about the coding App's installation on my-org: " + github.ErrGitHub.Error() + ": GET /app/installations/55 answered 404: Not Found"; err.Error() != want {
		t.Errorf("err = %q\nwant  %q", err, want)
	}
}

func TestCreate_APlainReachFailureKeepsItsNote(t *testing.T) {
	rg := newRig(t)
	rg.c.Reach = func(owner string) error { return errors.New("github app: no installation for " + owner) }
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if !errors.Is(err, ErrStep) || res.Steps[0].Note != "the coding App can't reach my-org; install it there first" {
		t.Fatalf("%v %+v", err, res.Steps[0])
	}
	if want := "step reach: the coding App can't reach my-org; install it there first: github app: no installation for my-org"; err.Error() != want {
		t.Errorf("err = %q\nwant  %q", err, want)
	}
}
