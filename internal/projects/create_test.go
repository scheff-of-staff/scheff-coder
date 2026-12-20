package projects

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/projects/projectstest"
)

// Create talks to GitHub through exactly the routes projectstest pins,
// with a token per step that carries only that step's permission. The
// fake fails the test on any other call, so a change that adds a delete
// or a settings call fails CI.

type rig struct {
	gh       *projectstest.GitHub
	c        *Creator
	store    *Store
	proposed []string
	taken    map[string]bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := projectstest.New(t)
	store, err := Open(filepath.Join(t.TempDir(), "repos.json"), "my-org")
	if err != nil {
		t.Fatal(err)
	}
	app := &github.App{ID: "7", InstallationID: "77", Key: key, BaseURL: gh.URL()}
	rg := &rig{gh: gh, store: store, taken: map[string]bool{}}
	rg.c = &Creator{Maker: &github.Maker{App: app, Owner: "my-org"}, Store: store,
		Reach: func(owner string) error { return nil },
		Now:   func() time.Time { return time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC) }}
	return rg
}

func (rg *rig) propose(_ context.Context, repo, title, prompt string) (string, error) {
	slug := config.Slugify(title)
	if rg.taken[slug] {
		return slug, ErrTaskExists
	}
	rg.taken[slug] = true
	rg.proposed = append(rg.proposed, repo+"|"+title+"|"+prompt)
	return slug, nil
}

func request() Request {
	return Request{Name: "garden-log", Description: "A diary for the garden.", ClaudeMD: "# garden-log\n\nA diary.", Stack: "go",
		FirstTask: "Add a page that lists the beds, with a name and a note each."}
}

func states(res Result) string {
	var b []string
	for _, s := range res.Steps {
		b = append(b, s.Name+":"+s.State)
	}
	return strings.Join(b, " ")
}

func TestCreate_MakesTheRepositoryThroughThePinnedRoutesOnly(t *testing.T) {
	rg := newRig(t)
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete || res.Repo != "my-org/garden-log" || res.URL != "https://github.com/my-org/garden-log" || res.Base != "main" || res.Slug != "garden-log-first-task" {
		t.Errorf("result = %+v", res)
	}
	if got := states(res); got != "reach:done name:done create:done files:done protect:done list:done task:done" {
		t.Errorf("steps = %s", got)
	}
	// The files, README first; the stack's; each a commit.
	repo := rg.gh.Repos["garden-log"]
	want := []string{"README.md", "CLAUDE.md", ".gitignore", "Makefile", "go.mod", "cmd/garden-log/main.go", "cmd/garden-log/main_test.go"}
	calls, tokens := rg.gh.Snapshot()
	var puts []string
	for _, c := range calls {
		if strings.HasPrefix(c, "PUT /repos/my-org/garden-log/contents/") {
			puts = append(puts, strings.TrimPrefix(c, "PUT /repos/my-org/garden-log/contents/"))
		}
	}
	if strings.Join(puts, ",") != strings.Join(want, ",") {
		t.Errorf("files written = %v", puts)
	}
	if repo.Files["README.md"] != "# garden-log\n\nA diary for the garden.\n" || repo.Files["CLAUDE.md"] != "# garden-log\n\nA diary.\n" {
		t.Errorf("README/CLAUDE.md = %q / %q", repo.Files["README.md"], repo.Files["CLAUDE.md"])
	}
	if !strings.Contains(repo.Files[".gitignore"], ".local/\n") || !strings.Contains(repo.Files["Makefile"], "check:") || !strings.Contains(repo.Files["go.mod"], "module garden-log") {
		t.Error("the stack's files are not what the kind says")
	}
	if !repo.Protected {
		t.Error("main is not protected")
	}
	// On the allowlist with the stack's commands; recorded complete.
	repos := rg.store.Repos()
	if len(repos) != 1 || repos[0].Name != "my-org/garden-log" || repos[0].Base != "main" || repos[0].Check[0] != "make check" || repos[0].Allow[0] != "go test" {
		t.Errorf("allowlist = %+v", repos)
	}
	if rec, _ := rg.store.Get("my-org/garden-log"); !rec.Complete || !rec.Protected || len(rec.Files) != len(want) || rec.CreatedAt != "2026-12-20T02:00:00Z" {
		t.Errorf("record = %+v", rec)
	}
	// The first task, on the new repository.
	if len(rg.proposed) != 1 || rg.proposed[0] != "my-org/garden-log|garden-log: first task|Add a page that lists the beds, with a name and a note each." {
		t.Errorf("proposed = %v", rg.proposed)
	}
	// A token per step, each with its one permission; limited to the
	// repository once it exists.
	perm := func(tr projectstest.TokenReq) string {
		var ps []string
		for k, v := range tr.Perms {
			ps = append(ps, k+"="+v)
		}
		scope := "all"
		if len(tr.Repos) == 1 {
			scope = tr.Repos[0]
		}
		return strings.Join(ps, ",") + "@" + scope
	}
	seen := map[string]int{}
	for _, tr := range tokens {
		if len(tr.Perms) != 1 {
			t.Errorf("a token with %d permissions: %v", len(tr.Perms), tr.Perms)
		}
		seen[perm(tr)]++
	}
	for _, w := range []string{"metadata=read@all", "administration=write@all", "contents=read@garden-log", "contents=write@garden-log", "administration=read@garden-log", "administration=write@garden-log"} {
		if seen[w] == 0 {
			t.Errorf("no token %s; tokens = %v", w, seen)
		}
	}
	if seen["administration=write@all"] != 1 || seen["contents=write@garden-log"] != len(want) {
		t.Errorf("tokens = %v", seen)
	}
	for _, c := range calls {
		if strings.HasPrefix(c, "DELETE") || strings.HasPrefix(c, "PATCH") {
			t.Errorf("a %s", c)
		}
	}
}

