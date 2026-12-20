package api

import (
	"reflect"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// The dashboard shows a task's model and effort, offers the choices, and
// changes them before approval (POST /settings) or with a reply.

func withModels(t *testing.T, files map[string]string) *harness {
	t.Helper()
	h := newHarness(t, files)
	cfg, err := config.Parse([]byte(`{"repos": [{"name": "scheff-of-staff/scheff-reader", "check": ["make check"]},
		{"name": "scheff-of-staff/scheff-of-staff", "check": ["make test"]}], "max_runs": 2,
		"models": ["coding-best", "coding-fast"], "effort": "medium"}`))
	if err != nil {
		t.Fatal(err)
	}
	h.svc.Config = cfg
	h.reregister()
	return h
}

func TestTask_ShowsTheModelTheEffortAndTheChoices(t *testing.T) {
	h := withModels(t, map[string]string{"hub": strings.Replace(hubFixture, "model: coding-best", "model: coding-best\neffort: high", 1)})
	rec, out := h.do("GET", "/tasks/hub", "dash-token", nil)
	if rec.Code != 200 {
		t.Fatalf("task: %d", rec.Code)
	}
	task, _ := out["task"].(map[string]any)
	if task["model"] != "coding-best" || task["effort"] != "high" {
		t.Fatalf("task = %v", task)
	}
	choices, _ := out["choices"].(map[string]any)
	if !reflect.DeepEqual(choices["models"], []any{"coding-best", "coding-fast"}) ||
		!reflect.DeepEqual(choices["efforts"], []any{"", "low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("choices = %v", out["choices"])
	}
	// The list carries them too, for the dashboard's rows.
	_, out = h.do("GET", "/tasks", "dash-token", nil)
	tasks, _ := out["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["model"] != "coding-best" {
		t.Fatalf("tasks = %v", out["tasks"])
	}
}

func TestPropose_TakesTheSettingsDefaultEffort(t *testing.T) {
	h := withModels(t, nil)
	rec, out := h.do("POST", "/propose", "dash-token", map[string]any{"title": "Reader: Undo", "repo": "scheff-of-staff/scheff-reader",
		"prompt": "Add an Undo affordance after a card is collapsed."})
	if rec.Code != 201 {
		t.Fatalf("propose: %d %v", rec.Code, out)
	}
	if p, _ := h.vault.Load(out["slug"].(string)); p.Model != "coding-best" || p.Effort != "medium" {
		t.Fatalf("model %q effort %q", p.Model, p.Effort)
	}
}

func TestSettings_ChangesTheModelAndEffortBeforeApproval(t *testing.T) {
	h := withModels(t, map[string]string{"reader": readerFixture, "hub": hubFixture, "busy": workingFixture})
	rec, out := h.do("POST", "/settings", "dash-token", map[string]any{"slug": "reader", "model": "coding-fast", "effort": "low"})
	if rec.Code != 200 || out["model"] != "coding-fast" || out["effort"] != "low" {
		t.Fatalf("settings: %d %v", rec.Code, out)
	}
	if p, _ := h.vault.Load("reader"); p.Model != "coding-fast" || p.Effort != "low" || p.Status != vaultfs.StatusProposed {
		t.Fatalf("project: %q %q %s", p.Model, p.Effort, p.Status)
	}
	// One of the two alone keeps the other.
	if rec, _ := h.do("POST", "/settings", "dash-token", map[string]any{"slug": "reader", "effort": ""}); rec.Code != 200 {
		t.Fatalf("effort only: %d", rec.Code)
	}
	if p, _ := h.vault.Load("reader"); p.Model != "coding-fast" || p.Effort != "" {
		t.Fatalf("project: %q %q", p.Model, p.Effort)
	}
	// On the operator's turn too: the next run uses them.
	if rec, _ := h.do("POST", "/settings", "dash-token", map[string]any{"slug": "hub", "model": "coding-fast"}); rec.Code != 200 {
		t.Fatalf("on the operator's turn: %d", rec.Code)
	}
	for name, c := range map[string]struct {
		body any
		code int
	}{
		"while a run works": {map[string]any{"slug": "busy", "model": "coding-fast"}, 409},
		"off the list":      {map[string]any{"slug": "reader", "model": "coding-other"}, 400},
		"unknown effort":    {map[string]any{"slug": "reader", "effort": "huge"}, 400},
		"nothing to change": {map[string]any{"slug": "reader"}, 400},
		"missing":           {map[string]any{"slug": "nope", "model": "coding-fast"}, 404},
		"unknown field":     {map[string]any{"slug": "reader", "model": "coding-fast", "max_turns": 999}, 400},
	} {
		if rec, _ := h.do("POST", "/settings", "dash-token", c.body); rec.Code != c.code {
			t.Errorf("%s: %d (want %d)", name, rec.Code, c.code)
		}
	}
	if rec, _ := h.do("POST", "/settings", "", map[string]any{"slug": "reader", "model": "coding-fast"}); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}

func TestReply_CanChangeTheModelAndEffortForTheNextRun(t *testing.T) {
	h := withModels(t, map[string]string{"hub": hubFixture})
	rec, out := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "Go on, think harder.", "model": "coding-fast", "effort": "max"})
	if rec.Code != 200 {
		t.Fatalf("reply: %d %v", rec.Code, out)
	}
	if p, _ := h.vault.Load("hub"); p.Model != "coding-fast" || p.Effort != "max" || p.Status != vaultfs.StatusApproved {
		t.Fatalf("project: %q %q %s", p.Model, p.Effort, p.Status)
	}
	// A bad choice refuses the whole reply: nothing reaches the thread.
	h = withModels(t, map[string]string{"hub": hubFixture})
	if rec, _ := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "Go on.", "model": "coding-other"}); rec.Code != 400 {
		t.Fatalf("off the list: %d", rec.Code)
	}
	if _, err := h.vault.ReadCodingFile("hub", "thread.md"); err == nil {
		t.Error("the refused reply reached the thread")
	}
	if p, _ := h.vault.Load("hub"); p.Status != vaultfs.StatusReview || p.Model != "coding-best" {
		t.Errorf("the refused reply changed the task: %s %q", p.Status, p.Model)
	}
}
