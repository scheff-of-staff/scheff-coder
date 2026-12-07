package config

import "testing"

func TestDenyMatch_DefaultPatterns(t *testing.T) {
	hits := []string{
		".github/workflows/ci.yml", ".github/CODEOWNERS", "./.github/x",
		"server.pem", "certs/server.pem", "deep/x/y.key", "id_rsa.key",
		".env", ".env.local", "config/.env.production", "sub/.env",
	}
	for _, p := range hits {
		if _, ok := DenyMatch(DefaultDenyPaths, p); !ok {
			t.Errorf("%s should be denied", p)
		}
	}
	misses := []string{
		"docs/.github-notes.md", ".githubx/a", "github/workflows/ci.yml",
		"pem.txt", "keys/readme.md", "environment.md", "src/dotenv.go", "my.env.example.md", "README.md", "",
	}
	for _, p := range misses {
		if pat, ok := DenyMatch(DefaultDenyPaths, p); ok {
			t.Errorf("%s should pass; matched %s", p, pat)
		}
	}
	if pat, _ := DenyMatch(DefaultDenyPaths, "a.pem"); pat != "*.pem" {
		t.Errorf("matched pattern = %q", pat)
	}
}

func TestDenyMatch_PatternForms(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"secrets/**", "secrets/a", true},
		{"secrets/**", "secrets/a/b/c", true},
		{"secrets/**", "a/secrets/b", false}, // a pattern with a slash is anchored
		{"**/*.pem", "a/b.pem", true},
		{"**/*.pem", "b.pem", true},
		{"**/secrets/*", "secrets/x", true},
		{"**/secrets/*", "a/secrets/x", true},
		{"**/secrets/*", "a/secrets/x/y", false},
		{"docs/*.md", "docs/a.md", true},
		{"docs/*.md", "docs/sub/a.md", false},
		{"id_?sa", "id_rsa", true},
		{"id_?sa", "id_rsaa", false},
		{"a+b", "a+b", true}, // literal characters are literal
		{"a+b", "aab", false},
		{"", "anything", false},
		{"  ", "anything", false},
	}
	for _, c := range cases {
		if _, got := DenyMatch([]string{c.pattern}, c.path); got != c.want {
			t.Errorf("DenyMatch(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}
