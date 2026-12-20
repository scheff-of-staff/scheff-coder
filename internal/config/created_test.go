package config

import (
	"reflect"
	"strings"
	"testing"
)

// The allowlist has two sources: the settings (coder.json, rendered by
// the deploy) and the repositories the service created itself
// (repos.json). The settings win on a name in both, and a project the
// service made is usable without a deploy.

func TestRepo_FindsACreatedRepositoryBehindTheSettings(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "org/one", "check": ["make check"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	c.Created = func() []Repo {
		return []Repo{{Name: "org/two", Base: "main", Check: []string{"make check"}, Allow: []string{"go test"}},
			{Name: "org/one", Base: "dev", Check: []string{"other"}}}
	}
	if r, ok := c.Repo("org/two"); !ok || r.Base != "main" || r.Allow[0] != "go test" {
		t.Errorf("created repo: %v %v", r, ok)
	}
	if r, ok := c.Repo("org/one"); !ok || r.Base != "main" || r.Check[0] != "make check" {
		t.Errorf("settings must win: %v %v", r, ok)
	}
	if _, ok := c.Repo("org/none"); ok {
		t.Error("an unknown name was found")
	}
	all := c.AllRepos()
	names := make([]string, 0, len(all))
	for _, l := range all {
		names = append(names, l.Name+":"+l.Source)
	}
	if !reflect.DeepEqual(names, []string{"org/one:settings", "org/two:created"}) {
		t.Errorf("all = %v", names)
	}
	// A proposal on a created repository normalises like any other.
	p, err := c.Normalize(Proposal{Repo: "org/two", Prompt: "Add a greeting to the README file."})
	if err != nil || p.Base != "main" {
		t.Errorf("normalize: %v %v", p, err)
	}
}

func TestRepo_WithoutACreatedListTheSettingsAreAll(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.Created != nil {
		t.Fatal("the file set the created list")
	}
	if all := c.AllRepos(); len(all) != 1 || all[0].Source != "settings" {
		t.Errorf("all = %v", all)
	}
}

func TestParse_NewRepoOwner(t *testing.T) {
	c, err := Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "new_repo_owner": "my-org"}`))
	if err != nil || c.NewRepoOwner != "my-org" {
		t.Fatalf("%v %v", c, err)
	}
	c, err = Parse([]byte(minimal))
	if err != nil || c.NewRepoOwner != "" {
		t.Fatalf("default: %q %v", c.NewRepoOwner, err)
	}
	for _, bad := range []string{"-org", "org/", "my org", strings.Repeat("a", 40)} {
		if _, err := Parse([]byte(`{"repos": [{"name": "o/r", "check": ["make"]}], "new_repo_owner": "` + bad + `"}`)); err == nil || !strings.Contains(err.Error(), "new_repo_owner") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
