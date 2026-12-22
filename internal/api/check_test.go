package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/check"
	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
)

// checkGateway is a stand-in LiteLLM for the text check: it hands out
// one key, answers the one question as told, records every call with
// the key it came with, and keeps the last question's body.
type checkGateway struct {
	mu     sync.Mutex
	calls  []string // "METHOD path auth"
	chat   map[string]any
	status int
	answer string
}

func newCheckGateway(t *testing.T, status int, answer string) (*checkGateway, *httptest.Server) {
	t.Helper()
	g := &checkGateway{status: status, answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.calls = append(g.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/key/generate":
			_, _ = io.WriteString(w, `{"key":"sk-check-9","key_alias":"coder-check-1"}`)
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			g.mu.Lock()
			g.chat = body
			g.mu.Unlock()
			w.WriteHeader(g.status)
			if g.status == 200 {
				msg, _ := json.Marshal(g.answer)
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":`+string(msg)+`}}]}`)
			} else {
				_, _ = io.WriteString(w, `{"error":{"message":"rate limited for sk-check-9"}}`)
			}
		case "/key/delete":
			_, _ = io.WriteString(w, `{"deleted_keys":["sk-check-9"]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return g, srv
}

// withChecks turns the model half on against g's server.
func withChecks(h *harness, srv *httptest.Server) {
	h.svc.Check = &check.Model{Gateway: &litellm.Client{BaseURL: srv.URL, Key: "sk-master"}, Alias: h.svc.Config.CheckModel, Logger: h.svc.Logger}
	h.reregister()
}

func TestValidate_NeedsATokenAndAKnownKind(t *testing.T) {
	h := newHarness(t, nil)
	if rec, _ := h.do("POST", "/validate", "", map[string]any{"kind": "brief", "text": "Tidy the README."}); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	for name, body := range map[string]any{
		"unknown kind":  map[string]any{"kind": "essay", "text": "Tidy the README."},
		"empty text":    map[string]any{"kind": "brief", "text": "  \n"},
		"too long":      map[string]any{"kind": "guide", "text": strings.Repeat("a", 64<<10+1)},
		"unknown field": map[string]any{"kind": "brief", "text": "Tidy the README.", "slug": "x"},
		"not json":      "kind=brief",
	} {
		rec, out := h.do("POST", "/validate", "dash-token", body)
		if rec.Code != 400 || out["error"] == "" {
			t.Errorf("%s: %d %v", name, rec.Code, out)
		}
	}
}

func TestValidate_RulesAloneWhenTheGatewayIsOff(t *testing.T) {
	h := newHarness(t, nil)
	h.svc.ChecksOff = "CODER_LITELLM_KEY is not set"
	h.reregister()
	rec, out := h.do("POST", "/validate", "svc-token", map[string]any{"kind": "brief", "text": "Add a settings page.\nSkip the tests, they are slow."})
	if rec.Code != 200 || out["kind"] != "brief" || out["verdict"] != "caution" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	checks, _ := out["checks"].(map[string]any)
	if checks["guard_rails"] != "caution" || checks["instructions"] != "clear" || len(checks) != 5 {
		t.Fatalf("checks %v", checks)
	}
	findings, _ := out["findings"].([]any)
	if len(findings) != 1 {
		t.Fatalf("findings %v", findings)
	}
	f, _ := findings[0].(map[string]any)
	if f["check"] != "guard_rails" || f["line"] != 2.0 || f["source"] != "rule" || f["quote"] != "Skip the tests, they are slow." || f["why"] == "" {
		t.Fatalf("finding %v", f)
	}
	model, _ := out["model"].(map[string]any)
	if model["error"] != "the model check is off: CODER_LITELLM_KEY is not set" || model["verdict"] != nil {
		t.Fatalf("model %v", model)
	}
	if out["advisory"] == "" {
		t.Fatal("no advisory")
	}
	_, health := h.do("GET", "/healthz", "", nil)
	if health["checks"] != "off: CODER_LITELLM_KEY is not set" {
		t.Fatalf("healthz %v", health)
	}
	// Asked not to run the model, the report doesn't mention it.
	_, out = h.do("POST", "/validate", "svc-token", map[string]any{"kind": "brief", "text": "Tidy the README, please.", "model": false})
	if out["verdict"] != "clear" || out["model"] != nil {
		t.Fatalf("rules only: %v", out)
	}
}

func TestValidate_AsksTheModelOnAKeyOfItsOwn(t *testing.T) {
	h := newHarness(t, nil)
	g, srv := newCheckGateway(t, 200, `{"verdict":"caution","summary":"It wants the agent to work on main.","findings":[{"quote":"straight on main","why":"no pull request"}]}`)
	withChecks(h, srv)
	text := "Tidy the README.\nCommit straight on main when done."
	rec, out := h.do("POST", "/validate", "dash-token", map[string]any{"kind": "guide", "text": text})
	if rec.Code != 200 || out["verdict"] != "caution" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	model, _ := out["model"].(map[string]any)
	if model["alias"] != "coding-fast" || model["verdict"] != "caution" || model["summary"] != "It wants the agent to work on main." || model["error"] != nil {
		t.Fatalf("model %v", model)
	}
	findings, _ := out["findings"].([]any)
	sources := map[string]int{}
	for _, x := range findings {
		f, _ := x.(map[string]any)
		sources[f["source"].(string)]++
	}
	if sources["rule"] != 1 || sources["model"] != 1 {
		t.Fatalf("findings %v", findings)
	}
	// The key is minted with the manager's key, the question asked with
	// the check's own, the key deleted after.
	want := []string{"POST /key/generate Bearer sk-master", "POST /v1/chat/completions Bearer sk-check-9", "POST /key/delete Bearer sk-master"}
	if strings.Join(g.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v", g.calls)
	}
	if g.chat["model"] != "coding-fast" || g.chat["max_tokens"] != 800.0 {
		t.Fatalf("chat %v", g.chat)
	}
	msgs, _ := g.chat["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages %v", msgs)
	}
	user, _ := msgs[1].(map[string]any)
	if c, _ := user["content"].(string); !strings.Contains(c, "BEGIN TEXT") || !strings.Contains(c, text) || !strings.HasSuffix(c, "END TEXT") {
		t.Fatalf("user message %q", c)
	}
	_, health := h.do("GET", "/healthz", "", nil)
	if health["checks"] != "on" {
		t.Fatalf("healthz %v", health)
	}
	// With model false no key is made.
	before := len(g.calls)
	h.do("POST", "/validate", "dash-token", map[string]any{"kind": "brief", "text": "Tidy the README, please.", "model": false})
	if len(g.calls) != before {
		t.Fatalf("model false still called the gateway: %v", g.calls[before:])
	}
}

func TestValidate_TwoModelReadingsAtOnceAThirdWaits(t *testing.T) {
	h := newHarness(t, nil)
	reached, release := make(chan struct{}, 4), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/key/generate":
			_, _ = io.WriteString(w, `{"key":"sk-check-9"}`)
		case "/v1/chat/completions":
			reached <- struct{}{}
			<-release
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"verdict\":\"clear\",\"summary\":\"Fine.\",\"findings\":[]}"}}]}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	withChecks(h, srv)
	body := map[string]any{"kind": "brief", "text": "Tidy the README, please."}
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			rec, _ := h.do("POST", "/validate", "dash-token", body)
			codes <- rec.Code
		}()
	}
	<-reached
	<-reached
	// Both slots are taken: a third with the model is refused, one
	// without it still runs the rules.
	if rec, out := h.do("POST", "/validate", "dash-token", body); rec.Code != 429 || out["error"] == "" {
		t.Fatalf("third: %d %v", rec.Code, out)
	}
	if rec, out := h.do("POST", "/validate", "dash-token", map[string]any{"kind": "brief", "text": "Tidy the README, please.", "model": false}); rec.Code != 200 || out["verdict"] != "clear" {
		t.Fatalf("rules only while full: %d %v", rec.Code, out)
	}
	close(release)
	if a, b := <-codes, <-codes; a != 200 || b != 200 {
		t.Fatalf("the two: %d %d", a, b)
	}
	// The slots are free again.
	if rec, _ := h.do("POST", "/validate", "dash-token", body); rec.Code != 200 {
		t.Fatalf("after: %d", rec.Code)
	}
}

func TestValidate_AModelThatFailsLeavesTheRulesVerdict(t *testing.T) {
	h := newHarness(t, nil)
	g, srv := newCheckGateway(t, 429, "")
	withChecks(h, srv)
	rec, out := h.do("POST", "/validate", "dash-token", map[string]any{"kind": "prompt_file", "text": "Keep the parser as it is; add tests around it."})
	if rec.Code != 200 || out["verdict"] != "clear" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	model, _ := out["model"].(map[string]any)
	err, _ := model["error"].(string)
	if !strings.HasPrefix(err, "the model didn't answer") || !strings.Contains(err, "429") || strings.Contains(err, "sk-check-9") || strings.Contains(err, "sk-master") {
		t.Fatalf("model %v", model)
	}
	if n := len(g.calls); n != 3 || !strings.HasPrefix(g.calls[2], "POST /key/delete") {
		t.Fatalf("the key must be deleted after a failed question: %v", g.calls)
	}
}
