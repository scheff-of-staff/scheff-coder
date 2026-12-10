package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const minimal = `{"repos": [{"name": "scheff-of-staff/scheff-reader", "check": ["make check"]}]}`

func TestParse_AppliesDefaults(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	r, ok := c.Repo("scheff-of-staff/scheff-reader")
	if !ok || r.Base != "main" || !reflect.DeepEqual(r.Check, []string{"make check"}) {
		t.Fatalf("repo = %+v %v", r, ok)
	}
	if c.Model != "coding-best" || c.DefaultBudgetUSD != 5 || c.BudgetCeilingUSD != 10 || c.DefaultTimeLimitMin != 60 ||
		c.MaxTimeLimitMin != 120 || c.MaxRuns != 1 || c.MaxTurns != 200 || c.MaxFilesChanged != 200 {
		t.Fatalf("defaults: %+v", c)
	}
	if !reflect.DeepEqual(c.DenyPaths, DefaultDenyPaths) {
		t.Fatalf("deny paths = %v", c.DenyPaths)
	}
	if _, ok := c.Repo("scheff-of-staff/other"); ok {
		t.Fatal("unknown repo found")
	}
}

func TestParse_KeepsExplicitValues(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "o/r", "base": "develop", "check": ["go test ./...", "make lint"]}],
	  "model": "coding-fast", "default_budget_usd": 2, "budget_ceiling_usd": 4, "default_time_limit_min": 30,
	  "max_time_limit_min": 90, "max_runs": 2, "max_turns": 50, "max_files_changed": 20, "deny_paths": ["secrets/**"]}`))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := c.Repo("o/r")
	if r.Base != "develop" || len(r.Check) != 2 || c.Model != "coding-fast" || c.MaxRuns != 2 || c.MaxFilesChanged != 20 ||
		!reflect.DeepEqual(c.DenyPaths, []string{"secrets/**"}) {
		t.Fatalf("explicit values lost: %+v %+v", c, r)
	}
}

func TestParse_Rejects(t *testing.T) {
	// A limit of 0 means "use the default" (JSON cannot tell 0 from
	// absent); nothing below opens a door, so only values that would are
	// refused.
	cases := map[string]string{
		"bad repo name":   `{"repos": [{"name": "../x", "check": ["make"]}]}`,
		"no owner":        `{"repos": [{"name": "reader", "check": ["make"]}]}`,
		"no check":        `{"repos": [{"name": "o/r", "check": []}]}`,
		"blank check":     `{"repos": [{"name": "o/r", "check": [" "]}]}`,
		"duplicate repo":  `{"repos": [{"name": "o/r", "check": ["make"]}, {"name": "o/r", "check": ["make"]}]}`,
		"bad base":        `{"repos": [{"name": "o/r", "base": "a b", "check": ["make"]}]}`,
		"ceiling < def":   `{"repos": [{"name": "o/r", "check": ["make"]}], "default_budget_usd": 5, "budget_ceiling_usd": 4}`,
		"time max < def":  `{"repos": [{"name": "o/r", "check": ["make"]}], "default_time_limit_min": 60, "max_time_limit_min": 30}`,
		"too many runs":   `{"repos": [{"name": "o/r", "check": ["make"]}], "max_runs": 9}`,
		"empty deny":      `{"repos": [{"name": "o/r", "check": ["make"]}], "deny_paths": []}`,
		"negative budget": `{"repos": [{"name": "o/r", "check": ["make"]}], "default_budget_usd": -1}`,
		"not json":        `{"repos": [`,
		"unknown key":     `{"repos": [{"name": "o/r", "check": ["make"]}], "max_run": 2}`,
	}
	for name, body := range cases {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// An empty allowlist is a coding agent with nothing to work on: the
// service starts and refuses every proposal, so taking every repository
// off needs no other step.
func TestParse_AnEmptyAllowlistStartsAndRefusesEveryProposal(t *testing.T) {
	for _, body := range []string{`{"repos": []}`, `{}`} {
		c, err := Parse([]byte(body))
		if err != nil || len(c.Repos) != 0 {
			t.Fatalf("%s: %+v %v", body, c, err)
		}
		_, err = c.Normalize(Proposal{Repo: "o/r", Prompt: strings.Repeat("x", 40)})
		if err == nil || !strings.Contains(err.Error(), "not in the allowlist") {
			t.Errorf("%s: proposal = %v", body, err)
		}
	}
}

func TestLoad_ReadsAFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "coder.json")
	if err := os.WriteFile(path, []byte(minimal), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || len(c.Repos) != 1 {
		t.Fatalf("Load: %+v %v", c, err)
	}
	if _, err := Load(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestNormalize_AppliesDefaultsAndRefusesBadProposals(t *testing.T) {
	c, _ := Parse([]byte(minimal))
	long := strings.Repeat("Add an undo affordance. ", 10)
	p, err := c.Normalize(Proposal{Repo: "scheff-of-staff/scheff-reader", Prompt: long})
	if err != nil {
		t.Fatal(err)
	}
	if p.Base != "main" || p.BudgetUSD != 5 || p.TimeLimitMin != 60 || p.Prompt != strings.TrimSpace(long) {
		t.Fatalf("defaults not applied: %+v", p)
	}
	p, err = c.Normalize(Proposal{Repo: "scheff-of-staff/scheff-reader", Base: "release/2.0", Prompt: long, BudgetUSD: 9.5, TimeLimitMin: 120})
	if err != nil || p.Base != "release/2.0" || p.BudgetUSD != 9.5 || p.TimeLimitMin != 120 {
		t.Fatalf("explicit values: %+v %v", p, err)
	}
	bad := map[string]Proposal{
		"unknown repo":    {Repo: "scheff-of-staff/other", Prompt: long},
		"empty repo":      {Prompt: long},
		"short prompt":    {Repo: "scheff-of-staff/scheff-reader", Prompt: "too short"},
		"long prompt":     {Repo: "scheff-of-staff/scheff-reader", Prompt: strings.Repeat("x", 4001)},
		"log heading":     {Repo: "scheff-of-staff/scheff-reader", Prompt: long + "\n## Log\n" + long},
		"nul in prompt":   {Repo: "scheff-of-staff/scheff-reader", Prompt: long + "\x00"},
		"budget over":     {Repo: "scheff-of-staff/scheff-reader", Prompt: long, BudgetUSD: 10.01},
		"budget negative": {Repo: "scheff-of-staff/scheff-reader", Prompt: long, BudgetUSD: -1},
		"time over":       {Repo: "scheff-of-staff/scheff-reader", Prompt: long, TimeLimitMin: 121},
		"time negative":   {Repo: "scheff-of-staff/scheff-reader", Prompt: long, TimeLimitMin: -5},
		"base traversal":  {Repo: "scheff-of-staff/scheff-reader", Prompt: long, Base: "../main"},
		"base space":      {Repo: "scheff-of-staff/scheff-reader", Prompt: long, Base: "my branch"},
		"base dash":       {Repo: "scheff-of-staff/scheff-reader", Prompt: long, Base: "-x"},
		"base lock":       {Repo: "scheff-of-staff/scheff-reader", Prompt: long, Base: "main.lock"},
		"base slash end":  {Repo: "scheff-of-staff/scheff-reader", Prompt: long, Base: "main/"},
		"base coder":      {Repo: "scheff-of-staff/scheff-reader", Prompt: long, Base: "coder/other-task"},
	}
	for name, in := range bad {
		if _, err := c.Normalize(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidBranch(t *testing.T) {
	for _, ok := range []string{"main", "release/2.0", "feat/x_y.z", "v1"} {
		if !ValidBranch(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "-x", "a b", "a..b", "a/", "a.lock", "a//b", "/a", "a\\b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a@{b", strings.Repeat("a", 101)} {
		if ValidBranch(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestSlugifyAndBranchFor(t *testing.T) {
	cases := map[string]string{
		"Reader: Undo on a collapsed card": "reader-undo-on-a-collapsed-card",
		"  --Hello World!!  ":              "hello-world",
		"###":                              "",
		"Ünïcödé café":                     "n-c-d-caf", // every non-ASCII run becomes one hyphen
		strings.Repeat("abcde-", 10):       "abcde-abcde-abcde-abcde-abcde-abcde-abcd",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
	if BranchFor("reader-undo") != "coder/reader-undo" {
		t.Fatalf("BranchFor = %q", BranchFor("reader-undo"))
	}
}
