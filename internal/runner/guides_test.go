package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// seeBody is an engine that copies what it was given (its arguments, the
// .local folder's listing and one prompt file) to out, then commits
// NEW.txt like HappyBody.
func seeBody(out string) string {
	return `echo '` + sandboxtest.InitLine + `'
cp "$HOME/args.txt" "` + out + `/args.txt"
ls -A .local > "` + out + `/local.txt" 2>/dev/null || true
cat .local/sketch.md > "` + out + `/sketch.txt" 2>/dev/null || true
cat CLAUDE.md > "` + out + `/worktree-guide.txt" 2>/dev/null || true
echo greeting > NEW.txt
git add -A
git commit -q -m "coder: add NEW.txt"
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"total_cost_usd":0.01,"result":"Added NEW.txt."}'
`
}

// smuggleBody force-adds a prompt file to a commit.
const smuggleBody = `echo '` + sandboxtest.InitLine + `'
echo greeting > NEW.txt
git add NEW.txt
git add -f .local/sketch.md
git commit -q -m "coder: add NEW.txt and a prompt file"
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"total_cost_usd":0.01,"result":"Done."}'
`

func vaultWrite(t *testing.T, rg *rig, rel, body string) {
	t.Helper()
	p := filepath.Join(rg.v.Root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixtureGuide commits CLAUDE.md to the fixture's main.
func fixtureGuide(t *testing.T, rg *rig, text string) {
	t.Helper()
	parent := t.TempDir()
	work := filepath.Join(parent, "repo")
	rg.f.Git(t, parent, "clone", "-q", "--branch", "main", rg.f.Bare, work)
	if err := os.WriteFile(filepath.Join(work, "CLAUDE.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	rg.f.Git(t, work, "add", "-A")
	rg.f.Git(t, work, "commit", "-q", "-m", "guide")
	rg.f.Git(t, work, "push", "-q", "origin", "main")
}

const localDir = "06_Reference/coding/local/scheff-of-staff--scheff-reader/"

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return string(b)
}

func TestRun_TheGuidesAndPromptFilesReachTheRun(t *testing.T) {
	out := t.TempDir()
	rg := newRig(t, seeBody(out), []string{"test -f NEW.txt"})
	vaultWrite(t, rg, "06_Reference/coding/CLAUDE.md", "OVERALL: tests first.\n")
	vaultWrite(t, rg, localDir+"sketch.md", "SKETCH: one screen.\n")
	vaultWrite(t, rg, localDir+"ideas.txt", "IDEAS\n")
	fixtureGuide(t, rg, "PROJECT: a calm puzzle.\n")
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusReview {
		t.Fatalf("state = %s %v", p.Status, p.FM)
	}
	args := read(t, filepath.Join(out, "args.txt"))
	for _, want := range []string{"OVERALL: tests first.", "PROJECT: a calm puzzle.", "`.local/sketch.md`", "`.local/ideas.txt`"} {
		if !strings.Contains(args, want) {
			t.Errorf("the engine wasn't told %q", want)
		}
	}
	if got := strings.Fields(read(t, filepath.Join(out, "local.txt"))); strings.Join(got, ",") != "ideas.txt,sketch.md" {
		t.Errorf(".local = %v", got)
	}
	if got := read(t, filepath.Join(out, "sketch.txt")); got != "SKETCH: one screen.\n" {
		t.Errorf("sketch = %q", got)
	}
	// Pushed without the prompt files.
	files := rg.f.Git(t, rg.f.Bare, "ls-tree", "-r", "--name-only", "coder/reader-undo")
	if strings.Contains(files, ".local") {
		t.Errorf("pushed .local: %s", files)
	}
	// The record says what the run was told, by name and hash, not text.
	s := rg.file(t, "04_Projects/reader-undo/coding/summary.md")
	for _, want := range []string{"overall guide", "CLAUDE.md", "sketch.md", "ideas.txt",
		sum("OVERALL: tests first.\n"), sum("PROJECT: a calm puzzle.\n"), sum("SKETCH: one screen.\n")} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q", want)
		}
	}
	if strings.Contains(s, "SKETCH: one screen") || strings.Contains(s, "OVERALL: tests first") {
		t.Error("the summary carries a guide's text")
	}
	// The pull request names no prompt file.
	if _, prs := rg.gh.snapshot(); len(prs) != 1 || strings.Contains(prs[0]["body"].(string), "sketch.md") {
		t.Errorf("pull request body names a prompt file: %v", prs)
	}
	if reads, _ := rg.gh.readSnapshot(); reads != 2 {
		t.Errorf("read tokens = %d, want 2: the guide is read with the source's", reads)
	}
	if entries, _ := os.ReadDir(rg.r.Work); len(entries) != 0 {
		t.Errorf("left in the service's scratch folder: %v", entries)
	}
}

func TestRun_GuideOffLeavesTheProjectGuideOut(t *testing.T) {
	out := t.TempDir()
	rg := newRig(t, seeBody(out), []string{"test -f NEW.txt"})
	off := false
	rg.cfg.Repos[0].Guide = &off
	fixtureGuide(t, rg, "PROJECT: a calm puzzle.\n")
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if args := read(t, filepath.Join(out, "args.txt")); strings.Contains(args, "PROJECT: a calm puzzle.") {
		t.Error("the project guide was sent with guide: false")
	}
}

func TestRun_PromptFilesOverTheCapFailBeforeAKeyIsMade(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	vaultWrite(t, rg, localDir+"big.md", strings.Repeat("x", sandbox.MaxLocal+1))
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
		t.Fatalf("state = %s", p.Status)
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "prompt files") {
		t.Error("the Log doesn't name the prompt files")
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 0 {
		t.Error("a gateway key was made")
	}
}

func TestRun_AProjectGuideOverTheCapFailsBeforeAKeyIsMade(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	fixtureGuide(t, rg, strings.Repeat("x", sandbox.MaxGuide+1))
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
		t.Fatalf("state = %s", p.Status)
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "CLAUDE.md") {
		t.Error("the Log doesn't name CLAUDE.md")
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 0 {
		t.Error("a gateway key was made")
	}
}

func TestRun_ACommittedPromptFileIsNeverPushed(t *testing.T) {
	rg := newRig(t, smuggleBody, []string{"test -f NEW.txt"})
	rg.cfg.DenyPaths = []string{"secrets/**"} // settings that name other paths still deny .local/
	vaultWrite(t, rg, localDir+"sketch.md", "SKETCH\n")
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedUnsafe {
		t.Fatalf("state = %s %v", p.Status, p.FM)
	}
	if got := strings.Join(rg.f.Branches(t), ","); got != "main" {
		t.Errorf("branches = %s: something was pushed", got)
	}
}
