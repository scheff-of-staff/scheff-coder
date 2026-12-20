package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/thread"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// endingBody is a fake engine that commits a new file of its own (when
// commit is set), keeps a copy of its arguments in keep, and ends with
// answer, whose \n are JSON escapes.
func endingBody(keep string, commit bool, answer string) string {
	body := `echo '` + sandboxtest.InitLine + `'
cp "$HOME/args.txt" "$(mktemp ` + keep + `/args-XXXXXX)"
`
	if commit {
		body += `f=$(mktemp ./RUN-XXXXXX)
echo work > "$f"
git add -A
git commit -q -m "coder: a run's work"
`
	}
	// printf, not echo: sh's echo may turn the answer's \n escapes into
	// real line breaks and split the JSON line.
	return body + `printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"total_cost_usd":0.01,"result":"` + answer + `"}'
`
}

func (rg *rig) thread(t *testing.T, slug string) []thread.Entry {
	t.Helper()
	return thread.Parse(rg.file(t, "04_Projects/"+slug+"/coding/thread.md"))
}

// reply stands in for POST /reply until it exists: the operator's message
// in the thread, the project queued again.
func (rg *rig) reply(t *testing.T, slug, from, text string) {
	t.Helper()
	e := thread.Entry{At: rg.r.now(), Who: thread.Operator, Text: text}
	if err := rg.v.AppendCodingFile(slug, "thread.md", thread.Header(slug, "x"), e.Markdown()); err != nil {
		t.Fatal(err)
	}
	if err := rg.v.Transition(slug, from, vaultfs.StatusApproved, map[string]string{"auto_runs": "0"}, "reply"); err != nil {
		t.Fatal(err)
	}
}

func argsKept(t *testing.T, keep string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(keep, "args-*"))
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

