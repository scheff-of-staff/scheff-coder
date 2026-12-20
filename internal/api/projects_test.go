package api

import (
	"crypto/rand"
	"crypto/rsa"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
	"github.com/scheff-of-staff/scheff-coder/internal/projects/projectstest"
)

// withProjects turns New project on: a fake GitHub, a maker App on it,
// an empty repos.json behind the settings' allowlist.
func withProjects(t *testing.T, h *harness) (*projectstest.GitHub, *projects.Store) {
	t.Helper()
	gh := projectstest.New(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	store, err := projects.Open(filepath.Join(t.TempDir(), "repos.json"), "my-org")
	if err != nil {
		t.Fatal(err)
	}
	app := &github.App{ID: "7", InstallationID: "77", Key: key, BaseURL: gh.URL()}
	h.svc.Config.NewRepoOwner = "my-org"
	h.svc.Config.Created = store.Repos
	h.svc.Projects = &projects.Creator{Maker: &github.Maker{App: app, Owner: "my-org"}, Store: store,
		Reach: func(owner string) error { return nil }, Now: h.svc.Now, Logger: h.svc.Logger}
	h.reregister()
	return gh, store
}

func projectBody() map[string]any {
	return map[string]any{"name": "garden-log", "description": "A diary for the garden.", "claude_md": "# garden-log\n\nA diary.", "stack": "go",
		"first_task": "Add a page that lists the beds, with a name and a note each."}
}

func stepStates(out map[string]any) string {
	steps, _ := out["steps"].([]any)
	var b []string
	for _, s := range steps {
		m, _ := s.(map[string]any)
		b = append(b, m["name"].(string)+":"+m["state"].(string))
	}
	return strings.Join(b, " ")
}

func TestRepos_ListsBothSourcesBehindAToken(t *testing.T) {
	h := newHarness(t, nil)
	if rec, _ := h.do("GET", "/repos", "", nil); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec, out := h.do("GET", "/repos", "dash-token", nil)
	repos, _ := out["repos"].([]any)
	if rec.Code != 200 || len(repos) != 2 {
		t.Fatalf("settings only: %d %v", rec.Code, out)
	}
	first, _ := repos[0].(map[string]any)
	if first["name"] != "scheff-of-staff/scheff-reader" || first["source"] != "settings" || first["base"] != "main" {
		t.Fatalf("first row %v", first)
	}

	_, store := withProjects(t, h)
	if err := store.Put(projects.Record{Name: "my-org/garden-log", Base: "main", Stack: "go", Check: []string{"make check"}, Allow: []string{"go test"},
		CreatedAt: "2026-12-20T02:00:00Z", Complete: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(projects.Record{Name: "my-org/half-made", Base: "main", Stack: "go", Check: []string{"make check"}, CreatedAt: "2026-12-20T02:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	_, out = h.do("GET", "/repos", "dash-token", nil)
	repos, _ = out["repos"].([]any)
	if len(repos) != 3 {
		t.Fatalf("a complete created repository joins the list, an incomplete one doesn't: %v", out)
	}
	last, _ := repos[2].(map[string]any)
	if last["name"] != "my-org/garden-log" || last["source"] != "created" {
		t.Fatalf("created row %v", last)
	}
	allow, _ := last["allow"].([]any)
	if len(allow) != 1 || allow[0] != "go test" {
		t.Fatalf("the created row carries its allow list: %v", last)
	}
	// The health check counts both sources.
	_, health := h.do("GET", "/healthz", "", nil)
	if health["repos"] != 3.0 || health["projects"] != "on" {
		t.Fatalf("healthz %v", health)
	}
}

func TestStacks_ListsTheFourWithCheckAndAllow(t *testing.T) {
	h := newHarness(t, nil)
	if rec, _ := h.do("GET", "/stacks", "", nil); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec, out := h.do("GET", "/stacks", "svc-token", nil)
	stacks, _ := out["stacks"].([]any)
	if rec.Code != 200 || len(stacks) != 4 {
		t.Fatalf("%d %v", rec.Code, out)
	}
	var ids []string
	for _, s := range stacks {
		m, _ := s.(map[string]any)
		ids = append(ids, m["id"].(string))
		check, _ := m["check"].([]any)
		allow, _ := m["allow"].([]any)
		if m["label"] == "" || len(check) == 0 || len(allow) == 0 || m["note"] == "" {
			t.Errorf("stack %v lacks a label, check, allow or note", m["id"])
		}
	}
	if strings.Join(ids, " ") != "go node python site" {
		t.Fatalf("stacks %v", ids)
	}
}

func TestProjects_OffWithoutTheMakerApp(t *testing.T) {
	h := newHarness(t, nil)
	h.svc.ProjectsOff = "CODER_MAKER_APP_ID is not set"
	h.reregister()
	rec, out := h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 503 || !strings.Contains(out["error"].(string), "CODER_MAKER_APP_ID") {
		t.Fatalf("%d %v", rec.Code, out)
	}
	_, health := h.do("GET", "/healthz", "", nil)
	if health["projects"] != "off: CODER_MAKER_APP_ID is not set" {
		t.Fatalf("healthz %v", health)
	}
}

func TestProjects_RefusesABadRequestBeforeTouchingGitHub(t *testing.T) {
	h := newHarness(t, nil)
	gh, _ := withProjects(t, h)
	if rec, _ := h.do("POST", "/projects", "", projectBody()); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec, _ := h.do("POST", "/projects", "dash-token", `{"name": "x", "nope": 1}`); rec.Code != 400 {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	body := projectBody()
	body["name"] = "Garden Log"
	rec, out := h.do("POST", "/projects", "dash-token", body)
	if rec.Code != 400 || !strings.HasPrefix(out["error"].(string), "name is ") {
		t.Fatalf("bad name: %d %v", rec.Code, out)
	}
	body = projectBody()
	body["stack"] = "cobol"
	if rec, _ := h.do("POST", "/projects", "dash-token", body); rec.Code != 400 {
		t.Fatalf("bad stack: %d", rec.Code)
	}
	body = projectBody()
	body["first_task"] = "short"
	rec, out = h.do("POST", "/projects", "dash-token", body)
	if rec.Code != 400 || !strings.HasPrefix(out["error"].(string), "first_task: ") {
		t.Fatalf("bad task: %d %v", rec.Code, out)
	}
	if calls, _ := gh.Snapshot(); len(calls) != 0 {
		t.Fatalf("GitHub was called for a bad request: %v", calls)
	}
}

func TestProjects_CreatesTheRepositoryAndProposesTheFirstTask(t *testing.T) {
	h := newHarness(t, nil)
	gh, store := withProjects(t, h)
	rec, out := h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 201 || out["complete"] != true || out["repo"] != "my-org/garden-log" || out["url"] != "https://github.com/my-org/garden-log" ||
		out["base"] != "main" || out["slug"] != "garden-log-first-task" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if got := stepStates(out); got != "reach:done name:done create:done files:done protect:done list:done task:done" {
		t.Fatalf("steps %s", got)
	}
	repo := gh.Repos["garden-log"]
	if repo == nil || !repo.Protected || repo.Files["CLAUDE.md"] != "# garden-log\n\nA diary.\n" || !strings.Contains(repo.Files["README.md"], "A diary for the garden.") {
		t.Fatalf("repository %+v", repo)
	}
	if rec, _ := store.Get("my-org/garden-log"); !rec.Complete || len(rec.Files) != 7 {
		t.Fatalf("record %+v", rec)
	}

	// The first task is a proposal on the new repository, with the defaults.
	p, err := h.vault.Load("garden-log-first-task")
	if err != nil {
		t.Fatal(err)
	}
	if p.Repo != "my-org/garden-log" || p.Base != "main" || p.Status != "proposed" || p.Title != "garden-log: first task" || p.BudgetUSD != 5 ||
		p.TimeLimitMin != 60 || p.Model != "coding-best" || !strings.Contains(p.Request, "lists the beds") {
		t.Fatalf("task %+v", p)
	}

	// From now on the repository is on the allowlist: a proposal on it passes.
	rec, out = h.do("POST", "/propose", "dash-token", map[string]any{"title": "Garden: second", "repo": "my-org/garden-log",
		"prompt": "Add a page that lists the plants, with a name and a note each."})
	if rec.Code != 201 || out["repo"] != "my-org/garden-log" {
		t.Fatalf("propose on the new repository: %d %v", rec.Code, out)
	}
	_, out = h.do("GET", "/tasks", "dash-token", nil)
	if tasks, _ := out["tasks"].([]any); len(tasks) != 2 {
		t.Fatalf("tasks %v", out)
	}

	// The same request again changes nothing: every step is already so.
	rec, out = h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 201 || out["complete"] != true || out["slug"] != "garden-log-first-task" {
		t.Fatalf("again: %d %v", rec.Code, out)
	}
	if got := stepStates(out); got != "reach:done name:done create:skipped files:done protect:skipped list:skipped task:skipped" {
		t.Fatalf("steps again %s", got)
	}
}

func TestProjects_ATitleWithoutASlugFallsBackToTheName(t *testing.T) {
	h := newHarness(t, nil)
	withProjects(t, h)
	body := projectBody()
	body["first_task_title"] = "!!!"
	rec, out := h.do("POST", "/projects", "dash-token", body)
	if rec.Code != 201 || out["slug"] != "garden-log-first-task" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if p, err := h.vault.Load("garden-log-first-task"); err != nil || p.Title != "!!!" {
		t.Fatalf("task %+v %v", p, err)
	}
}

func TestProjects_SomeoneElsesRepositoryIs409(t *testing.T) {
	h := newHarness(t, nil)
	gh, _ := withProjects(t, h)
	gh.Repos["garden-log"] = &projectstest.Repo{Files: map[string]string{"README.md": "theirs"}}
	rec, out := h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 409 || out["complete"] != false || !strings.Contains(out["error"].(string), "didn't make it") {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if got := stepStates(out); got != "reach:done name:failed" {
		t.Fatalf("steps %s", got)
	}
	if gh.Repos["garden-log"].Files["README.md"] != "theirs" || len(gh.Repos["garden-log"].Files) != 1 {
		t.Fatal("the stranger's repository was touched")
	}
	if h.vault.Exists("garden-log-first-task") {
		t.Fatal("a task was proposed on a repository that isn't ours")
	}
}

func TestProjects_AFailedStepIs502AndTheNextRequestResumes(t *testing.T) {
	h := newHarness(t, nil)
	gh, _ := withProjects(t, h)
	gh.FailOnce["PUT /repos/my-org/garden-log/branches/main/protection"] = 1
	rec, out := h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 502 || out["complete"] != false || out["url"] != "https://github.com/my-org/garden-log" ||
		!strings.HasPrefix(out["error"].(string), "protect: GitHub refused to protect main") {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if got := stepStates(out); got != "reach:done name:done create:done files:done protect:failed list:pending task:pending" {
		t.Fatalf("steps %s", got)
	}
	if h.vault.Exists("garden-log-first-task") {
		t.Fatal("the task was proposed before the repository was ready")
	}
	// Not on the allowlist yet.
	rec, _ = h.do("POST", "/propose", "dash-token", map[string]any{"title": "Garden: second", "repo": "my-org/garden-log",
		"prompt": "Add a page that lists the plants, with a name and a note each."})
	if rec.Code != 400 {
		t.Fatalf("an unfinished project is not on the allowlist: %d", rec.Code)
	}

	rec, out = h.do("POST", "/projects", "dash-token", projectBody())
	if rec.Code != 201 || out["complete"] != true {
		t.Fatalf("resume: %d %v", rec.Code, out)
	}
	if got := stepStates(out); got != "reach:done name:done create:skipped files:done protect:done list:done task:done" {
		t.Fatalf("steps %s", got)
	}
	if !h.vault.Exists("garden-log-first-task") {
		t.Fatal("the task was not proposed on resume")
	}
}
