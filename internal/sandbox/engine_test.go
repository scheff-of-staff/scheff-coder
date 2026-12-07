package sandbox

import (
	"sort"
	"strings"
	"testing"
)

func spec() RunSpec {
	return RunSpec{Slug: "reader-undo", Repo: "scheff-of-staff/scheff-reader", Base: "main", Branch: "coder/reader-undo",
		Title: "Reader: Undo on a collapsed card", Prompt: "Add an Undo affordance after a card is collapsed.",
		Check: []string{"make check", "go test ./..."}, Key: "sk-run-key", Model: "coding-best",
		MaxTurns: 120, TimeLimitMin: 60, BudgetUSD: 5}
}

func engine() Engine {
	return Engine{Binary: "claude", BaseURL: "http://litellm:4000", SmallModel: "coding-fast", Proxy: "http://scheff-coder-egress:3128",
		NoProxy: "litellm,scheff-coder,localhost,127.0.0.1", GitName: "scheff-coder[bot]", GitEmail: "scheff-coder[bot]@users.noreply.github.com",
		Path: "/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin"}
}

func TestRunSpec_Validate(t *testing.T) {
	if err := spec().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*RunSpec){
		"slug":        func(s *RunSpec) { s.Slug = "Bad Slug" },
		"repo":        func(s *RunSpec) { s.Repo = "../x" },
		"repo plain":  func(s *RunSpec) { s.Repo = "reader" },
		"base":        func(s *RunSpec) { s.Base = "a b" },
		"branch":      func(s *RunSpec) { s.Branch = "main" },
		"branch slug": func(s *RunSpec) { s.Branch = "coder/other" },
		"prompt":      func(s *RunSpec) { s.Prompt = "  " },
		"key":         func(s *RunSpec) { s.Key = "" },
		"model":       func(s *RunSpec) { s.Model = "" },
		"turns":       func(s *RunSpec) { s.MaxTurns = 0 },
		"time":        func(s *RunSpec) { s.TimeLimitMin = 0 },
		"check":       func(s *RunSpec) { s.Check = nil },
		"check blank": func(s *RunSpec) { s.Check = []string{" "} },
		"check nl":    func(s *RunSpec) { s.Check = []string{"make\ncheck"} },
	}
	for name, mut := range bad {
		s := spec()
		mut(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAllowedTools_FilesChecksAndGitOnly(t *testing.T) {
	got := AllowedTools([]string{"make check", " go test ./... ", ""})
	want := []string{"Edit", "Read",
		"Bash(make check)", "Bash(make check *)", "Bash(go test ./...)", "Bash(go test ./... *)"}
	for _, w := range want {
		if !contains(got, w) {
			t.Errorf("missing %q in %v", w, got)
		}
	}
	for _, g := range []string{"add", "commit", "status", "diff", "log", "show", "rm", "mv"} {
		if !contains(got, "Bash(git "+g+" *)") || !contains(got, "Bash(git "+g+")") {
			t.Errorf("git %s missing", g)
		}
	}
	joined := strings.Join(got, ",")
	for _, never := range []string{"Write", "WebFetch", "WebSearch", "Task", "git push", "git checkout", "git reset", "Bash)", "Bash(*)", "curl", "rm -rf"} {
		if strings.Contains(joined, never) {
			t.Errorf("%q must not be allowed: %s", never, joined)
		}
	}
}

func TestAllowedTools_MkdirForNewFolders(t *testing.T) {
	// The first real run spent six turns on refused mkdir calls; a folder
	// inside the clone is harmless in the sandbox.
	got := AllowedTools([]string{"make check"})
	for _, w := range []string{"Bash(mkdir)", "Bash(mkdir *)"} {
		if !contains(got, w) {
			t.Errorf("missing %q in %v", w, got)
		}
	}
}

func TestTmpDir_IsInsideTheHome(t *testing.T) {
	if got := TmpDir("/work/reader-undo/home"); got != "/work/reader-undo/home/tmp" {
		t.Fatalf("TmpDir = %s", got)
	}
}

func TestArgs_HeadlessBareStreamingWithTheAllowlist(t *testing.T) {
	args := Args(spec(), "/work/reader-undo/repo")
	for _, flag := range []string{"--bare", "--verbose", "--no-session-persistence"} {
		if !contains(args, flag) {
			t.Errorf("missing %s", flag)
		}
	}
	after := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if after("--output-format") != "stream-json" || after("--max-turns") != "120" || after("--model") != "coding-best" || after("--add-dir") != "/work/reader-undo/repo" {
		t.Fatalf("args %v", args)
	}
	if !strings.HasPrefix(after("--allowedTools"), "Edit,Read,Bash(make check)") {
		t.Fatalf("allowedTools %q", after("--allowedTools"))
	}
	if args[0] != "-p" || !strings.Contains(args[1], "Add an Undo affordance") || !strings.HasPrefix(args[1], "Task: Reader: Undo on a collapsed card") {
		t.Fatalf("prompt %q", args[1])
	}
	sys := after("--append-system-prompt")
	for _, want := range []string{"scheff-of-staff/scheff-reader", "coder/reader-undo", "main", "make check", "go test ./...", "data", "no remote", "$5", "60 minutes", "git commit", ".github/"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if strings.Contains(sys, "sk-run-key") || strings.Contains(strings.Join(args, " "), "sk-run-key") {
		t.Fatal("the key must never be in argv")
	}
	for _, flag := range []string{"--dangerously-skip-permissions", "--permission-mode", "--allow-all"} {
		if contains(args, flag) {
			t.Errorf("%s must not be passed", flag)
		}
	}
}

func TestEnv_IsExactlyWhatTheEngineNeeds(t *testing.T) {
	env := Env(engine(), spec(), "/work/reader-undo/home")
	got := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("bad entry %q", kv)
		}
		got[k] = v
	}
	want := map[string]string{
		"PATH": "/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin", "HOME": "/work/reader-undo/home", "LANG": "C.UTF-8", "TZ": "UTC",
		"ANTHROPIC_BASE_URL": "http://litellm:4000", "ANTHROPIC_API_KEY": "sk-run-key", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "coding-fast",
		"DISABLE_TELEMETRY": "1", "DISABLE_ERROR_REPORTING": "1", "DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"HTTPS_PROXY": "http://scheff-coder-egress:3128", "HTTP_PROXY": "http://scheff-coder-egress:3128",
		"https_proxy": "http://scheff-coder-egress:3128", "http_proxy": "http://scheff-coder-egress:3128",
		"NO_PROXY": "litellm,scheff-coder,localhost,127.0.0.1", "no_proxy": "litellm,scheff-coder,localhost,127.0.0.1",
		"GIT_AUTHOR_NAME": "scheff-coder[bot]", "GIT_AUTHOR_EMAIL": "scheff-coder[bot]@users.noreply.github.com",
		"GIT_COMMITTER_NAME": "scheff-coder[bot]", "GIT_COMMITTER_EMAIL": "scheff-coder[bot]@users.noreply.github.com",
		"GIT_TERMINAL_PROMPT": "0", "GIT_CONFIG_NOSYSTEM": "1", "GOFLAGS": "-mod=mod", "GOTOOLCHAIN": "local",
		"npm_config_update_notifier": "false", "npm_config_fund": "false", "npm_config_audit": "false",
		// The run's own temp folder, on the work volume: the sandbox's /tmp
		// is a tmpfs mounted noexec, and go test runs its binaries from here.
		"TMPDIR": "/work/reader-undo/home/tmp", "GOTMPDIR": "/work/reader-undo/home/tmp",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected %s in the engine's environment", k)
		}
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != strings.Join(sortedKeys(env), ",") {
		t.Fatal("Env must be sorted so a diff of two environments is readable")
	}
	// Without a proxy, no proxy variables at all.
	e := engine()
	e.Proxy = ""
	for _, kv := range Env(e, spec(), "/h") {
		if strings.Contains(strings.ToLower(kv), "proxy") {
			t.Fatalf("proxy variable without a proxy: %s", kv)
		}
	}
}

func sortedKeys(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		out = append(out, k)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