func TestCreate_PicksUpWhereItStopped(t *testing.T) {
	rg := newRig(t)
	rg.gh.FailOnce["PUT /repos/my-org/garden-log/branches/main/protection"] = 1
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if !errors.Is(err, ErrStep) || !strings.Contains(err.Error(), "protect") {
		t.Fatalf("err = %v", err)
	}
	if got := states(res); got != "reach:done name:done create:done files:done protect:failed list:pending task:pending" {
		t.Errorf("steps = %s", got)
	}
	if res.Complete || len(rg.store.Repos()) != 0 || len(rg.proposed) != 0 {
		t.Error("a half-made project is on the allowlist, or its task proposed")
	}
	if rec, ok := rg.store.Get("my-org/garden-log"); !ok || rec.Complete || rec.Protected || len(rec.Files) != 7 {
		t.Errorf("record = %+v %v", rec, ok)
	}
	// Again: nothing made twice.
	before, _ := rg.gh.Snapshot()
	res, err = rg.c.Create(context.Background(), request(), rg.propose)
	if err != nil {
		t.Fatal(err)
	}
	if got := states(res); got != "reach:done name:done create:skipped files:done protect:done list:done task:done" {
		t.Errorf("steps = %s", got)
	}
	after, _ := rg.gh.Snapshot()
	for _, c := range after[len(before):] {
		if strings.HasPrefix(c, "POST /orgs") || strings.HasPrefix(c, "PUT /repos/my-org/garden-log/contents") {
			t.Errorf("made again: %s", c)
		}
	}
	if len(rg.store.Repos()) != 1 || len(rg.proposed) != 1 || res.Slug != "garden-log-first-task" {
		t.Errorf("allowlist %v, proposed %v", rg.store.Repos(), rg.proposed)
	}
	// And once more, with everything in place: the task is not proposed twice.
	res, err = rg.c.Create(context.Background(), request(), rg.propose)
	if err != nil || len(rg.proposed) != 1 || states(res) != "reach:done name:done create:skipped files:done protect:skipped list:skipped task:skipped" {
		t.Errorf("third: %v %s", err, states(res))
	}
}

