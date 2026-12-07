package litellm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type recorded struct {
	method, path, auth string
	body               map[string]any
}

// gateway is a stand-in LiteLLM: it records every call and answers from
// a script keyed by path.
func gateway(t *testing.T, answers map[string]func(w http.ResponseWriter)) (*httptest.Server, *[]recorded) {
	t.Helper()
	var calls []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := recorded{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization")}
		if r.URL.RawQuery != "" {
			rec.path += "?" + r.URL.RawQuery
		}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &rec.body)
		}
		calls = append(calls, rec)
		if f, ok := answers[r.URL.Path]; ok {
			f(w)
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func answer(code int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func TestClient_GenerateSpendDelete(t *testing.T) {
	srv, calls := gateway(t, map[string]func(http.ResponseWriter){
		"/key/generate": answer(200, `{"key":"sk-run-abc","key_alias":"coder-reader-undo-1","expires":"2026-12-07T11:15:00Z"}`),
		"/key/info":     answer(200, `{"key":"sk-run-abc","info":{"spend":0.0195,"max_budget":5}}`),
		"/key/delete":   answer(200, `{"deleted_keys":["sk-run-abc"]}`),
	})
	c := &Client{BaseURL: srv.URL + "/", Key: "sk-master"}
	ctx := context.Background()
	k, err := c.Generate(ctx, KeySpec{Alias: "coder-reader-undo-1", BudgetUSD: 5, Duration: "75m", Models: []string{"coding-best"}, Metadata: map[string]string{"slug": "reader-undo"}})
	if err != nil || k.Key != "sk-run-abc" || k.Alias != "coder-reader-undo-1" {
		t.Fatalf("generate = %+v %v", k, err)
	}
	spend, known, err := c.Spend(ctx, k.Key)
	if err != nil || !known || spend != 0.0195 {
		t.Fatalf("spend = %v %v %v", spend, known, err)
	}
	if err := c.Delete(ctx, k.Key); err != nil {
		t.Fatal(err)
	}
	got := *calls
	if len(got) != 3 {
		t.Fatalf("calls = %+v", got)
	}
	gen := got[0]
	if gen.method != "POST" || gen.path != "/key/generate" || gen.auth != "Bearer sk-master" {
		t.Errorf("generate call = %+v", gen)
	}
	if gen.body["max_budget"] != 5.0 || gen.body["duration"] != "75m" || gen.body["key_alias"] != "coder-reader-undo-1" {
		t.Errorf("generate body = %v", gen.body)
	}
	if models, _ := gen.body["models"].([]any); len(models) != 1 || models[0] != "coding-best" {
		t.Errorf("models = %v", gen.body["models"])
	}
	if meta, _ := gen.body["metadata"].(map[string]any); meta["slug"] != "reader-undo" {
		t.Errorf("metadata = %v", gen.body["metadata"])
	}
	if got[1].method != "GET" || got[1].path != "/key/info?key=sk-run-abc" || got[1].auth != "Bearer sk-master" {
		t.Errorf("info call = %+v", got[1])
	}
	if got[2].method != "POST" || got[2].path != "/key/delete" {
		t.Errorf("delete call = %+v", got[2])
	}
	if keys, _ := got[2].body["keys"].([]any); len(keys) != 1 || keys[0] != "sk-run-abc" {
		t.Errorf("delete body = %v", got[2].body)
	}
}

func TestClient_SpendMayLag(t *testing.T) {
	srv, _ := gateway(t, map[string]func(http.ResponseWriter){
		"/key/info": answer(200, `{"info":{"spend":null}}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	spend, known, err := c.Spend(context.Background(), "sk-run-abc")
	if err != nil || known || spend != 0 {
		t.Fatalf("lagging spend = %v %v %v", spend, known, err)
	}
}

func TestClient_ErrorsNameTheStatusNotTheKey(t *testing.T) {
	srv, _ := gateway(t, map[string]func(http.ResponseWriter){
		"/key/generate": answer(401, `{"error":{"message":"Authentication Error, invalid key sk-master"}}`),
		"/key/info":     answer(500, `oops sk-run-abc`),
		"/key/delete":   answer(200, `not json`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	ctx := context.Background()
	_, err := c.Generate(ctx, KeySpec{Alias: "a", BudgetUSD: 1, Duration: "1m", Models: []string{"m"}})
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "sk-master") {
		t.Fatalf("generate err = %v", err)
	}
	_, _, err = c.Spend(ctx, "sk-run-abc")
	if err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "sk-run-abc") || strings.Contains(err.Error(), "key=") {
		t.Fatalf("spend err = %v", err)
	}
	if err := c.Delete(ctx, "sk-run-abc"); err != nil {
		t.Fatalf("delete with an odd 200 body: %v", err)
	}
	// A key without a key.
	srv2, _ := gateway(t, map[string]func(http.ResponseWriter){"/key/generate": answer(200, `{"key_alias":"a"}`)})
	c2 := &Client{BaseURL: srv2.URL, Key: "sk-master"}
	if _, err := c2.Generate(ctx, KeySpec{Alias: "a", BudgetUSD: 1, Duration: "1m", Models: []string{"m"}}); err == nil {
		t.Fatal("an answer without a key was accepted")
	}
	// No gateway at all.
	c3 := &Client{BaseURL: "http://127.0.0.1:1", Key: "sk-master"}
	if _, err := c3.Generate(ctx, KeySpec{Alias: "a", BudgetUSD: 1, Duration: "1m", Models: []string{"m"}}); err == nil {
		t.Fatal("an unreachable gateway was accepted")
	}
}

func TestKeySpec_Validate(t *testing.T) {
	ok := KeySpec{Alias: "coder-x-1", BudgetUSD: 1, Duration: "75m", Models: []string{"coding-best"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]KeySpec{
		"no alias":  {BudgetUSD: 1, Duration: "1m", Models: []string{"m"}},
		"no budget": {Alias: "a", Duration: "1m", Models: []string{"m"}},
		"no model":  {Alias: "a", BudgetUSD: 1, Duration: "1m"},
		"duration":  {Alias: "a", BudgetUSD: 1, Duration: "soon", Models: []string{"m"}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
