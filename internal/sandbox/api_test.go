package sandbox

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T, m *Manager) *httptest.Server {
	t.Helper()
	s := &Server{Manager: m, Token: "sandbox-secret", Version: "test", EngineVersion: "2.1.337 (fake)", Logger: m.Logger}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, srv *httptest.Server, method, path, token string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set(Header, token)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out
}

func waitHTTP(t *testing.T, srv *httptest.Server, slug string, want func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		code, body := call(t, srv, "GET", "/run/"+slug, "sandbox-secret", nil)
		if code != 200 {
			t.Fatalf("GET /run/%s: %d %s", slug, code, body)
		}
		var st Status
		if err := json.Unmarshal(body, &st); err != nil {
			t.Fatal(err)
		}
		if want(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
	return Status{}
}

func TestAPI_AuthAndHealth(t *testing.T) {
	m := testManager(t, "claude")
	srv := testServer(t, m)
	for _, c := range []struct{ method, path string }{{"POST", "/run"}, {"GET", "/run/x"}, {"POST", "/run/x/stop"}, {"GET", "/run/x/bundle"}, {"DELETE", "/run/x"}, {"PUT", "/run/x/source"}} {
		if code, _ := call(t, srv, c.method, c.path, "", nil); code != 401 {
			t.Errorf("%s %s without token: %d", c.method, c.path, code)
		}
		if code, _ := call(t, srv, c.method, c.path, "wrong", nil); code != 401 {
			t.Errorf("%s %s wrong token: %d", c.method, c.path, code)
		}
	}
	code, body := call(t, srv, "GET", "/healthz", "", nil)
	var h map[string]any
	if code != 200 || json.Unmarshal(body, &h) != nil || h["ok"] != true || h["version"] != "test" || h["running"] != float64(0) || h["max_runs"] != float64(1) || h["engine_version"] != "2.1.337 (fake)" {
		t.Fatalf("healthz: %d %s", code, body)
	}
	if code, _ := call(t, srv, "GET", "/nope", "", nil); code != 404 {
		t.Errorf("unknown route: %d", code)
	}
	if code, _ := call(t, srv, "GET", "/run/x", "sandbox-secret", nil); code != 404 {
		t.Errorf("unknown run: %d", code)
	}
}

func TestAPI_RunLifecycle(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	srv := testServer(t, m)
	putSource(t, m, host, "reader-undo", "main")
	code, body := call(t, srv, "POST", "/run", "sandbox-secret", localSpec())
	if code != 202 || !strings.Contains(string(body), `"state":"cloning"`) {
		t.Fatalf("POST /run: %d %s", code, body)
	}
	if strings.Contains(string(body), "sk-run-key") || strings.Contains(string(body), "Add an Undo") {
		t.Fatal("the answer carries the key or the prompt")
	}
	if code, body := call(t, srv, "POST", "/run", "sandbox-secret", localSpec()); code != 409 || !strings.Contains(string(body), "exists") {
		t.Errorf("duplicate: %d %s", code, body)
	}
	fin := waitHTTP(t, srv, "reader-undo", finished)
	if fin.StopReason != ReasonDone || fin.Bundle == nil || fin.Bundle.Commits != 1 || fin.FinalText == "" || fin.ChecksPassed == nil || !*fin.ChecksPassed {
		t.Fatalf("finished = %+v", fin)
	}
	code, got := call(t, srv, "GET", "/run/reader-undo/bundle", "sandbox-secret", nil)
	want, err := os.ReadFile(m.Work.BundlePath("reader-undo"))
	if err != nil || code != 200 || !bytes.Equal(got, want) || len(got) == 0 {
		t.Fatalf("bundle: %d %d bytes (want %d) %v", code, len(got), len(want), err)
	}
	if code, body := call(t, srv, "POST", "/run/reader-undo/stop", "sandbox-secret", nil); code != 409 {
		t.Errorf("stop after finish: %d %s", code, body)
	}
	if code, body := call(t, srv, "DELETE", "/run/reader-undo", "sandbox-secret", nil); code != 200 || !strings.Contains(string(body), "reader-undo") {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, _ := call(t, srv, "GET", "/run/reader-undo", "sandbox-secret", nil); code != 404 {
		t.Errorf("after delete: %d", code)
	}
	if code, _ := call(t, srv, "GET", "/run/reader-undo/bundle", "sandbox-secret", nil); code != 404 {
		t.Errorf("bundle after delete: %d", code)
	}
	if code, _ := call(t, srv, "DELETE", "/run/reader-undo", "sandbox-secret", nil); code != 404 {
		t.Errorf("delete twice: %d", code)
	}
}

func TestAPI_RejectsBadRuns(t *testing.T) {
	m := testManager(t, "claude")
	srv := testServer(t, m)
	noKey := localSpec()
	noKey.Key = ""
	cases := map[string]any{
		"not json":      "{",
		"unknown field": `{"slug":"x","extra":1}`,
		"trailing":      `{"slug":"x"} {}`,
		"empty":         "",
		"no key":        noKey,
		"huge":          strings.Repeat(" ", maxBody+1) + "{}",
	}
	for name, body := range cases {
		if code, _ := call(t, srv, "POST", "/run", "sandbox-secret", body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if m.Running() != 0 {
		t.Error("a refused run is counted")
	}
}

func TestAPI_FullStopAndBundleWhileActive(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, sleepBody))
	srv := testServer(t, m)
	putSource(t, m, host, "reader-undo", "main")
	if code, _ := call(t, srv, "POST", "/run", "sandbox-secret", localSpec()); code != 202 {
		t.Fatalf("start: %d", code)
	}
	waitHTTP(t, srv, "reader-undo", func(st Status) bool { return st.State == StateWorking })
	other := localSpec()
	other.Slug, other.Branch = "other", "coder/other"
	if code, body := call(t, srv, "POST", "/run", "sandbox-secret", other); code != 409 || !strings.Contains(string(body), "full") {
		t.Errorf("full: %d %s", code, body)
	}
	if code, _ := call(t, srv, "GET", "/run/reader-undo/bundle", "sandbox-secret", nil); code != 409 {
		t.Errorf("bundle while active: %d", code)
	}
	if code, _ := call(t, srv, "DELETE", "/run/reader-undo", "sandbox-secret", nil); code != 409 {
		t.Errorf("delete while active: %d", code)
	}
	code, body := call(t, srv, "GET", "/healthz", "", nil)
	if code != 200 || !strings.Contains(string(body), `"running":1`) {
		t.Errorf("healthz while running: %d %s", code, body)
	}
	if code, body := call(t, srv, "POST", "/run/reader-undo/stop", "sandbox-secret", nil); code != 200 {
		t.Fatalf("stop: %d %s", code, body)
	}
	fin := waitHTTP(t, srv, "reader-undo", finished)
	if fin.StopReason != ReasonStopped {
		t.Fatalf("finished = %+v", fin)
	}
	if code, _ := call(t, srv, "GET", "/run/reader-undo/bundle", "sandbox-secret", nil); code != 404 {
		t.Errorf("bundle without commits: %d", code)
	}
}