func TestLoop_AQuestionWaitsWithTheWorkPushedAndTheAnswerInTheThread(t *testing.T) {
	keep := t.TempDir()
	rg := newRig(t, endingBody(keep, true, `Two names fit.\n\n## Questions\n\n1. Keep the old name?\n\nOutcome: question`), []string{"true"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusAwaiting || p.FM["status"] != "active" || p.FM["outcome"] != "question" || p.Runs != 1 ||
		p.FM["head"] == "" || p.FM["your_turn_since"] == "" || p.FM["pr_number"] != "" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if !strings.Contains(strings.Join(rg.f.Branches(t), ","), "coder/reader-undo") {
		t.Error("the work was not pushed")
	}
	if _, prs := rg.gh.snapshot(); len(prs) != 0 {
		t.Error("a question opened a pull request")
	}
	entries := rg.thread(t, "reader-undo")
	if len(entries) != 2 || !entries[0].Brief || entries[0].Text != "Add an Undo affordance after a card is collapsed." {
		t.Fatalf("thread = %+v", entries)
	}
	a := entries[1]
	if a.Who != thread.Agent || a.Outcome != "question" || a.RunID != p.FM["run_id"] || !strings.Contains(a.Text, "Keep the old name?") || strings.Contains(a.Text, "Outcome:") {
		t.Fatalf("the agent's entry = %+v", a)
	}
	if master := rg.file(t, "04_Projects/reader-undo.md"); !strings.Contains(master, "coder: awaiting-input") || strings.Contains(master, "Keep the old name?") {
		t.Errorf("Log:\n%s", master)
	}
}

func TestLoop_AReplyContinuesTheBranchWithTheThreadAndCommentsOnThePR(t *testing.T) {
	keep := t.TempDir()
	rg := newRig(t, endingBody(keep, true, `Did a part.\nOutcome: done`), []string{"true"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	first := rg.project(t, "reader-undo")
	if first.Status != vaultfs.StatusReview || first.FM["pr_number"] != "7" {
		t.Fatalf("run 1 = %s %v", first.Status, first.FM)
	}
	rg.reply(t, "reader-undo", vaultfs.StatusReview, "Now the second part, please.")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusReview || p.Runs != 2 || p.FM["pr_number"] != "7" || p.FM["spend_usd"] != "0.0390" || p.FM["head"] == first.FM["head"] {
		t.Fatalf("run 2 = %s %v", p.Status, p.FM)
	}
	// One branch, both runs' commits, one pull request, a comment for run 2.
	if n := rg.f.Git(t, rg.f.Bare, "rev-list", "--count", rg.f.BaseSHA+"..coder/reader-undo"); n != "2" {
		t.Errorf("the branch has %s commits past main, want 2", n)
	}
	if _, prs := rg.gh.snapshot(); len(prs) != 1 {
		t.Errorf("%d pull requests, want 1", len(prs))
	}
	comments := rg.gh.commentsPosted()
	if len(comments) != 1 || !strings.Contains(comments[0], "Did a part.") || !strings.Contains(comments[0], "Run 2") {
		t.Fatalf("comments = %q", comments)
	}
	// Run 2 was sent the thread and told the branch holds earlier work.
	args := argsKept(t, keep)
	if len(args) != 2 {
		t.Fatalf("%d runs recorded", len(args))
	}
	var second string
	for _, a := range args {
		if strings.Contains(a, "Now the second part, please.") {
			second = a
		}
	}
	if second == "" || !strings.Contains(second, "earlier runs") || !strings.Contains(second, "Did a part.") {
		t.Errorf("run 2's prompt lacks the thread:\n%.2000s", second)
	}
	entries := rg.thread(t, "reader-undo")
	if len(entries) != 4 || entries[2].Who != thread.Operator || entries[3].Who != thread.Agent {
		t.Fatalf("thread = %+v", entries)
	}
}

func TestLoop_ContinueRunsOnAutomaticallyUpToTheLimit(t *testing.T) {
	keep := t.TempDir()
	rg := newRig(t, endingBody(keep, true, `More to do: the views next.\nOutcome: continue`), []string{"true"})
	rg.cfg.MaxAutoRuns = 2
	rg.approved(t, "reader-undo")
	for i, want := range []string{vaultfs.StatusApproved, vaultfs.StatusApproved, vaultfs.StatusBlocked} {
		if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
			t.Fatal(err)
		}
		if p := rg.project(t, "reader-undo"); p.Status != want {
			t.Fatalf("after run %d: %s %v, want %s", i+1, p.Status, p.FM, want)
		}
	}
	p := rg.project(t, "reader-undo")
	if p.FM["blocked_reason"] != vaultfs.BlockedAuto || p.Runs != 3 || p.AutoRuns != 2 || p.FM["your_turn_since"] == "" {
		t.Fatalf("project = %v", p.FM)
	}
	master := rg.file(t, "04_Projects/reader-undo.md")
	for _, want := range []string{"approved · continuing automatically (1 of 2)", "approved · continuing automatically (2 of 2)", "blocked · auto"} {
		if !strings.Contains(master, want) {
			t.Errorf("Log lacks %q:\n%s", want, master)
		}
	}
	if n := rg.f.Git(t, rg.f.Bare, "rev-list", "--count", rg.f.BaseSHA+"..coder/reader-undo"); n != "3" {
		t.Errorf("the branch has %s commits, want all three runs'", n)
	}
}

func TestLoop_ContinueWithoutACommitComesBack(t *testing.T) {
	keep := t.TempDir()
	rg := newRig(t, endingBody(keep, false, `I looked around.\nOutcome: continue`), []string{"true"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedAuto {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if got := strings.Join(rg.f.Branches(t), ","); got != "main" {
		t.Errorf("branches = %s", got)
	}
}

func TestLoop_TheThreadsBudgetCapsTheKeyAndThenStopsTheThread(t *testing.T) {
	keep := t.TempDir()
	rg := newRig(t, endingBody(keep, true, `Done.\nOutcome: done`), []string{"true"})
	rg.approved(t, "reader-undo")
	if err := rg.v.SetFields("reader-undo", map[string]string{"thread_budget_usd": "6", "spend_usd": "4"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	generated, _ := rg.gw.snapshot()
	if len(generated) != 1 || generated[0]["max_budget"] != 2.0 {
		t.Fatalf("key = %v; want the thread's remaining $2, not the run's $5", generated)
	}
	if p := rg.project(t, "reader-undo"); p.FM["spend_usd"] != "4.0195" {
		t.Errorf("thread spend = %s", p.FM["spend_usd"])
	}
	// Spent: the next run stops before a key is made.
	rg.reply(t, "reader-undo", vaultfs.StatusReview, "One more thing.")
	if err := rg.v.SetFields("reader-undo", map[string]string{"spend_usd": "5.99"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedBudget || p.FM["your_turn_since"] == "" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 1 {
		t.Error("a key was made for a spent thread")
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "the thread's budget is spent") {
		t.Error("the Log does not say why")
	}
}

func TestLoop_TheAnswersEntryCarriesTheRunInNumbers(t *testing.T) {
	keep := t.TempDir()
	rg := newRig(t, endingBody(keep, true, `Done.\nOutcome: done`), []string{"true"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	e := rg.thread(t, "reader-undo")
	if len(e) != 2 || e[1].Meta != "1 commits · 1 files · 1 checks passed · $0.0195 · 3 turns · coding-best · effort default" {
		t.Fatalf("entry = %+v", e[len(e)-1])
	}
}
