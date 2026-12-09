package github

import (
	"context"
	"testing"
)

func TestComment_OnTheThreadsPullRequest(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 201, `{"id":1,"html_url":"https://github.com/o/r/pull/7#issuecomment-1"}`)
	app := &App{ID: "4242", InstallationID: "99", Key: key, BaseURL: srv.URL}
	if err := app.Comment(context.Background(), "ghs_secret", "scheff-of-staff/scheff-reader", 7, "Run 2: added two tests."); err != nil {
		t.Fatal(err)
	}
	c := (*calls)[0]
	if c.method != "POST" || c.path != "/repos/scheff-of-staff/scheff-reader/issues/7/comments" || c.auth != "Bearer ghs_secret" || c.body["body"] != "Run 2: added two tests." {
		t.Fatalf("call = %+v", c)
	}
	for name, call := range map[string]func() error{
		"bad repo":  func() error { return app.Comment(context.Background(), "ghs_secret", "../x", 7, "b") },
		"no number": func() error { return app.Comment(context.Background(), "ghs_secret", "o/r", 0, "b") },
		"no token":  func() error { return app.Comment(context.Background(), "", "o/r", 7, "b") },
		"no body":   func() error { return app.Comment(context.Background(), "ghs_secret", "o/r", 7, " ") },
	} {
		if call() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
