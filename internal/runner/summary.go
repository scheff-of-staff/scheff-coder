package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/bundle"
	"github.com/scheff-of-staff/scheff-coder/internal/guides"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/thread"
)

// record is everything a finished run knows, for summary.md and the pull
// request body.
type record struct {
	slug, runID, title, repo, base, branch string
	state, blockedReason, note             string
	reason                                 string // the sandbox's stop reason
	status                                 sandbox.Status
	applied                                *bundle.Applied
	spend                                  float64
	spendSource                            string
	prURL                                  string
	prNumber                               int
	prPlain                                bool // opened as an ordinary pull request: the repository has no drafts
	pushed                                 bool
	finished                               time.Time

	// The loop (C3): what the engine said it ended with (done, question,
	// continue; "" when it did not finish), its answer without that line,
	// the run's number in the thread, the automatic runs before it, and
	// what the thread has left after it.
	ending    string
	answer    string
	runNo     int
	autoRuns  int
	remaining float64

	// What the run was told besides the brief (C5), by name and hash.
	told []told
}

// told is one of the operator's texts a run received.
type told struct {
	what, sha string
	bytes     int
}

// toldList names a run's guides and prompt files for its record, with a
// SHA-256 of each text (the text itself stays in the vault or the
// repository).
func toldList(x *run) []told {
	var out []told
	for _, g := range x.guides {
		what := "the overall guide (`" + guides.Dir + "/CLAUDE.md`)"
		if g.Name == sandbox.GuideProject {
			what = "the project's guide (`CLAUDE.md` on " + x.base + ")"
		}
		out = append(out, told{what: what, sha: sha256Hex(g.Text), bytes: len(g.Text)})
	}
	for _, f := range x.local {
		out = append(out, told{what: "prompt file `" + sandbox.LocalDir + "/" + f.Name + "`", sha: sha256Hex(f.Text), bytes: len(f.Text)})
	}
	return out
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// entryOutcome is the run's outcome as the thread and the front matter
// carry it: what the engine said, or why it stopped.
func (rec *record) entryOutcome() string {
	if rec.reason == sandbox.ReasonDone && rec.ending != "" {
		return rec.ending
	}
	if rec.reason == sandbox.ReasonDone {
		return thread.OutcomeDone
	}
	return "stopped: " + blockedFor(rec.reason)
}

func (rec *record) engine() *sandbox.Summary { return rec.status.Engine }

func (rec *record) commits() int {
	if rec.applied != nil {
		return rec.applied.Commits
	}
	if rec.status.Bundle != nil {
		return rec.status.Bundle.Commits
	}
	return 0
}

func (rec *record) files() []string {
	if rec.applied != nil {
		return rec.applied.Files
	}
	if rec.status.Bundle != nil {
		return rec.status.Bundle.Files
	}
	return nil
}

func (rec *record) outcome() string {
	switch {
	case rec.state == "review" && rec.prURL != "" && rec.prPlain:
		return fmt.Sprintf("review · pull request #%d", rec.prNumber)
	case rec.state == "review" && rec.prURL != "":
		return fmt.Sprintf("review · draft pull request #%d", rec.prNumber)
	case rec.state == "awaiting-input":
		return "awaiting-input · a question for the operator"
	case rec.state == "approved":
		return "continue · the next run starts automatically"
	case rec.state == "blocked":
		s := "blocked · " + rec.blockedReason
		if rec.note != "" {
			s += ": " + rec.note
		}
		return s
	}
	return rec.state
}

// engineLine is one line of metadata about the engine's run.
func (rec *record) engineLine() string {
	e := rec.engine()
	if e == nil {
		return "the engine did not run"
	}
	parts := []string{}
	if e.Result != nil {
		parts = append(parts, fmt.Sprintf("%d turns", e.Result.Turns), "engine estimate $"+usd4(e.Result.CostUSD))
	}
	parts = append(parts, fmt.Sprintf("gateway spend $%s (%s)", usd4(rec.spend), rec.spendSource), "stop: "+rec.reason)
	if e.Init != nil && e.Init.Version != "" {
		parts = append(parts, "engine "+e.Init.Version)
	}
	parts = append(parts, "rules "+rec.status.PromptVersion)
	if e.DeniedEvents > 0 || len(e.Denied) > 0 {
		parts = append(parts, fmt.Sprintf("%d denied tool calls", max(e.DeniedEvents, len(e.Denied))))
	}
	if e.BudgetHit != nil {
		parts = append(parts, "budget refusal seen in "+e.BudgetHit.Where)
	}
	return strings.Join(parts, " · ")
}

func (rec *record) checksLines() []string {
	var out []string
	for _, c := range rec.status.Checks {
		mark := "✓"
		if c.ExitCode != 0 {
			mark = "✗"
		}
		line := fmt.Sprintf("%s `%s` (%.1f s)", mark, c.Command, float64(c.DurationMs)/1000)
		if c.TimedOut {
			line += " timed out"
		} else if c.ExitCode != 0 {
			line += fmt.Sprintf(" exit %d", c.ExitCode)
		}
		out = append(out, line)
	}
	return out
}

func (rec *record) checksSummary() string {
	if len(rec.status.Checks) == 0 {
		return "no checks ran"
	}
	failed := 0
	for _, c := range rec.status.Checks {
		if c.ExitCode != 0 {
			failed++
		}
	}
	if failed == 0 {
		return fmt.Sprintf("%d checks passed", len(rec.status.Checks))
	}
	return fmt.Sprintf("%d of %d checks failed", failed, len(rec.status.Checks))
}

// summaryMarkdown is 04_Projects/<slug>/coding/summary.md: the run's
// record for the operator, with the engine's own summary (model output,
// marked as such) and the output of failed checks.
func (rec *record) summaryMarkdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\ntype: coding-summary\nslug: %s\nrun_id: %s\nrepo: %s\nbranch: %s\nfinished: %s\n---\n\n", rec.slug, rec.runID, rec.repo, rec.branch, rec.finished.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "# %s\n\n", strings.TrimSpace(rec.title))
	fmt.Fprintf(&b, "- **Outcome:** %s\n", rec.outcome())
	if rec.prURL != "" {
		fmt.Fprintf(&b, "- **Pull request:** %s\n", rec.prURL)
	}
	fmt.Fprintf(&b, "- **Repository:** %s · base `%s` · branch `%s`", rec.repo, rec.base, rec.branch)
	if rec.pushed {
		b.WriteString(" (pushed)")
	} else {
		b.WriteString(" (not pushed)")
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "- **Engine:** %s\n", rec.engineLine())
	files := rec.files()
	fmt.Fprintf(&b, "- **Diff:** %d commits, %d files", rec.commits(), len(files))
	if len(files) > 0 {
		shown := files
		if len(shown) > 30 {
			shown = append(shown[:30:30], fmt.Sprintf("and %d more", len(files)-30))
		}
		b.WriteString(": " + strings.Join(shown, ", "))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "- **Checks:** %s\n", rec.checksSummary())
	for _, line := range rec.checksLines() {
		b.WriteString("  - " + line + "\n")
	}
	if e := rec.engine(); e != nil && len(e.Denied) > 0 {
		b.WriteString("- **Denied tool calls:**")
		for i, d := range e.Denied {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(" " + d.Tool)
			if d.Input != "" {
				b.WriteString(" `" + d.Input + "`")
			}
		}
		b.WriteString("\n")
	}
	if len(rec.told) > 0 {
		b.WriteString("- **Told:**\n")
		for _, t := range rec.told {
			fmt.Fprintf(&b, "  - %s: %d bytes, sha256 `%s`\n", t.what, t.bytes, t.sha)
		}
	}
	if rec.answer != "" {
		b.WriteString("\n## The engine's summary\n\n> Model output, as the engine wrote it; the reviewer's judgement applies.\n\n")
		b.WriteString(rec.answer + "\n")
	}
	failed := false
	for _, c := range rec.status.Checks {
		if c.ExitCode == 0 {
			continue
		}
		if !failed {
			b.WriteString("\n## Output of failed checks\n")
			failed = true
		}
		how := fmt.Sprintf("exit %d", c.ExitCode)
		if c.TimedOut {
			how = "timed out"
		}
		if out := strings.TrimSpace(c.Output); out != "" {
			fmt.Fprintf(&b, "\n`%s` (%s):\n\n```\n%s\n```\n", c.Command, how, out)
		} else {
			fmt.Fprintf(&b, "\n`%s` (%s): no output.\n", c.Command, how)
		}
	}
	return b.String()
}

