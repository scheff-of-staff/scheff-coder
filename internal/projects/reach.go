package projects

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// CodingApp is what the reach check needs of the coding App (the one
// that runs tasks): which installation serves an owner, and GitHub's word
// on that installation, asked with the App's own JWT.
type CodingApp interface {
	InstallationFor(repo string) (string, error)
	Installation(ctx context.Context, id string) (github.InstallationInfo, error)
}

// ReachError is why the coding App could not run a new project. Note is
// the whole of it in words for the operator; Err is GitHub's refusal when
// that is the reason, and nil when GitHub answered and the answer is the
// reason.
type ReachError struct {
	Note string
	Err  error
}

func (e *ReachError) Error() string {
	if e.Err != nil {
		return e.Note + ": " + e.Err.Error()
	}
	return e.Note
}

func (e *ReachError) Unwrap() error { return e.Err }

// ReachNote is a failed reach as the operator reads it: a ReachError's
// own note, and for any other error the advice to install the App.
func ReachNote(owner string, err error) string {
	var re *ReachError
	if errors.As(err, &re) {
		return re.Note
	}
	return "the coding App can't reach " + owner + "; install it there first"
}

// reachCause is what follows that note where a cause is given too: the
// error itself, or for a ReachError only the refusal behind it. Its note
// already says what GitHub answered.
func reachCause(err error) error {
	var re *ReachError
	if errors.As(err, &re) {
		return re.Err
	}
	return err
}

// Reach is a Creator's Reach for the coding App: nil when a repository
// made on owner a moment from now would be within the App's reach. That
// takes an installation which is owner's own (an owner without one falls
// to the default installation, which is someone else's) and which covers
// all of owner's repositories: a new repository is in no hand-picked
// list. It asks GitHub once, within timeout, and mints no token; the
// service never edits an installation's repository list, so the answer
// names the page where the operator does.
func Reach(app CodingApp, timeout time.Duration) func(owner string) error {
	return func(owner string) error {
		id, err := app.InstallationFor(owner + "/new-project")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		inst, err := app.Installation(ctx, id)
		if err != nil {
			return &ReachError{Note: "could not ask GitHub about the coding App's installation on " + owner, Err: err}
		}
		switch on := inst.Account.Login; {
		case on == "":
			return &ReachError{Note: "GitHub named no account for the coding App's installation " + id + ", so it is not known to be on " + owner}
		case !strings.EqualFold(on, owner):
			return &ReachError{Note: "the coding App's installation " + id + " is on " + on + ", not on " + owner + ": install the App on " + owner +
				", on all repositories, and add " + owner + "=<installation id> to CODER_GITHUB_INSTALLATIONS"}
		}
		if inst.RepositorySelection != "all" {
			// The page's address goes mid-sentence: text after a note (a
			// full stop, say) must not end up in what the operator copies.
			where := "on GitHub, set the App's Repository access"
			if page := inst.SettingsURL(); page != "" {
				where = "open " + page + " and set Repository access"
			}
			return &ReachError{Note: "the coding App is installed on selected repositories of " + owner + ", so it couldn't reach a new one: " + where + " to All repositories"}
		}
		return nil
	}
}