func TestCreate_NeverTouchesARepositoryItDidNotMake(t *testing.T) {
	rg := newRig(t)
	rg.gh.Repos["garden-log"] = &projectstest.Repo{Files: map[string]string{"README.md": "theirs"}}
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if !errors.Is(err, ErrTaken) {
		t.Fatalf("err = %v", err)
	}
	if states(res) != "reach:done name:failed" {
		t.Errorf("steps = %s", states(res))
	}
	calls, _ := rg.gh.Snapshot()
	for _, c := range calls {
		if strings.HasPrefix(c, "PUT") || strings.HasPrefix(c, "POST /orgs") {
			t.Errorf("touched: %s", c)
		}
	}
	if rg.gh.Repos["garden-log"].Files["README.md"] != "theirs" || len(rg.store.Records()) != 0 {
		t.Error("the stranger's repository or the store changed")
	}
}

func TestCreate_MakesAgainARecordedRepositoryThatIsGone(t *testing.T) {
	rg := newRig(t)
	if _, err := rg.c.Create(context.Background(), request(), rg.propose); err != nil {
		t.Fatal(err)
	}
	delete(rg.gh.Repos, "garden-log") // the operator deleted it by hand
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if err != nil || states(res) != "reach:done name:done create:done files:done protect:done list:done task:skipped" {
		t.Errorf("%v %s", err, states(res))
	}
	if rec, _ := rg.store.Get("my-org/garden-log"); !rec.Complete || len(rec.Files) != 7 {
		t.Errorf("record = %+v", rec)
	}
}

func TestCreate_StopsBeforeGitHubWhenTheCodingAppCannotReachTheOwner(t *testing.T) {
	rg := newRig(t)
	rg.c.Reach = func(owner string) error { return errors.New("no installation for " + owner) }
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if !errors.Is(err, ErrStep) || states(res) != "reach:failed name:pending create:pending files:pending protect:pending list:pending task:pending" {
		t.Errorf("%v %s", err, states(res))
	}
	if calls, _ := rg.gh.Snapshot(); len(calls) != 0 {
		t.Errorf("GitHub was called: %v", calls)
	}
}

func TestCreate_AFirstTaskWhoseNameIsTakenIsSkipped(t *testing.T) {
	rg := newRig(t)
	rg.taken["garden-log-first-task"] = true
	res, err := rg.c.Create(context.Background(), request(), rg.propose)
	if err != nil || !res.Complete || res.Steps[len(res.Steps)-1].State != "skipped" || res.Slug != "garden-log-first-task" {
		t.Errorf("%v %+v", err, res)
	}
}

