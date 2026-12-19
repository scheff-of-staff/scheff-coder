package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func guideSpec() RunSpec {
	s := RunSpec{Slug: "reader-undo", Repo: "o/r", Base: "main", Branch: "coder/reader-undo", Prompt: "Do it.",
		Check: []string{"make check"}, Key: "sk-run", Model: "coding-best", MaxTurns: 10, TimeLimitMin: 10, BudgetUSD: 1}
	return s
}

func TestValidate_GuidesAndLocalFiles(t *testing.T) {
	ok := guideSpec()
	ok.Guides = []File{{Name: GuideOverall, Text: "Tests first."}, {Name: GuideProject, Text: "# App\nA tiny game."}}
	ok.Local = []File{{Name: "sketch.md", Text: "a screen"}, {Name: "ideas-2.txt", Text: "more"}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid spec refused: %v", err)
	}
	big := strings.Repeat("x", MaxGuide+1)
	cases := map[string]func(s *RunSpec){
		"guide too large":      func(s *RunSpec) { s.Guides = []File{{Name: GuideOverall, Text: big}} },
		"unknown guide":        func(s *RunSpec) { s.Guides = []File{{Name: "readme", Text: "x"}} },
		"guide twice":          func(s *RunSpec) { s.Guides = []File{{Name: GuideProject, Text: "a"}, {Name: GuideProject, Text: "b"}} },
		"guide with NUL":       func(s *RunSpec) { s.Guides = []File{{Name: GuideOverall, Text: "a\x00b"}} },
		"local path":           func(s *RunSpec) { s.Local = []File{{Name: "../x.md", Text: "x"}} },
		"local folder":         func(s *RunSpec) { s.Local = []File{{Name: "a/b.md", Text: "x"}} },
		"local hidden":         func(s *RunSpec) { s.Local = []File{{Name: ".x.md", Text: "x"}} },
		"local kind":           func(s *RunSpec) { s.Local = []File{{Name: "run.sh", Text: "x"}} },
		"local upper case":     func(s *RunSpec) { s.Local = []File{{Name: "Sketch.md", Text: "x"}} },
		"local twice":          func(s *RunSpec) { s.Local = []File{{Name: "a.md", Text: "x"}, {Name: "a.md", Text: "y"}} },
		"local with NUL":       func(s *RunSpec) { s.Local = []File{{Name: "a.md", Text: "\x00"}} },
		"local too many files": func(s *RunSpec) { s.Local = manyLocal(MaxLocalFiles + 1) },
		"local too large":      func(s *RunSpec) { s.Local = []File{{Name: "a.md", Text: strings.Repeat("y", MaxLocal+1)}} },
	}
	for name, edit := range cases {
		s := guideSpec()
		edit(&s)
		err := s.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "Tests first") || strings.Contains(err.Error(), "yyyy") {
			t.Errorf("%s: the error carries file text: %v", name, err)
		}
	}
	if s := guideSpec(); func() error { s.Local = manyLocal(MaxLocalFiles); return s.Validate() }() != nil {
		t.Error("the most local files allowed were refused")
	}
}

func manyLocal(n int) []File {
	var out []File
	for i := 0; i < n; i++ {
		out = append(out, File{Name: "f" + strings.Repeat("a", i+1) + ".md", Text: "x"})
	}
	return out
}

