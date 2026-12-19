package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (h *harness) vaultFile(t *testing.T, rel, body string) {
	t.Helper()
	p := filepath.Join(h.vault.Root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestContext_WhatTheNextRunGets(t *testing.T) {
	h := newHarness(t, nil)
	h.vaultFile(t, "06_Reference/coding/CLAUDE.md", "OVERALL\n")
	h.vaultFile(t, "06_Reference/coding/local/scheff-of-staff--scheff-reader/sketch.md", "SKETCH\n")
	var asked []string
	h.svc.ProjectGuide = func(_ context.Context, repo, base string) (string, bool, error) {
		asked = append(asked, repo+"@"+base)
		return "# Reader\nPROJECT\n", true, nil
	}
	h.reregister()

	if rec, _ := h.do("GET", "/context?repo=scheff-of-staff/scheff-reader", "", nil); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec, out := h.do("GET", "/context?repo=scheff-of-staff/scheff-reader", "dash-token", nil)
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	if strings.Join(asked, ",") != "scheff-of-staff/scheff-reader@main" {
		t.Errorf("asked GitHub for %v", asked)
	}
	overall := out["overall"].(map[string]any)
	if overall["present"] != true || overall["bytes"] != float64(8) || overall["sha256"] != hash("OVERALL\n") {
		t.Errorf("overall = %v", overall)
	}
	project := out["project"].(map[string]any)
	if project["sent"] != true || project["present"] != true || project["base"] != "main" || project["text"] != "# Reader\nPROJECT\n" ||
		project["sha256"] != hash("# Reader\nPROJECT\n") {
		t.Errorf("project = %v", project)
	}
	local := out["local"].([]any)
	if len(local) != 1 || local[0].(map[string]any)["name"] != "sketch.md" || local[0].(map[string]any)["sha256"] != hash("SKETCH\n") {
		t.Errorf("local = %v", local)
	}
	// The vault's texts are the dashboard's own: not sent back.
	if strings.Contains(rec.Body.String(), "OVERALL") || strings.Contains(rec.Body.String(), "SKETCH") {
		t.Error("the response carries a vault text")
	}
	caps := out["caps"].(map[string]any)
	if caps["guide_bytes"] != float64(16<<10) || caps["local_files"] != float64(20) || caps["local_bytes"] != float64(32<<10) {
		t.Errorf("caps = %v", caps)
	}
	if out["local_folder"] != "06_Reference/coding/local/scheff-of-staff--scheff-reader" {
		t.Errorf("local_folder = %v", out["local_folder"])
	}
}

func TestContext_Refusals(t *testing.T) {
	h := newHarness(t, nil)
	if rec, _ := h.do("GET", "/context", "dash-token", nil); rec.Code != 400 {
		t.Errorf("no repo: %d", rec.Code)
	}
	if rec, _ := h.do("GET", "/context?repo=someone/else", "dash-token", nil); rec.Code != 404 {
		t.Errorf("not on the allowlist: %d", rec.Code)
	}
}

func TestContext_ProblemsAreReportedNotFatal(t *testing.T) {
	h := newHarness(t, nil)
	h.vaultFile(t, "06_Reference/coding/CLAUDE.md", strings.Repeat("x", 16<<10+1))
	h.vaultFile(t, "06_Reference/coding/local/scheff-of-staff--scheff-reader/big.md", strings.Repeat("y", 32<<10+1))
	h.svc.ProjectGuide = func(context.Context, string, string) (string, bool, error) {
		return "", false, errors.New("github read token: 401")
	}
	h.reregister()
	rec, out := h.do("GET", "/context?repo=scheff-of-staff/scheff-reader", "dash-token", nil)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	if e, _ := out["overall"].(map[string]any)["error"].(string); !strings.Contains(e, "16 KB") {
		t.Errorf("overall = %v", out["overall"])
	}
	if e, _ := out["project"].(map[string]any)["error"].(string); !strings.Contains(e, "401") {
		t.Errorf("project = %v", out["project"])
	}
	if e, _ := out["local_error"].(string); !strings.Contains(e, "32 KB") {
		t.Errorf("local_error = %v", out["local_error"])
	}
}

func TestContext_GuideOffAndRunsOff(t *testing.T) {
	h := newHarness(t, nil)
	off := false
	h.svc.Config.Repos[0].Guide = &off
	called := false
	h.svc.ProjectGuide = func(context.Context, string, string) (string, bool, error) { called = true; return "x", true, nil }
	h.reregister()
	_, out := h.do("GET", "/context?repo=scheff-of-staff/scheff-reader", "dash-token", nil)
	if p := out["project"].(map[string]any); p["sent"] != false || called {
		t.Errorf("guide: false still read it: %v (called %v)", p, called)
	}
	// Runs off: no GitHub, so the project's guide can't be read.
	h.svc.ProjectGuide = nil
	h.reregister()
	_, out = h.do("GET", "/context?repo=scheff-of-staff/scheff-of-staff", "dash-token", nil)
	if p := out["project"].(map[string]any); p["sent"] != true || !strings.Contains(p["error"].(string), "runs are off") {
		t.Errorf("runs off: %v", p)
	}
}
