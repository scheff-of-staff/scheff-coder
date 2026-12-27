package sandbox

import (
	"strings"
	"testing"
)

// The run's usage labels reach the engine as custom headers on every call
// it makes to the gateway (ANTHROPIC_CUSTOM_HEADERS), never on its
// command line, and only when the service set them.

func TestEnv_CarriesTheUsageLabelsAsEngineHeadersOnlyWhenSet(t *testing.T) {
	get := func(env []string, k string) (string, bool) {
		for _, kv := range env {
			if key, v, _ := strings.Cut(kv, "="); key == k {
				return v, true
			}
		}
		return "", false
	}
	s := spec()
	if v, ok := get(Env(engine(), s, "/h"), "ANTHROPIC_CUSTOM_HEADERS"); ok {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS set without labels: %q", v)
	}
	s.Tags = []string{"service:coder", "kind:coding", "project:reader-undo", "stage:engine", "effort:high"}
	s.Session = "coding/reader-undo/20261226T100000Z"
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	v, _ := get(Env(engine(), s, "/h"), "ANTHROPIC_CUSTOM_HEADERS")
	want := "x-litellm-tags: service:coder,kind:coding,project:reader-undo,stage:engine,effort:high\nx-litellm-session-id: coding/reader-undo/20261226T100000Z"
	if v != want {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, want %q", v, want)
	}
	for _, a := range Args(s, "/w") {
		if strings.Contains(a, "litellm") || strings.Contains(a, "20261226T100000Z") {
			t.Errorf("a label is on the command line: %q", a)
		}
	}
	s.Tags = nil
	v, _ = get(Env(engine(), s, "/h"), "ANTHROPIC_CUSTOM_HEADERS")
	if v != "x-litellm-session-id: coding/reader-undo/20261226T100000Z" {
		t.Errorf("session only = %q", v)
	}
}

func TestRunSpec_RefusesLabelsAHeaderCannotCarry(t *testing.T) {
	for _, bad := range []string{"project:reader undo", "kind:a,b", "kind:a\nb", "Kind:coding", "coding"} {
		s := spec()
		s.Tags = []string{bad}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "tags") {
			t.Errorf("tag %q: err = %v, want a tags error", bad, err)
		}
	}
	for _, bad := range []string{"a b", "a\nb", "a:b", strings.Repeat("a", 129)} {
		s := spec()
		s.Session = bad
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "session") {
			t.Errorf("session %q: err = %v, want a session error", bad, err)
		}
	}
	s := spec()
	for i := 0; i < 17; i++ {
		s.Tags = append(s.Tags, "k"+string(rune('a'+i))+":v")
	}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "tags") {
		t.Errorf("17 tags: err = %v, want a tags error", err)
	}
}
