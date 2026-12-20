package config

import (
	"strings"
	"testing"
)

// The engine's small model (its own housekeeping calls) runs on the same
// key as the task, so the settings name it; it has to be the alias the
// sandbox gives the engine (SANDBOX_SMALL_MODEL).

func TestParse_SmallModelDefaultsToCodingFast(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.SmallModel != "coding-fast" {
		t.Fatalf("small model %q", c.SmallModel)
	}
	c, err = Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "small_model": "coding-tiny"}`))
	if err != nil || c.SmallModel != "coding-tiny" {
		t.Fatalf("small model %v %v", c, err)
	}
	// Not a model a task may choose: the list is unchanged.
	if c.ValidModel("coding-tiny") {
		t.Fatal("the small model joined the task's list")
	}
}

func TestParse_SmallModelMustBeAnAlias(t *testing.T) {
	for _, m := range []string{"-p", "coding fast", "a;b"} {
		_, err := Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "small_model": "` + m + `"}`))
		if err == nil || !strings.Contains(err.Error(), "small_model") {
			t.Errorf("%q: %v", m, err)
		}
	}
}
