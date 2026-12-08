package config

import (
	"reflect"
	"testing"
)

func TestParse_KeepsTheAllowList(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make check"], "allow": ["go test", "go build"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := c.Repo("o/r")
	if !reflect.DeepEqual(r.Allow, []string{"go test", "go build"}) {
		t.Fatalf("allow = %v", r.Allow)
	}
	// Optional: a repository without one runs its checks and nothing more.
	c, err = Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Repo("scheff-of-staff/scheff-reader"); len(r.Allow) != 0 {
		t.Fatalf("allow = %v without one in the settings", r.Allow)
	}
}

func TestParse_RejectsABadAllowEntry(t *testing.T) {
	for name, entry := range map[string]string{
		"blank":       `" "`,
		"empty":       `""`,
		"two lines":   `"go test\nrm -rf ."`,
		"a wildcard":  `"*"`,
		"a glob":      `"go *"`,
		"git":         `"git"`,
		"git push":    `"git push"`,
		"git, spaced": `"  git   reset"`,
		"too long":    `"` + longCommand + `"`,
	} {
		body := `{"repos": [{"name": "o/r", "check": ["make check"], "allow": [` + entry + `]}]}`
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidAllow(t *testing.T) {
	for _, ok := range []string{"go test", "go build", "go vet", "make test", "npm test", "pytest", "gofmt -l", "gitk"} {
		if err := ValidAllow(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	// git is the sandbox's to allow, verb by verb: an entry must not add a
	// verb that reaches a remote or rewrites history.
	for _, bad := range []string{"git", "git push", "git -C /x add", "\tgit reset"} {
		if err := ValidAllow(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

const longCommand = "go test ./internal/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestLoad_TheExampleSettingsAreValid(t *testing.T) {
	c, err := Load("../../coder.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := c.Repo("scheff-of-staff/scheff-reader"); !ok || len(r.Allow) == 0 {
		t.Fatal("the example shows an allow list")
	}
}
