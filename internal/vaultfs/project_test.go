package vaultfs

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fixture = `---
type: project
kind: coding
coding_status: proposed
status: active
created: 2026-12-07T09:00:00Z
repo: scheff-of-staff/scheff-reader
base: main
budget_usd: 5
spend_usd: 0
time_limit_min: 60
model: coding-best
tags:
  - project
  - coding
---

# Reader: Undo on a collapsed card

## Request

Add an Undo affordance after a card is collapsed.
Keep the existing keyboard shortcuts.

## Log

- **2026-12-07T09:00:00Z** — coder: proposed · file
`

var fixedNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func setup(t *testing.T, files map[string]string) *Vault {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ProjectsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	v := New(root)
	v.Now = func() time.Time { return fixedNow }
	return v
}

func read(t *testing.T, v *Vault, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(v.Root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestListWithStatus_FiltersKindAndState(t *testing.T) {
	v := setup(t, map[string]string{
		"reader.md":   fixture,
		"done.md":     strings.Replace(fixture, "coding_status: proposed", "coding_status: done", 1),
		"research.md": strings.Replace(fixture, "kind: coding", "kind: research", 1),
		"plain.md":    "---\ntype: project\nstatus: active\n---\n# Plain\n",
		"Bad Slug.md": fixture,
		"notes.txt":   fixture,
	})
	got, err := v.ListWithStatus(StatusProposed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"reader"}) {
		t.Fatalf("ListWithStatus(proposed) = %v", got)
	}
	all, err := v.ListCoding()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(all, []string{"done", "reader"}) {
		t.Fatalf("ListCoding() = %v", all)
	}
}

func TestLoad(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	p, err := v.Load("reader")
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Reader: Undo on a collapsed card" {
		t.Fatalf("Title = %q", p.Title)
	}
	if p.Status != StatusProposed || p.Repo != "scheff-of-staff/scheff-reader" || p.Base != "main" || p.Model != "coding-best" {
		t.Fatalf("status/repo/base/model = %q %q %q %q", p.Status, p.Repo, p.Base, p.Model)
	}
	if p.BudgetUSD != 5 || p.SpendUSD != 0 || p.TimeLimitMin != 60 || p.Branch != "" {
		t.Fatalf("budget/spend/time/branch = %v %v %v %q", p.BudgetUSD, p.SpendUSD, p.TimeLimitMin, p.Branch)
	}
	if p.Request != "Add an Undo affordance after a card is collapsed.\nKeep the existing keyboard shortcuts." {
		t.Fatalf("Request = %q", p.Request)
	}
	if !v.Exists("reader") || v.Exists("other") || v.Exists("../reader") {
		t.Fatal("Exists is wrong")
	}
}

func TestLoad_RequestStopsAtTheLogOnly(t *testing.T) {
	// A prompt may contain headings of its own; only "## Log" ends it.
	withHeading := strings.Replace(fixture, "Keep the existing keyboard shortcuts.", "## Acceptance\n\n- it works", 1)
	v := setup(t, map[string]string{"reader.md": withHeading})
	p, err := v.Load("reader")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Request, "## Acceptance") || strings.Contains(p.Request, "coder: proposed") {
		t.Fatalf("Request = %q", p.Request)
	}
}

func TestLoad_RejectsNonCodingAndBadSlug(t *testing.T) {
	v := setup(t, map[string]string{
		"plain.md":    "---\ntype: project\n---\n# P\n",
		"research.md": strings.Replace(fixture, "kind: coding", "kind: research", 1),
	})
	if _, err := v.Load("plain"); !errors.Is(err, ErrNotCoding) {
		t.Fatalf("plain project: %v", err)
	}
	if _, err := v.Load("research"); !errors.Is(err, ErrNotCoding) {
		t.Fatalf("research project: %v", err)
	}
	if _, err := v.Load("../etc/passwd"); err == nil {
		t.Fatal("traversal slug must be rejected")
	}
	if _, err := v.Load("missing"); err == nil {
		t.Fatal("missing project must be an error")
	}
}

