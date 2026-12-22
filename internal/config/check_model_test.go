package config

import (
	"strings"
	"testing"
)

// The text check (POST /validate) asks one alias; it follows the small
// model unless the settings name another.

func TestParse_CheckModelFollowsTheSmallModel(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.CheckModel != "coding-fast" {
		t.Fatalf("check model %q", c.CheckModel)
	}
	c, err = Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "small_model": "coding-tiny"}`))
	if err != nil || c.CheckModel != "coding-tiny" {
		t.Fatalf("follows small_model: %v %v", c, err)
	}
	c, err = Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "check_model": "coding-reader"}`))
	if err != nil || c.CheckModel != "coding-reader" || c.SmallModel != "coding-fast" {
		t.Fatalf("its own: %v %v", c, err)
	}
	// Not a model a task may choose: the list is unchanged.
	if c.ValidModel("coding-reader") {
		t.Fatal("the check model joined the task's list")
	}
}

func TestParse_CheckModelMustBeAnAlias(t *testing.T) {
	for _, m := range []string{"-p", "coding fast", "a;b"} {
		_, err := Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "check_model": "` + m + `"}`))
		if err == nil || !strings.Contains(err.Error(), "check_model") {
			t.Errorf("%q: %v", m, err)
		}
	}
}