// prBody is the draft pull request's description: the engine's summary
// and a fixed footer with the run's metadata and the project slug.
func (rec *record) prBody() string {
	var b strings.Builder
	if rec.answer != "" {
		b.WriteString(rec.answer + "\n\n")
	} else {
		b.WriteString("(The engine left no summary.)\n\n")
	}
	b.WriteString("---\n")
	fmt.Fprintf(&b, "**Run:** `%s` · %d commits, %d files · %s · %s\n\n", rec.slug, rec.commits(), len(rec.files()), rec.engineLine(), rec.checksSummary())
	for _, line := range rec.checksLines() {
		b.WriteString("- " + line + "\n")
	}
	b.WriteString("\nOpened by scheff-coder, the coding agent of Scheff of Staff, from branch `" + rec.branch + "`. The summary above is the engine's own words; a person reviews before anything merges.\n")
	return b.String()
}

// metaLine is the run in numbers, for its thread entry: commits, files,
// checks, the gateway's spend, turns.
func (rec *record) metaLine() string {
	parts := []string{fmt.Sprintf("%d commits", rec.commits()), fmt.Sprintf("%d files", len(rec.files())), rec.checksSummary(), "$" + usd4(rec.spend)}
	if e := rec.engine(); e != nil && e.Result != nil {
		parts = append(parts, fmt.Sprintf("%d turns", e.Result.Turns))
	}
	return strings.Join(parts, " · ")
}

// prComment is a later run's note on the thread's pull request: the
// run's number and outcome, its answer, and the same metadata footer.
func (rec *record) prComment() string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Run %d** · %s · %d commits, %d files · %s\n\n", rec.runNo, rec.entryOutcome(), rec.commits(), len(rec.files()), rec.checksSummary())
	if rec.answer != "" {
		b.WriteString(rec.answer + "\n\n")
	} else {
		b.WriteString("(The engine left no summary.)\n\n")
	}
	b.WriteString("---\n")
	fmt.Fprintf(&b, "`%s` · run `%s` · %s\n\nPosted by scheff-coder; the text above is the engine's own words.\n", rec.slug, rec.runID, rec.engineLine())
	return b.String()
}

func usd4(v float64) string { return strconv.FormatFloat(v, 'f', 4, 64) }