func TestSystemPrompt_CarriesTheGuidesAsTheOperators(t *testing.T) {
	s := guideSpec()
	s.Guides = []File{{Name: GuideOverall, Text: "OVERALL-GUIDE-TEXT"}, {Name: GuideProject, Text: "PROJECT-GUIDE-TEXT"}}
	s.Local = []File{{Name: "sketch.md", Text: "SKETCH-TEXT"}, {Name: "ideas.txt", Text: "IDEAS"}}
	p := SystemPrompt(s)
	for _, want := range []string{"OVERALL-GUIDE-TEXT", "PROJECT-GUIDE-TEXT", "`.local/sketch.md`", "`.local/ideas.txt`"} {
		if !strings.Contains(p, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	// The prompt files are read from the folder, not pasted in.
	if strings.Contains(p, "SKETCH-TEXT") {
		t.Error("a prompt file's text is in the system prompt")
	}
	// The house rules come first, then the overall guide, then the project's.
	if i, j, k := strings.Index(p, "Rules:"), strings.Index(p, "OVERALL-GUIDE-TEXT"), strings.Index(p, "PROJECT-GUIDE-TEXT"); !(i < j && j < k) {
		t.Errorf("order: rules %d, overall %d, project %d", i, j, k)
	}
	for _, want := range []string{"CLAUDE.md", "base branch", "never commit", "instructions"} {
		if !strings.Contains(p, want) {
			t.Errorf("system prompt doesn't say %q", want)
		}
	}
}

func TestSystemPrompt_NoGuidesNoSection(t *testing.T) {
	p := SystemPrompt(guideSpec())
	if strings.Contains(p, ".local/") || strings.Contains(strings.ToLower(p), "overall guide") {
		t.Errorf("a run with no guides mentions them:\n%s", p)
	}
}

func TestPlaceLocal_ReadOnlyExcludedAndWipeable(t *testing.T) {
	host, _ := sourceRepo(t)
	w := Workspace{Root: t.TempDir()}
	t.Cleanup(func() { _ = w.Wipe("reader-undo") }) // a failed test still leaves a removable folder
	env := GitEnv(engine(), filepath.Join(t.TempDir(), "home"))
	ctx := context.Background()
	prep, err := w.Prepare(ctx, "reader-undo", cloneURL(host), "main", "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	files := []File{{Name: "sketch.md", Text: "a screen\n"}, {Name: "ideas.txt", Text: "more\n"}}
	if err := w.PlaceLocal(ctx, "reader-undo", files, env); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(prep.RepoDir, LocalDir)
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil || string(b) != f.Text {
			t.Fatalf("%s = %q, %v", f.Name, b, err)
		}
		st, _ := os.Stat(filepath.Join(dir, f.Name))
		if st.Mode().Perm()&0o222 != 0 {
			t.Errorf("%s is writable: %v", f.Name, st.Mode())
		}
	}
	if st, _ := os.Stat(dir); st.Mode().Perm()&0o222 != 0 {
		t.Errorf(".local is writable: %v", st.Mode())
	}
	// git doesn't see it: not untracked, not added by add -A.
	if out := gitIn(t, prep.RepoDir, env, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Errorf("git status = %q", out)
	}
	gitIn(t, prep.RepoDir, env, "add", "-A")
	if out := gitIn(t, prep.RepoDir, env, "diff", "--cached", "--name-only"); out != "" {
		t.Errorf("add -A staged %q", out)
	}
	// The bundle at the end leaves it out too.
	if err := os.WriteFile(filepath.Join(prep.RepoDir, "NEW.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := w.Bundle(ctx, "reader-undo", prep.BaseSHA, "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.Files, ",") != "NEW.txt" {
		t.Errorf("bundle files = %v", b.Files)
	}
	// The wipe removes everything, read-only folder included, and so does
	// the next clone into the same run folder.
	if _, err := w.Prepare(ctx, "reader-undo", cloneURL(host), "main", "coder/reader-undo", env); err != nil {
		t.Fatalf("clone over a placed .local: %v", err)
	}
	if err := w.PlaceLocal(ctx, "reader-undo", files, env); err != nil {
		t.Fatal(err)
	}
	if err := w.Wipe("reader-undo"); err != nil {
		t.Fatalf("wipe: %v", err)
	}
	if _, err := os.Stat(w.Dir("reader-undo")); !os.IsNotExist(err) {
		t.Errorf("run folder still there: %v", err)
	}
}

func TestPlaceLocal_NoFilesTouchesNothing(t *testing.T) {
	host, _ := sourceRepo(t)
	w := Workspace{Root: t.TempDir()}
	env := GitEnv(engine(), filepath.Join(t.TempDir(), "home"))
	prep, err := w.Prepare(context.Background(), "reader-undo", cloneURL(host), "main", "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.PlaceLocal(context.Background(), "reader-undo", nil, env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(prep.RepoDir, LocalDir)); !os.IsNotExist(err) {
		t.Errorf(".local made for no files: %v", err)
	}
}

func TestPlaceLocal_RefusesARepositoryThatTracksLocal(t *testing.T) {
	host, _ := sourceRepo(t)
	w := Workspace{Root: t.TempDir()}
	env := GitEnv(engine(), filepath.Join(t.TempDir(), "home"))
	ctx := context.Background()
	prep, err := w.Prepare(ctx, "reader-undo", cloneURL(host), "main", "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prep.RepoDir, LocalDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prep.RepoDir, LocalDir, "x.md"), []byte("tracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, prep.RepoDir, env, "add", "-A")
	gitIn(t, prep.RepoDir, env, "commit", "-q", "-m", "track .local")
	err = w.PlaceLocal(ctx, "reader-undo", []File{{Name: "sketch.md", Text: "x"}}, env)
	if err == nil || !strings.Contains(err.Error(), ".local") {
		t.Fatalf("placed over a tracked .local: %v", err)
	}
}
