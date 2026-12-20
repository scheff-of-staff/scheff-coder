package sandbox

import (
	"strings"
	"testing"
)

// The effort reaches the engine by environment, never as a flag: an
// engine too old for it ignores a variable but would refuse a flag. The
// model is a gateway alias the engine does not recognise, so it would
// send no effort unless told to.

func TestEnv_CarriesTheEffortOnlyWhenOneIsSet(t *testing.T) {
	get := func(env []string, k string) (string, bool) {
		for _, kv := range env {
			if key, v, _ := strings.Cut(kv, "="); key == k {
				return v, true
			}
		}
		return "", false
	}
	s := spec()
	for _, k := range []string{"CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_ALWAYS_ENABLE_EFFORT"} {
		if _, ok := get(Env(engine(), s, "/h"), k); ok {
			t.Errorf("%s set without an effort", k)
		}
	}
	s.Effort = "high"
	env := Env(engine(), s, "/h")
	if v, _ := get(env, "CLAUDE_CODE_EFFORT_LEVEL"); v != "high" {
		t.Errorf("CLAUDE_CODE_EFFORT_LEVEL = %q", v)
	}
	if v, _ := get(env, "CLAUDE_CODE_ALWAYS_ENABLE_EFFORT"); v != "1" {
		t.Errorf("CLAUDE_CODE_ALWAYS_ENABLE_EFFORT = %q", v)
	}
	for _, a := range Args(s, "/w") {
		if strings.Contains(a, "effort") {
			t.Errorf("the effort is on the command line: %q", a)
		}
	}
}

func TestRunSpec_ValidatesTheModelAndEffort(t *testing.T) {
	for _, e := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		s := spec()
		s.Effort = e
		if err := s.Validate(); err != nil {
			t.Errorf("effort %q: %v", e, err)
		}
	}
	for name, mut := range map[string]func(*RunSpec){
		"unknown effort":  func(s *RunSpec) { s.Effort = "huge" },
		"flag-like model": func(s *RunSpec) { s.Model = "--bare" },
		"spaced model":    func(s *RunSpec) { s.Model = "coding best" },
	} {
		s := spec()
		mut(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
