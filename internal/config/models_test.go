package config

import (
	"reflect"
	"testing"
)

// A task may run on any model on the settings' list (gateway aliases)
// and at any effort the engine knows; "" is the engine's own default
// and sends nothing.

func TestParse_ModelsDefaultToTheOneModel(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Models, []string{"coding-best"}) || c.Effort != "" {
		t.Fatalf("models %v, effort %q", c.Models, c.Effort)
	}
	if !c.ValidModel("coding-best") || c.ValidModel("coding-fast") || c.ValidModel("") {
		t.Fatal("ValidModel is not the list")
	}
}

func TestParse_ModelsAndEffortFromTheFile(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "model": "coding-best",
	  "models": ["coding-best", "coding-fast", "coding-deep"], "effort": "high"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Models, []string{"coding-best", "coding-fast", "coding-deep"}) || c.Effort != "high" {
		t.Fatalf("models %v, effort %q", c.Models, c.Effort)
	}
	if !c.ValidModel("coding-deep") || c.ValidModel("coding-other") {
		t.Fatal("ValidModel is not the list")
	}
	// The default model joins the list when the file leaves it out.
	c, err = Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "model": "coding-best", "models": ["coding-fast"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Models, []string{"coding-best", "coding-fast"}) {
		t.Fatalf("models %v", c.Models)
	}
}

func TestParse_RejectsBadModelsAndEffort(t *testing.T) {
	for name, body := range map[string]string{
		"flag-like model":   `{"repos": [{"name": "o/r", "check": ["make"]}], "models": ["-p"]}`,
		"spaced model":      `{"repos": [{"name": "o/r", "check": ["make"]}], "models": ["coding best"]}`,
		"empty model":       `{"repos": [{"name": "o/r", "check": ["make"]}], "models": [""]}`,
		"duplicate model":   `{"repos": [{"name": "o/r", "check": ["make"]}], "models": ["coding-fast", "coding-fast"]}`,
		"flag-like default": `{"repos": [{"name": "o/r", "check": ["make"]}], "model": "--bare"}`,
		"unknown effort":    `{"repos": [{"name": "o/r", "check": ["make"]}], "effort": "huge"}`,
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEfforts_TheEnginesLevelsAndItsDefault(t *testing.T) {
	if !reflect.DeepEqual(Efforts, []string{"", "low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("Efforts = %v", Efforts)
	}
	for _, e := range Efforts {
		if !ValidEffort(e) {
			t.Errorf("%q refused", e)
		}
	}
	for _, e := range []string{"auto", "unset", "ultracode", "HIGH", " high"} {
		if ValidEffort(e) {
			t.Errorf("%q accepted", e)
		}
	}
}
