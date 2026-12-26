package api

import (
	"errors"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/projects"
)

// The setup page's check also says whether the coding App could run a
// new project: the maker App creating a repository is no use if the
// coding App's installation doesn't cover it.

func TestMakerCheck_SaysWhenTheCodingAppCouldNotRunANewProject(t *testing.T) {
	h := newHarness(t, nil)
	withProjects(t, h)
	gh, _ := makerGitHub(t, goodApp, goodInst, 200)
	h.svc.Projects.Maker.App.BaseURL = gh.URL
	note := "the coding App is installed on selected repositories of my-org, so it couldn't reach a new one: open https://github.com/organizations/my-org/settings/installations/55 and set Repository access to All repositories"
	var asked []string
	h.svc.Projects.Reach = func(owner string) error {
		asked = append(asked, owner)
		return &projects.ReachError{Note: note}
	}
	h.reregister()
	rec, out := h.do("POST", "/maker/check", "dash-token", nil)
	if rec.Code != 200 || out["ok"] != false {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if notes, _ := out["notes"].([]any); len(notes) != 1 || notes[0] != note {
		t.Fatalf("notes %v", out["notes"])
	}
	if len(asked) != 1 || asked[0] != "my-org" {
		t.Errorf("reach asked about %v, want the new projects' owner", asked)
	}

	// An owner the coding App has no installation for: the old advice.
	h.svc.Projects.Reach = func(owner string) error { return errors.New("github app: no installation for " + owner) }
	h.reregister()
	_, out = h.do("POST", "/maker/check", "dash-token", nil)
	if notes, _ := out["notes"].([]any); out["ok"] != false || len(notes) != 1 || notes[0] != "the coding App can't reach my-org; install it there first" {
		t.Fatalf("no installation: %v", out)
	}
}

func TestMakerCheck_TheCodingAppsNoteComesAfterTheMakerApps(t *testing.T) {
	h := newHarness(t, nil)
	withProjects(t, h)
	gh, _ := makerGitHub(t, goodApp,
		`{"id":77,"account":{"login":"my-org","type":"Organization"},"repository_selection":"selected","permissions":{"administration":"write","contents":"write","metadata":"read"}}`, 200)
	h.svc.Projects.Maker.App.BaseURL = gh.URL
	h.svc.Projects.Reach = func(owner string) error { return &projects.ReachError{Note: "the coding App's note"} }
	h.reregister()
	_, out := h.do("POST", "/maker/check", "dash-token", nil)
	notes, _ := out["notes"].([]any)
	if len(notes) != 2 || notes[0] != "installed on selected repositories only: a repository it creates may be outside them" || notes[1] != "the coding App's note" {
		t.Fatalf("notes %v", notes)
	}
}

// Create refuses at its first step with the same note, said once: the
// dashboard shows the error as a sentence above the steps.
func TestProjects_AReachRefusalSaysItsNoteOnceAndCreatesNothing(t *testing.T) {
	h := newHarness(t, nil)
	gh, store := withProjects(t, h)
	note := "the coding App is installed on selected repositories of my-org, so it couldn't reach a new one: open https://github.com/organizations/my-org/settings/installations/55 and set Repository access to All repositories"
	h.svc.Projects.Reach = func(owner string) error { return &projects.ReachError{Note: note} }
	h.reregister()
	rec, out := h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 502 || out["complete"] != false {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if out["error"] != "reach: "+note {
		t.Errorf("error = %q", out["error"])
	}
	if got := stepStates(out); got != "reach:failed name:pending create:pending files:pending protect:pending list:pending task:pending" {
		t.Errorf("steps = %s", got)
	}
	if calls, _ := gh.Snapshot(); len(calls) != 0 {
		t.Errorf("GitHub was called: %v", calls)
	}
	if len(store.Records()) != 0 {
		t.Errorf("recorded: %v", store.Records())
	}
}
