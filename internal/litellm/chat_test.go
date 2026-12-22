package litellm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestClient_ChatAsksWithTheGivenKeyAndReadsTheText(t *testing.T) {
	srv, calls := gateway(t, map[string]func(http.ResponseWriter){
		"/v1/chat/completions": answer(200, `{"choices":[{"message":{"role":"assistant","content":"{\"verdict\":\"clear\"}"}}]}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	got, err := c.Chat(context.Background(), "sk-check", "coding-fast", "You check.", "BEGIN\nx\nEND", 800)
	if err != nil || got != `{"verdict":"clear"}` {
		t.Fatalf("chat = %q %v", got, err)
	}
	rec := (*calls)[0]
	if rec.method != "POST" || rec.path != "/v1/chat/completions" || rec.auth != "Bearer sk-check" {
		t.Fatalf("asked with %+v", rec)
	}
	if rec.body["model"] != "coding-fast" || rec.body["max_tokens"] != 800.0 {
		t.Fatalf("body %v", rec.body)
	}
	msgs, _ := rec.body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages %v", msgs)
	}
	sys, _ := msgs[0].(map[string]any)
	user, _ := msgs[1].(map[string]any)
	if sys["role"] != "system" || sys["content"] != "You check." || user["role"] != "user" || user["content"] != "BEGIN\nx\nEND" {
		t.Fatalf("messages %v", msgs)
	}
}

func TestClient_ChatReadsContentParts(t *testing.T) {
	srv, _ := gateway(t, map[string]func(http.ResponseWriter){
		"/v1/chat/completions": answer(200, `{"choices":[{"message":{"content":[{"type":"text","text":"{\"a\":"},{"type":"image","text":"no"},{"type":"text","text":"1}"}]}}]}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	got, err := c.Chat(context.Background(), "sk-check", "coding-fast", "s", "u", 10)
	if err != nil || got != `{"a":1}` {
		t.Fatalf("chat = %q %v", got, err)
	}
}

func TestClient_ChatErrorsNameNoKey(t *testing.T) {
	srv, _ := gateway(t, map[string]func(http.ResponseWriter){
		"/v1/chat/completions": answer(429, `{"error":{"message":"budget exceeded for sk-check (manager sk-master)"}}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	_, err := c.Chat(context.Background(), "sk-check", "coding-fast", "s", "u", 10)
	if !errors.Is(err, ErrGateway) || !strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "sk-check") || strings.Contains(err.Error(), "sk-master") {
		t.Fatalf("err = %v", err)
	}
	srv2, _ := gateway(t, map[string]func(http.ResponseWriter){"/v1/chat/completions": answer(200, `{"choices":[]}`)})
	if _, err := (&Client{BaseURL: srv2.URL, Key: "k"}).Chat(context.Background(), "sk-check", "m", "s", "u", 10); !errors.Is(err, ErrGateway) {
		t.Fatalf("no choices: %v", err)
	}
	if _, err := c.Chat(context.Background(), "", "m", "s", "u", 10); err == nil {
		t.Fatal("no key")
	}
	if _, err := c.Chat(context.Background(), "k", "", "s", "u", 10); err == nil {
		t.Fatal("no model")
	}
}