func TestTransition_SetsStatusesFieldsAndLog(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	err := v.Transition("reader", StatusProposed, StatusApproved, map[string]string{"approved_at": fixedNow.Format(time.RFC3339)}, "dashboard")
	if err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/reader.md")
	for _, want := range []string{
		"coding_status: approved\n", "\nstatus: active\n", "approved_at: 2026-12-07T10:00:00Z\n",
		"- **2026-12-07T10:00:00Z** — coder: approved · dashboard\n",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Count(s, "coding_status:") != 1 || strings.Count(s, "\nstatus:") != 1 || strings.Count(s, "approved_at:") != 1 {
		t.Fatalf("fields duplicated:\n%s", s)
	}
	if !strings.Contains(s, "tags:\n  - project\n  - coding\n") {
		t.Fatalf("list front matter damaged:\n%s", s)
	}
	if !strings.HasSuffix(s, "- **2026-12-07T09:00:00Z** — coder: proposed · file\n- **2026-12-07T10:00:00Z** — coder: approved · dashboard\n") {
		t.Fatalf("log order:\n%s", s)
	}
	p, err := v.Load("reader")
	if err != nil || p.Status != StatusApproved || p.FM["approved_at"] != "2026-12-07T10:00:00Z" {
		t.Fatalf("reload: %+v %v", p, err)
	}
}

func TestTransition_CallersCannotOverrideTheStates(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	err := v.Transition("reader", StatusProposed, StatusApproved, map[string]string{"coding_status": "done", "status": "done"}, "")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := v.Load("reader")
	if p.Status != StatusApproved || p.FM["status"] != "active" {
		t.Fatalf("states overridden: %q %q", p.Status, p.FM["status"])
	}
	if s := read(t, v, "04_Projects/reader.md"); !strings.Contains(s, "— coder: approved\n") {
		t.Fatalf("bare bullet without a note:\n%s", s)
	}
}

func TestTransition_RefusesWrongStateUnknownEdgeAndNonCoding(t *testing.T) {
	v := setup(t, map[string]string{
		"reader.md":   fixture,
		"research.md": strings.Replace(fixture, "kind: coding", "kind: research", 1),
	})
	before := read(t, v, "04_Projects/reader.md")
	if err := v.Transition("reader", StatusApproved, StatusPreparing, nil, ""); !errors.Is(err, ErrState) {
		t.Fatalf("wrong current state: %v", err)
	}
	if err := v.Transition("reader", StatusProposed, StatusWorking, nil, ""); !errors.Is(err, ErrTransition) {
		t.Fatalf("unknown edge: %v", err)
	}
	if err := v.Transition("reader", "sideways", StatusWorking, nil, ""); !errors.Is(err, ErrTransition) {
		t.Fatalf("unknown state: %v", err)
	}
	if err := v.Transition("research", StatusProposed, StatusApproved, nil, ""); !errors.Is(err, ErrNotCoding) {
		t.Fatalf("research project: %v", err)
	}
	if err := v.Transition("../reader", StatusProposed, StatusApproved, nil, ""); err == nil {
		t.Fatal("bad slug accepted")
	}
	if err := v.Transition("missing", StatusProposed, StatusApproved, nil, ""); err == nil {
		t.Fatal("missing project accepted")
	}
	if after := read(t, v, "04_Projects/reader.md"); after != before {
		t.Fatalf("a refused transition changed the file:\n%s", after)
	}
}

func TestTransition_WholeRunAndCoarseStatuses(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	steps := []struct{ from, to, coarse string }{
		{StatusProposed, StatusApproved, "active"},
		{StatusApproved, StatusPreparing, "active"},
		{StatusPreparing, StatusWorking, "active"},
		{StatusWorking, StatusAwaiting, "active"},
		{StatusAwaiting, StatusApproved, "active"},
		{StatusApproved, StatusPreparing, "active"},
		{StatusPreparing, StatusWorking, "active"},
		{StatusWorking, StatusPushing, "active"},
		{StatusPushing, StatusBlocked, "paused"},
		{StatusBlocked, StatusApproved, "active"},
		{StatusApproved, StatusFailed, "paused"},
		{StatusFailed, StatusDone, "done"},
	}
	for _, st := range steps {
		if err := v.Transition("reader", st.from, st.to, nil, ""); err != nil {
			t.Fatalf("%s → %s: %v", st.from, st.to, err)
		}
		p, _ := v.Load("reader")
		if p.Status != st.to || p.FM["status"] != st.coarse {
			t.Fatalf("after %s → %s: %q %q", st.from, st.to, p.Status, p.FM["status"])
		}
	}
	if err := v.Transition("reader", StatusDone, StatusApproved, nil, ""); !errors.Is(err, ErrTransition) {
		t.Fatalf("done is final: %v", err)
	}
	if s := read(t, v, "04_Projects/reader.md"); strings.Count(s, "— coder: ") != len(steps)+1 {
		t.Fatalf("one Log bullet per transition expected:\n%s", s)
	}
}

func TestCanTransition_Table(t *testing.T) {
	want := map[string][]string{
		StatusProposed:  {StatusApproved, StatusDone},
		StatusApproved:  {StatusPreparing, StatusBlocked, StatusFailed},
		StatusPreparing: {StatusWorking, StatusFailed},
		StatusWorking:   {StatusAwaiting, StatusPushing, StatusReview, StatusBlocked, StatusFailed},
		StatusPushing:   {StatusReview, StatusAwaiting, StatusApproved, StatusBlocked, StatusFailed},
		StatusAwaiting:  {StatusApproved, StatusDone},
		StatusReview:    {StatusApproved, StatusDone},
		StatusBlocked:   {StatusApproved, StatusDone},
		StatusFailed:    {StatusApproved, StatusDone},
		StatusDone:      {},
	}
	for from, tos := range want {
		if !Known(from) {
			t.Fatalf("%s unknown", from)
		}
		allowed := map[string]bool{}
		for _, to := range tos {
			allowed[to] = true
		}
		for to := range want {
			if CanTransition(from, to) != allowed[to] {
				t.Fatalf("CanTransition(%s, %s) = %v", from, to, !allowed[to])
			}
		}
	}
	if Known("sideways") || CanTransition(StatusProposed, "sideways") {
		t.Fatal("unknown states must not be known or reachable")
	}
}

func TestCreate_WritesTheTemplateAndKeepsThePromptOutOfTheLog(t *testing.T) {
	v := setup(t, nil)
	np := NewProject{Title: "Hub: tidy the  Makefile\nhelp", Request: "Group the targets by area.\n\nKeep the help text under 80 columns.",
		Repo: "scheff-of-staff/scheff-of-staff", Base: "main", Model: "coding-best", Source: "form", BudgetUSD: 7.5, TimeLimitMin: 45}
	if err := v.Create("tidy-makefile", np); err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/tidy-makefile.md")
	for _, want := range []string{
		"---\ntype: project\nkind: coding\ncoding_status: proposed\nstatus: active\ncreated: 2026-12-07T10:00:00Z\n",
		"repo: scheff-of-staff/scheff-of-staff\nbase: main\nbudget_usd: 7.5\nspend_usd: 0\ntime_limit_min: 45\nmodel: coding-best\ntags:\n  - project\n  - coding\n---\n",
		// The title's run of spaces and its newline collapse to single spaces.
		"\n# Hub: tidy the Makefile help\n\n## Request\n\nGroup the targets by area.\n\nKeep the help text under 80 columns.\n\n## Log\n\n- **2026-12-07T10:00:00Z** — coder: proposed · form\n",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	logPart := s[strings.Index(s, "## Log"):]
	if strings.Contains(logPart, "Group the targets") {
		t.Fatalf("prompt text in the Log:\n%s", logPart)
	}
	p, err := v.Load("tidy-makefile")
	if err != nil || p.BudgetUSD != 7.5 || p.TimeLimitMin != 45 || p.Status != StatusProposed || p.Request != "Group the targets by area.\n\nKeep the help text under 80 columns." {
		t.Fatalf("reload: %+v %v", p, err)
	}
	if err := v.Create("tidy-makefile", np); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v", err)
	}
	if err := v.Create("../escape", np); err == nil {
		t.Fatal("bad slug accepted")
	}
	for _, bad := range []NewProject{
		{Request: "x", Repo: "o/r", Base: "main", Model: "m"},
		{Title: "t", Repo: "o/r", Base: "main", Model: "m"},
		{Title: "t", Request: "x", Base: "main", Model: "m"},
		{Title: "t", Request: "x", Repo: "o/r", Model: "m"},
		{Title: "t", Request: "x", Repo: "o/r", Base: "main"},
	} {
		if err := v.Create("another", bad); err == nil {
			t.Fatalf("incomplete project accepted: %+v", bad)
		}
	}
	if v.Exists("another") {
		t.Fatal("a refused create left a file")
	}
}

func TestCreate_QuotesValuesThatNeedIt(t *testing.T) {
	v := setup(t, nil)
	np := NewProject{Title: "T", Request: "R", Repo: "o/r", Base: "feature/x y", Model: "alias: odd", BudgetUSD: 5, TimeLimitMin: 60}
	if err := v.Create("quoted", np); err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/quoted.md")
	if !strings.Contains(s, `base: "feature/x y"`) || !strings.Contains(s, `model: "alias: odd"`) {
		t.Fatalf("values not quoted:\n%s", s)
	}
	p, _ := v.Load("quoted")
	if p.Base != "feature/x y" || p.Model != "alias: odd" {
		t.Fatalf("round trip: %q %q", p.Base, p.Model)
	}
}

func TestSetFields_UpdatesAddsAndLogs(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	if err := v.SetFields("reader", map[string]string{"spend_usd": "0.42", "run_id": Quote("r-1")}, "spend 0.42"); err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/reader.md")
	for _, want := range []string{"spend_usd: 0.42\n", `run_id: "r-1"`, "- **2026-12-07T10:00:00Z** — coder: spend 0.42\n"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Count(s, "spend_usd:") != 1 {
		t.Fatalf("spend duplicated:\n%s", s)
	}
	if err := v.SetFields("reader", map[string]string{"coding_status": StatusDone}, ""); !errors.Is(err, ErrTransition) {
		t.Fatalf("SetFields must not change states: %v", err)
	}
}

func TestSetFields_CreatesLogWhenMissing(t *testing.T) {
	v := setup(t, map[string]string{"x.md": "---\nkind: coding\ncoding_status: proposed\n---\n# X\n"})
	if err := v.SetFields("x", map[string]string{"spend_usd": "1"}, "entry"); err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/x.md")
	if strings.Count(s, "coder: entry") != 1 || !strings.Contains(s, "## Log\n\n- **2026-12-07T10:00:00Z** — coder: entry\n") {
		t.Fatalf("log not created once:\n%s", s)
	}
}

func TestWriteCodingFile_ScopedToSubtree(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	rel, err := v.WriteCodingFile("reader", "summary.md", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if rel != "04_Projects/reader/coding/summary.md" || read(t, v, rel) != "hello" {
		t.Fatalf("rel = %q", rel)
	}
	if got, err := v.ReadCodingFile("reader", "summary.md"); err != nil || got != "hello" {
		t.Fatalf("ReadCodingFile = %q %v", got, err)
	}
	// An absolute path is joined UNDER the coding dir, never honoured.
	if rel, err := v.WriteCodingFile("reader", "/etc/passwd", "x"); err != nil || rel != "04_Projects/reader/coding/etc/passwd" {
		t.Fatalf("absolute path should be contained, got %q %v", rel, err)
	}
	for _, bad := range []string{"../reader.md", "../../x.md", "notes/../../../escape.md", "..", "."} {
		if _, err := v.WriteCodingFile("reader", bad, "x"); err == nil {
			t.Fatalf("write to %q should be refused", bad)
		}
		if _, err := v.ReadCodingFile("reader", bad); err == nil {
			t.Fatalf("read of %q should be refused", bad)
		}
	}
	if _, err := v.WriteCodingFile("../x", "a.md", "x"); err == nil {
		t.Fatal("bad slug must be refused")
	}
	if s := read(t, v, "04_Projects/reader.md"); s != fixture {
		t.Fatal("master file touched by a coding-file write")
	}
}

func TestCoarseStatusQuoteAndLogLine(t *testing.T) {
	for in, want := range map[string]string{StatusDone: "done", StatusBlocked: "paused", StatusFailed: "paused", StatusWorking: "active", StatusProposed: "active", StatusReview: "active"} {
		if got := CoarseStatus(in); got != want {
			t.Fatalf("CoarseStatus(%q) = %q", in, got)
		}
	}
	if got := Quote("a \"b\" \\ c\nd"); got != `"a \"b\" \\ c d"` {
		t.Fatalf("Quote = %s", got)
	}
	if got := LogLine(fixedNow, "review · PR #12"); got != "**2026-12-07T10:00:00Z** — coder: review · PR #12" {
		t.Fatalf("LogLine = %q", got)
	}
	for _, r := range []string{BlockedBudget, BlockedTime, BlockedTests, BlockedUnsafe, BlockedNothing, BlockedError, BlockedTurns} {
		if !ValidBlockedReason(r) {
			t.Fatalf("%s should be a reason", r)
		}
	}
	if ValidBlockedReason("tired") {
		t.Fatal("unknown reason accepted")
	}
}
