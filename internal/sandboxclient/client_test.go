package sandboxclient

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

func server(t *testing.T, body string) (*httptest.Server, *sandbox.Manager, *sandboxtest.Fixture) {
	t.Helper()
	f := sandboxtest.NewFixture(t)
	m := sandboxtest.NewManager(t, f, sandboxtest.FakeEngine(t, body))
	s := &sandbox.Server{Manager: m, Token: "sandbox-secret", Version: "test", EngineVersion: "fake", Logger: m.Logger}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, m, f
}

func TestClient_Lifecycle(t *testing.T) {
	srv, m, f := server(t, sandboxtest.HappyBody)
	c := &Client{BaseURL: srv.URL, Token: "sandbox-secret"}
	ctx := context.Background()
	h, err := c.Health(ctx)
	if err != nil || h.EngineVersion != "fake" || h.MaxRuns != 1 || h.Running != 0 {
		t.Fatalf("health = %+v %v", h, err)
	}
	if err := c.PutSource(ctx, "reader-undo", f.Source(t, "main")); err != nil {
		t.Fatal(err)
	}
	st, err := c.Start(ctx, sandboxtest.Spec("reader-undo", "sk-run"))
	if err != nil || st.State != sandbox.StateCloning || st.Slug != "reader-undo" {
		t.Fatalf("start = %+v %v", st, err)
	}
	if _, err := c.Start(ctx, sandboxtest.Spec("reader-undo", "sk-run")); !errors.Is(err, ErrExists) {
		t.Errorf("second start = %v", err)
	}
	if err := c.PutSource(ctx, "reader-undo", f.Source(t, "main")); !errors.Is(err, ErrExists) {
		t.Errorf("source while the run exists = %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for st.State != sandbox.StateFinished && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		if st, err = c.Status(ctx, "reader-undo"); err != nil {
			t.Fatal(err)
		}
	}
	if st.State != sandbox.StateFinished || st.StopReason != sandbox.ReasonDone || st.Bundle == nil || st.Bundle.Commits != 1 || st.FinalText == "" {
		t.Fatalf("finished = %+v", st)
	}
	dst := filepath.Join(t.TempDir(), "out.bundle")
	if err := c.Bundle(ctx, "reader-undo", dst); err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(m.Work.BundlePath("reader-undo"))
	got, _ := os.ReadFile(dst)
	if len(got) == 0 || string(got) != string(want) {
		t.Fatalf("bundle: %d bytes, want %d", len(got), len(want))
	}
	if err := c.Stop(ctx, "reader-undo"); !errors.Is(err, ErrState) {
		t.Errorf("stop after finish = %v", err)
	}
	if err := c.Delete(ctx, "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(ctx, "reader-undo"); !errors.Is(err, ErrNotFound) {
		t.Errorf("status after delete = %v", err)
	}
	if err := c.Bundle(ctx, "reader-undo", dst); !errors.Is(err, ErrNotFound) {
		t.Errorf("bundle after delete = %v", err)
	}
	if err := c.Delete(ctx, "reader-undo"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete twice = %v", err)
	}
}

func TestClient_StopFullAndNoBundle(t *testing.T) {
	srv, _, f := server(t, sandboxtest.SleepBody)
	c := &Client{BaseURL: srv.URL, Token: "sandbox-secret"}
	ctx := context.Background()
	if err := c.PutSource(ctx, "reader-undo", f.Source(t, "main")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Start(ctx, sandboxtest.Spec("reader-undo", "sk-run")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Start(ctx, sandboxtest.Spec("other", "sk-run")); !errors.Is(err, ErrFull) {
		t.Errorf("start while full = %v", err)
	}
	if err := c.Bundle(ctx, "reader-undo", filepath.Join(t.TempDir(), "x")); !errors.Is(err, ErrState) {
		t.Errorf("bundle while active = %v", err)
	}
	if err := c.Delete(ctx, "reader-undo"); !errors.Is(err, ErrState) {
		t.Errorf("delete while active = %v", err)
	}
	if err := c.Stop(ctx, "reader-undo"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	st, _ := c.Status(ctx, "reader-undo")
	for st.State != sandbox.StateFinished && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		st, _ = c.Status(ctx, "reader-undo")
	}
	if st.StopReason != sandbox.ReasonStopped {
		t.Fatalf("finished = %+v", st)
	}
	if err := c.Bundle(ctx, "reader-undo", filepath.Join(t.TempDir(), "x")); !errors.Is(err, ErrNoBundle) {
		t.Errorf("bundle without commits = %v", err)
	}
}

func TestClient_AuthAndBadSpec(t *testing.T) {
	srv, _, _ := server(t, sandboxtest.HappyBody)
	ctx := context.Background()
	wrong := &Client{BaseURL: srv.URL, Token: "nope"}
	if _, err := wrong.Status(ctx, "x"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("wrong token = %v", err)
	}
	c := &Client{BaseURL: srv.URL, Token: "sandbox-secret"}
	bad := sandboxtest.Spec("x", "")
	if _, err := c.Start(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad spec = %v", err)
	}
	down := &Client{BaseURL: "http://127.0.0.1:1", Token: "x"}
	if _, err := down.Health(ctx); err == nil {
		t.Error("an unreachable sandbox was healthy")
	}
}

func TestClient_PutSourceRefusals(t *testing.T) {
	srv, m, f := server(t, sandboxtest.HappyBody)
	c := &Client{BaseURL: srv.URL, Token: "sandbox-secret"}
	ctx := context.Background()
	if err := c.PutSource(ctx, "reader-undo", filepath.Join(t.TempDir(), "none.bundle")); err == nil {
		t.Error("a missing file was uploaded")
	}
	junk := filepath.Join(t.TempDir(), "junk")
	if err := os.WriteFile(junk, []byte("not a bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.PutSource(ctx, "reader-undo", junk); !errors.Is(err, ErrInvalid) {
		t.Errorf("not a bundle = %v", err)
	}
	m.MaxSourceBytes = 64
	if err := c.PutSource(ctx, "reader-undo", f.Source(t, "main")); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large = %v", err)
	}
	wrong := &Client{BaseURL: srv.URL, Token: "nope"}
	if err := wrong.PutSource(ctx, "reader-undo", f.Source(t, "main")); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("wrong token = %v", err)
	}
}
