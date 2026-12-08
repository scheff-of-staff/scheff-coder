package sandbox

import (
	"reflect"
	"strings"
	"testing"
)

func TestRunSpec_ValidateTakesAnAllowList(t *testing.T) {
	s := spec()
	s.Allow = []string{"go test", "go build"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]string{"blank": " ", "two lines": "go test\nrm -rf .", "wildcard": "*", "git": "git push"} {
		s := spec()
		s.Allow = []string{a}
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCommands_ChecksFirstThenTheAllowListWithoutRepeats(t *testing.T) {
	s := spec() // checks: make check, go test ./...
	s.Allow = []string{"go test", " make check ", "go build", ""}
	want := []string{"make check", "go test ./...", "go test", "go build"}
	if got := s.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Commands = %q, want %q", got, want)
	}
}

func TestArgs_TheAllowListReachesTheEngine(t *testing.T) {
	// The first run with tests to write spent 13 turns on refused focused
	// test runs (go test -run …, go build): only make check was allowed.
	s := spec()
	s.Allow = []string{"go test", "go build"}
	args := Args(s, "/work/reader-undo/repo")
	tools := ""
	for i, a := range args {
		if a == "--allowedTools" && i+1 < len(args) {
			tools = args[i+1]
		}
	}
	list := strings.Split(tools, ",")
	for _, w := range []string{"Bash(go test)", "Bash(go test *)", "Bash(go build)", "Bash(go build *)", "Bash(make check)", "Bash(mkdir *)", "Bash(git commit *)"} {
		if !contains(list, w) {
			t.Errorf("missing %q in %s", w, tools)
		}
	}
	if !strings.HasPrefix(tools, "Edit,Read,Bash(make check)") {
		t.Errorf("the checks come first: %s", tools)
	}
	for _, never := range []string{"Write", "WebFetch", "WebSearch", "Task", "git push", "git checkout", "git reset", "Bash)", "Bash(*)", "curl"} {
		if strings.Contains(tools, never) {
			t.Errorf("%q must not be allowed: %s", never, tools)
		}
	}
}

func TestSystemPrompt_SaysHowToWorkInsideTheAllowlist(t *testing.T) {
	// The same run spent five turns trying to create a file through the
	// shell (bare mode has no Write) and one on git -C.
	s := spec()
	s.Allow = []string{"go test"}
	sys := SystemPrompt(s)
	for _, want := range []string{"empty old_string", "no Write tool", "`make check`", "`go test ./...`", "`go test`", "`mkdir`",
		"`git add`", "`git commit`", "`git mv`", "repository's folder", "`git -C`", "pipes", "refused"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if strings.Contains(sys, "`git push`") || strings.Contains(sys, "`git reset`") {
		t.Error("the prompt offers a git verb the allowlist doesn't have")
	}
}