func TestRequest_Validate(t *testing.T) {
	good := request()
	if err := good.Validate(); err != nil || good.FirstTaskTitle != "garden-log: first task" {
		t.Fatalf("%v %q", err, good.FirstTaskTitle)
	}
	for name, change := range map[string]func(r *Request){
		"upper-case name":  func(r *Request) { r.Name = "Garden" },
		"dotted name":      func(r *Request) { r.Name = "a.b" },
		"leading hyphen":   func(r *Request) { r.Name = "-a" },
		"long name":        func(r *Request) { r.Name = strings.Repeat("a", 101) },
		"no description":   func(r *Request) { r.Description = "  " },
		"long description": func(r *Request) { r.Description = strings.Repeat("x", 201) },
		"no guide":         func(r *Request) { r.ClaudeMD = "\n" },
		"huge guide":       func(r *Request) { r.ClaudeMD = strings.Repeat("x", maxGuide+1) },
		"NUL in guide":     func(r *Request) { r.ClaudeMD = "a\x00b" },
		"bad UTF-8":        func(r *Request) { r.ClaudeMD = "a\xffb" },
		"unknown stack":    func(r *Request) { r.Stack = "rust" },
		"short task":       func(r *Request) { r.FirstTask = "too short" },
		"long title":       func(r *Request) { r.FirstTaskTitle = strings.Repeat("t", 201) },
	} {
		r := request()
		change(&r)
		if err := r.Validate(); !errors.Is(err, ErrRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// No first task is fine; a title without a task is ignored.
	r := request()
	r.FirstTask, r.FirstTaskTitle = "", "Whatever"
	if err := r.Validate(); err != nil {
		t.Error(err)
	}
}

func TestStore_KeepsOneOwnersRepositoriesAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos.json")
	s, err := Open(path, "my-org")
	if err != nil || len(s.Records()) != 0 {
		t.Fatalf("%v %v", err, s.Records())
	}
	rec := Record{Name: "my-org/a", Base: "main", Stack: "go", Check: []string{"make check"}, CreatedAt: "2026-12-20T02:00:00Z"}
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Record{Name: "other/b", Base: "main", Check: []string{"make"}}); err == nil {
		t.Error("another owner's repository was recorded")
	}
	if err := s.Put(Record{Name: "my-org/c", Base: "bad..name", Check: []string{"make"}}); err == nil {
		t.Error("a bad base was recorded")
	}
	if len(s.Repos()) != 0 {
		t.Error("an incomplete record is on the allowlist")
	}
	rec.Complete = true
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode())
	}
	again, err := Open(path, "my-org")
	if err != nil {
		t.Fatal(err)
	}
	if repos := again.Repos(); len(repos) != 1 || repos[0].Name != "my-org/a" {
		t.Errorf("reopened = %v", repos)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("leftovers: %v", entries)
	}
	// Another owner in the file (settings changed) is kept, not listed.
	if err := os.WriteFile(path, []byte(`{"repos":[{"name":"old-org/z","base":"main","check":["make"],"complete":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err := Open(path, "my-org")
	if err != nil || len(moved.Repos()) != 0 || len(moved.Records()) != 1 {
		t.Errorf("%v %v", err, moved.Records())
	}
	if err := os.WriteFile(path, []byte(`{"repos":[{"name":"my-org/z","base":"main"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, "my-org"); err == nil {
		t.Error("a record without a check was accepted")
	}
	if err := os.WriteFile(path, []byte(`{"repos":[{"name":"my-org/z","base":"main","check":["make"],"extra":1}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, "my-org"); err == nil {
		t.Error("an unknown key was accepted")
	}
}

func TestStacks_CommandsAreAllowableAndFilesKeepPromptFilesOut(t *testing.T) {
	ids := []string{}
	for _, s := range Stacks() {
		ids = append(ids, s.ID)
		if len(s.Check) != 1 || s.Check[0] != "make check" {
			t.Errorf("%s: check = %v", s.ID, s.Check)
		}
		for _, a := range s.Allow {
			if err := config.ValidAllow(a); err != nil {
				t.Errorf("%s: allow %q: %v", s.ID, a, err)
			}
		}
		files := s.Files("demo")
		if len(files) < 2 || files[0].Path != ".gitignore" || files[1].Path != "Makefile" {
			t.Fatalf("%s: files = %v", s.ID, files)
		}
		if !strings.Contains(files[0].Content, "\n.local/\n") || !strings.Contains(files[1].Content, "\ncheck:") {
			t.Errorf("%s: .gitignore or Makefile", s.ID)
		}
		for _, f := range files {
			if strings.Contains(f.Path, "..") || strings.HasPrefix(f.Path, "/") || f.Message == "" {
				t.Errorf("%s: file %+v", s.ID, f)
			}
		}
	}
	if strings.Join(ids, ",") != "go,node,python,site" {
		t.Errorf("stacks = %v", ids)
	}
	if _, ok := StackByID("rust"); ok {
		t.Error("an unknown stack")
	}
}
