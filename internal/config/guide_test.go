package config

import "testing"

func TestRepo_SendsGuide(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "o/a", "check": ["make check"]}, {"name": "o/b", "check": ["make check"], "guide": false}, {"name": "o/c", "check": ["make check"], "guide": true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"o/a": true, "o/b": false, "o/c": true} {
		r, _ := c.Repo(name)
		if r.SendsGuide() != want {
			t.Errorf("%s: SendsGuide = %v", name, !want)
		}
	}
}

func TestLocalDenyIsFixed(t *testing.T) {
	if LocalDeny != ".local/**" {
		t.Fatalf("LocalDeny = %q", LocalDeny)
	}
	if _, ok := DenyMatch([]string{LocalDeny}, ".local/sketch.md"); !ok {
		t.Error(".local/sketch.md not denied")
	}
	if _, ok := DenyMatch([]string{LocalDeny}, "docs/local.md"); ok {
		t.Error("docs/local.md denied")
	}
}
