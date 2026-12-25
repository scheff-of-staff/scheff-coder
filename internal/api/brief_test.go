package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// POST /projects takes a project brief of up to 64 KiB beside a 16 KiB
// guide. JSON may write a character in six bytes (Go's encoder writes
// "<" as \u003c), so the body limit has to hold both at their limits
// with every character escaped.
func TestProjects_TakesABriefAndAGuideAtTheirLimitsFullyEscaped(t *testing.T) {
	h := newHarness(t, nil)
	gh, _ := withProjects(t, h)
	brief, guide := strings.Repeat("<", 64<<10), strings.Repeat("<", 16<<10)
	body := projectBody()
	body["project_brief"], body["claude_md"] = brief, guide
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 6*(80<<10) {
		t.Fatalf("the body is %d bytes: the encoder didn't escape, so this proves nothing", len(raw))
	}
	rec, out := h.do("POST", "/projects", "dash-token", string(raw))
	if rec.Code != 201 || out["complete"] != true {
		t.Fatalf("%d %v", rec.Code, out)
	}
	repo := gh.Repos["garden-log"]
	if repo.Files["docs/brief.md"] != brief+"\n" || repo.Files["CLAUDE.md"] != guide+"\n" {
		t.Fatalf("docs/brief.md %d bytes, CLAUDE.md %d bytes", len(repo.Files["docs/brief.md"]), len(repo.Files["CLAUDE.md"]))
	}
}

func TestProjects_RefusesABriefOverItsLimitBeforeTouchingGitHub(t *testing.T) {
	h := newHarness(t, nil)
	gh, _ := withProjects(t, h)
	body := projectBody()
	body["project_brief"] = strings.Repeat("x", 64<<10+1)
	rec, out := h.do("POST", "/projects", "dash-token", body)
	if rec.Code != 400 || !strings.HasPrefix(out["error"].(string), "project_brief ") {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if calls, _ := gh.Snapshot(); len(calls) != 0 {
		t.Fatalf("GitHub was called: %v", calls)
	}
}
