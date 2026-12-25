package projects

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A project brief is the operator's longer spec for the whole project.
// It goes into the repository as docs/brief.md, right after the guide,
// so every run can read it; a project without one has no docs/ at all.

func filesWritten(rg *rig) []string {
	calls, _ := rg.gh.Snapshot()
	var puts []string
	for _, c := range calls {
		if p, ok := strings.CutPrefix(c, "PUT /repos/my-org/garden-log/contents/"); ok {
			puts = append(puts, p)
		}
	}
	return puts
}

func TestCreate_CommitsTheProjectBriefAsDocsBriefAfterTheGuide(t *testing.T) {
	rg := newRig(t)
	req := request()
	req.ProjectBrief = "# Garden log\n\nWhat to build, at length.\n\n  \n"
	res, err := rg.c.Create(context.Background(), req, rg.propose)
	if err != nil || !res.Complete {
		t.Fatalf("%v %+v", err, res)
	}
	want := "README.md,CLAUDE.md,docs/brief.md,.gitignore,Makefile,go.mod,cmd/garden-log/main.go,cmd/garden-log/main_test.go"
	if got := strings.Join(filesWritten(rg), ","); got != want {
		t.Errorf("files written = %s", got)
	}
	// The operator's text as sent, the trailing blank lines trimmed to one newline.
	if got := rg.gh.Repos["garden-log"].Files["docs/brief.md"]; got != "# Garden log\n\nWhat to build, at length.\n" {
		t.Errorf("docs/brief.md = %q", got)
	}
	if rec, _ := rg.store.Get("my-org/garden-log"); len(rec.Files) != 8 || rec.Files[2] != "docs/brief.md" {
		t.Errorf("record files = %v", rec.Files)
	}
}

func TestCreate_ABlankProjectBriefIsNone(t *testing.T) {
	rg := newRig(t)
	req := request()
	req.ProjectBrief = " \n\t\r\n"
	if _, err := rg.c.Create(context.Background(), req, rg.propose); err != nil {
		t.Fatal(err)
	}
	for _, p := range filesWritten(rg) {
		if strings.HasPrefix(p, "docs/") {
			t.Errorf("a blank brief was written as %s", p)
		}
	}
}

func TestCreate_ABriefSentOnTheNextTryIsWrittenThen(t *testing.T) {
	rg := newRig(t)
	rg.gh.FailOnce["PUT /repos/my-org/garden-log/branches/main/protection"] = 1
	if _, err := rg.c.Create(context.Background(), request(), rg.propose); !errors.Is(err, ErrStep) {
		t.Fatalf("err = %v", err)
	}
	// Create again, now with a brief: the files already there stay as
	// they are, the brief is added, and the steps go on.
	req := request()
	req.ProjectBrief = "# Garden log\n\nThe spec."
	before := len(filesWritten(rg))
	res, err := rg.c.Create(context.Background(), req, rg.propose)
	if err != nil || !res.Complete {
		t.Fatalf("%v %+v", err, res)
	}
	if again := filesWritten(rg)[before:]; strings.Join(again, ",") != "docs/brief.md" {
		t.Errorf("written on the second try = %v", again)
	}
}

func TestRequest_ValidatesTheProjectBrief(t *testing.T) {
	for name, brief := range map[string]string{
		"over 64 KiB": strings.Repeat("x", 64<<10+1),
		"NUL":         "a\x00b",
		"bad UTF-8":   "a\xffb",
	} {
		r := request()
		r.ProjectBrief = brief
		if err := r.Validate(); !errors.Is(err, ErrRequest) || !strings.Contains(err.Error(), "project_brief") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Exactly 64 KiB is fine; trailing blank lines don't count.
	r := request()
	r.ProjectBrief = strings.Repeat("x", 64<<10) + "\n\n \n"
	if err := r.Validate(); err != nil || len(r.ProjectBrief) != 64<<10 {
		t.Errorf("64 KiB: %v, %d bytes", err, len(r.ProjectBrief))
	}
}
