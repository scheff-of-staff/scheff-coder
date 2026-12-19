package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveOverallGuide(t *testing.T) {
	h := newHarness(t, nil)
	if rec, _ := h.do("POST", "/guides/overall", "", map[string]string{"text": "x"}); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec, out := h.do("POST", "/guides/overall", "dash-token", map[string]string{"text": "Tests first.\n", "previous_sha256": "none"})
	if rec.Code != 200 || out["sha256"] != hash("Tests first.\n") {
		t.Fatalf("save: %d %v", rec.Code, out)
	}
	b, err := os.ReadFile(filepath.Join(h.vault.Root, "06_Reference/coding/CLAUDE.md"))
	if err != nil || string(b) != "Tests first.\n" {
		t.Fatalf("file = %q %v", b, err)
	}
	if rec, _ := h.do("POST", "/guides/overall", "dash-token", map[string]string{"text": "Other", "previous_sha256": "none"}); rec.Code != 409 {
		t.Errorf("stale save: %d", rec.Code)
	}
	if rec, _ := h.do("POST", "/guides/overall", "dash-token", map[string]string{"text": strings.Repeat("x", 16<<10+1)}); rec.Code != 413 {
		t.Errorf("too large: %d", rec.Code)
	}
	if rec, _ := h.do("POST", "/guides/overall", "dash-token", `{"text":"x","extra":1}`); rec.Code != 400 {
		t.Errorf("unknown key: %d", rec.Code)
	}
}

func TestSaveAndRemovePromptFiles(t *testing.T) {
	h := newHarness(t, nil)
	rec, out := h.do("POST", "/local", "dash-token", map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "sketch.md", "text": "one screen\n", "previous_sha256": "none"})
	if rec.Code != 200 || out["sha256"] != hash("one screen\n") {
		t.Fatalf("save: %d %v", rec.Code, out)
	}
	p := filepath.Join(h.vault.Root, "06_Reference/coding/local/scheff-of-staff--scheff-reader/sketch.md")
	if b, err := os.ReadFile(p); err != nil || string(b) != "one screen\n" {
		t.Fatalf("file = %q %v", b, err)
	}
	for _, c := range []struct {
		body map[string]string
		code int
	}{
		{map[string]string{"repo": "someone/else", "name": "a.md", "text": "x"}, 404},
		{map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "../a.md", "text": "x"}, 400},
		{map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "sketch.md", "text": "x", "previous_sha256": "none"}, 409},
		{map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "big.md", "text": strings.Repeat("x", 32<<10)}, 413},
	} {
		if rec, _ := h.do("POST", "/local", "dash-token", c.body); rec.Code != c.code {
			t.Errorf("%v: %d, want %d", c.body["name"], rec.Code, c.code)
		}
	}
	if rec, _ := h.do("POST", "/local/delete", "dash-token", map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "sketch.md"}); rec.Code != 200 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	if rec, _ := h.do("POST", "/local/delete", "dash-token", map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "sketch.md"}); rec.Code != 404 {
		t.Errorf("second delete: %d", rec.Code)
	}
	if rec, _ := h.do("POST", "/local/delete", "", map[string]string{"repo": "scheff-of-staff/scheff-reader", "name": "sketch.md"}); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}
