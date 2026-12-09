package config

import (
	"strings"
	"testing"
)

const oneRepo = `"repos":[{"name":"o/r","check":["make check"]}]`

func TestParse_ThreadDefaults(t *testing.T) {
	c, err := Parse([]byte(`{` + oneRepo + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.DefaultThreadBudgetUSD != 20 || c.ThreadBudgetCeilingUSD != 50 || c.MaxAutoRuns != 3 {
		t.Fatalf("thread defaults = %v %v %v", c.DefaultThreadBudgetUSD, c.ThreadBudgetCeilingUSD, c.MaxAutoRuns)
	}
	c, err = Parse([]byte(`{` + oneRepo + `,"default_thread_budget_usd":30,"thread_budget_ceiling_usd":100,"max_auto_runs":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.DefaultThreadBudgetUSD != 30 || c.ThreadBudgetCeilingUSD != 100 || c.MaxAutoRuns != 5 {
		t.Fatalf("thread settings = %v %v %v", c.DefaultThreadBudgetUSD, c.ThreadBudgetCeilingUSD, c.MaxAutoRuns)
	}
}

func TestParse_ThreadSettingsAreBounded(t *testing.T) {
	for name, extra := range map[string]string{
		"ceiling under the default":     `"default_thread_budget_usd":30,"thread_budget_ceiling_usd":20`,
		"thread under one run":          `"default_budget_usd":5,"default_thread_budget_usd":4`,
		"negative thread budget":        `"default_thread_budget_usd":-1`,
		"too many automatic runs":       `"max_auto_runs":11`,
		"negative automatic runs":       `"max_auto_runs":-1`,
		"ceiling beyond reason":         `"thread_budget_ceiling_usd":1000`,
		"misspelled key still refused":  `"max_autoruns":3`,
		"thread ceiling under run ceil": `"budget_ceiling_usd":10,"thread_budget_ceiling_usd":8,"default_thread_budget_usd":8`,
	} {
		if _, err := Parse([]byte(`{` + oneRepo + `,` + extra + `}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNormalize_ThreadBudget(t *testing.T) {
	c, _ := Parse([]byte(`{` + oneRepo + `}`))
	p, err := c.Normalize(Proposal{Repo: "o/r", Prompt: strings.Repeat("x", 30)})
	if err != nil {
		t.Fatal(err)
	}
	if p.ThreadBudgetUSD != 20 {
		t.Errorf("default thread budget = %v", p.ThreadBudgetUSD)
	}
	p, err = c.Normalize(Proposal{Repo: "o/r", Prompt: strings.Repeat("x", 30), ThreadBudgetUSD: 35})
	if err != nil || p.ThreadBudgetUSD != 35 {
		t.Errorf("thread budget 35: %v %v", p.ThreadBudgetUSD, err)
	}
	for _, bad := range []float64{-1, 51} {
		if _, err := c.Normalize(Proposal{Repo: "o/r", Prompt: strings.Repeat("x", 30), ThreadBudgetUSD: bad}); err == nil {
			t.Errorf("thread budget %v accepted", bad)
		}
	}
	// A thread smaller than its run's budget is raised to it: one run must fit.
	p, err = c.Normalize(Proposal{Repo: "o/r", Prompt: strings.Repeat("x", 30), BudgetUSD: 8, ThreadBudgetUSD: 3})
	if err != nil || p.ThreadBudgetUSD != 8 {
		t.Errorf("thread budget under the run's: %v %v", p.ThreadBudgetUSD, err)
	}
}

func TestValidPrompt(t *testing.T) {
	if got, err := ValidPrompt("  Add an Undo affordance, with a test.\n"); err != nil || got != "Add an Undo affordance, with a test." {
		t.Fatalf("ValidPrompt = %q, %v", got, err)
	}
	for name, p := range map[string]string{
		"short":    "Undo.",
		"long":     strings.Repeat("x", maxPrompt+1),
		"nul":      "Add an Undo affordance\x00 with a test.",
		"log line": "Add an Undo affordance, with a test.\n  ## Log  \n",
	} {
		if _, err := ValidPrompt(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestThreadBudget_DefaultsAndHoldsToTheCeiling(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "scheff-of-staff/scheff-reader", "check": ["make check"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ in, want float64 }{{0, 20}, {-1, 20}, {35, 35}, {80, 50}} {
		if got := c.ThreadBudget(x.in); got != x.want {
			t.Errorf("ThreadBudget(%v) = %v, want %v", x.in, got, x.want)
		}
	}
}
