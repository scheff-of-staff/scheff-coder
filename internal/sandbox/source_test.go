package sandbox

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bundleOf packs one branch of the fixture at host (file://<root>) the
// way the service does: a bundle holding refs/heads/<branch>.
func bundleOf(t *testing.T, host, branch string) string {
	t.Helper()
	root := strings.TrimPrefix(host, "file://")
	bare := filepath.Join(root, "scheff-of-staff", "scheff-reader.git")
	out := filepath.Join(t.TempDir(), "source.bundle")
	gitIn(t, bare, GitEnv(engine(), filepath.Join(root, "home")), "bundle", "create", "--quiet", out, "refs/heads/"+branch)
	return out
}

// putSource uploads a bundle of branch for slug's run.
func putSource(t *testing.T, m *Manager, host, slug, branch string) {
	t.Helper()
	f, err := os.Open(bundleOf(t, host, branch))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := m.PutSource(slug, f); err != nil {
		t.Fatal(err)
	}
}

// start uploads the base for s and starts it: the sandbox clones only
// what the service hands it.
func start(t *testing.T, m *Manager, host string, s RunSpec) (Status, error) {
	t.Helper()
	branch := s.Base
	if s.Continue {
		branch = s.Branch
	}
	putSource(t, m, host, s.Slug, branch)
	return m.Start(s)
}

func TestRun_ClonesTheUploadedSourceAndDropsIt(t *testing.T) {
	host, base := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	putSource(t, m, host, "reader-undo", "main")
	src := m.Work.SourcePath("reader-undo")
	st, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("source mode = %v, want 0600", st.Mode().Perm())
	}
	if filepath.Dir(src) == m.Work.Dir("reader-undo") {
		t.Error("the source sits in the run's folder, which the clone empties first")
	}
	if _, err := m.Start(localSpec()); err != nil {
		t.Fatal(err)
	}
	got := waitFor(t, m, "reader-undo", func(s Status) bool { return s.State == StateFinished })
	if got.StopReason != ReasonDone || got.BaseSHA != base {
		t.Fatalf("status = %+v", got)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("the source outlived the clone")
	}
}

func TestStart_RefusesARunWithoutASource(t *testing.T) {
	m := testManager(t, fakeEngine(t, happyBody))
	_, err := m.Start(localSpec())
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "source") {
		t.Fatalf("err = %v", err)
	}
	if m.Running() != 0 {
		t.Error("a slot was taken")
	}
}

func TestPutSource_Refusals(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, sleepBody))
	good, err := os.ReadFile(bundleOf(t, host, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PutSource("Bad Slug", bytes.NewReader(good)); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad slug: %v", err)
	}
	if _, err := m.PutSource("reader-undo", strings.NewReader("#!/bin/sh\necho not a bundle\n")); !errors.Is(err, ErrInvalid) {
		t.Errorf("not a bundle: %v", err)
	}
	if _, err := m.PutSource("reader-undo", strings.NewReader("")); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty: %v", err)
	}
	m.MaxSourceBytes = int64(len(good) - 1)
	if _, err := m.PutSource("reader-undo", bytes.NewReader(good)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if _, err := os.Stat(m.Work.SourcePath("reader-undo")); !os.IsNotExist(err) {
		t.Error("a refused upload left a file")
	}
	m.MaxSourceBytes = 0
	if n, err := m.PutSource("reader-undo", bytes.NewReader(good)); err != nil || n != int64(len(good)) {
		t.Fatalf("put = %d, %v", n, err)
	}
	if _, err := m.Start(localSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PutSource("reader-undo", bytes.NewReader(good)); !errors.Is(err, ErrExists) {
		t.Errorf("while the run exists: %v", err)
	}
	_ = m.Stop("reader-undo")
	waitFor(t, m, "reader-undo", func(s Status) bool { return s.State == StateFinished })
}

func TestDelete_ForgetsALeftoverSource(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	putSource(t, m, host, "reader-undo", "main")
	if err := m.Delete("reader-undo"); err != nil {
		t.Fatalf("delete with only a source: %v", err)
	}
	if _, err := os.Stat(m.Work.SourcePath("reader-undo")); !os.IsNotExist(err) {
		t.Error("the source is still there")
	}
	if err := m.Delete("reader-undo"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete of nothing: %v", err)
	}
}

func TestAPI_PutSource(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, sleepBody))
	srv := httptest.NewServer((&Server{Manager: m, Token: "sandbox-secret"}).Handler())
	defer srv.Close()
	good, err := os.ReadFile(bundleOf(t, host, "main"))
	if err != nil {
		t.Fatal(err)
	}
	put := func(slug string, body []byte, token string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/run/"+slug+"/source", bytes.NewReader(body))
		if token != "" {
			req.Header.Set(Header, token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := put("reader-undo", good, ""); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	if code := put("reader-undo", []byte("not a bundle"), "sandbox-secret"); code != http.StatusBadRequest {
		t.Errorf("not a bundle: %d", code)
	}
	m.MaxSourceBytes = 64
	if code := put("reader-undo", good, "sandbox-secret"); code != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d", code)
	}
	m.MaxSourceBytes = 0
	if code := put("reader-undo", good, "sandbox-secret"); code != http.StatusOK {
		t.Fatalf("good: %d", code)
	}
	if _, err := m.Start(localSpec()); err != nil {
		t.Fatal(err)
	}
	if code := put("reader-undo", good, "sandbox-secret"); code != http.StatusConflict {
		t.Errorf("while the run exists: %d", code)
	}
	_ = m.Stop("reader-undo")
	waitFor(t, m, "reader-undo", func(s Status) bool { return s.State == StateFinished })
}
