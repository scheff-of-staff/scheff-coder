package litellm

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// A run's key carries the run's usage tags in its metadata: the gateway
// adds a key's metadata tags to every call made with it, so the engine's
// calls are attributed to the project without the engine knowing.

func TestGenerate_PutsTheUsageTagsInTheKeysMetadata(t *testing.T) {
	srv, calls := gateway(t, map[string]func(http.ResponseWriter){
		"/key/generate": answer(200, `{"key":"sk-run-abc","key_alias":"coder-reader-undo-1"}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	tags := []string{"service:coder", "kind:coding", "project:reader-undo", "stage:engine", "effort:high"}
	if _, err := c.Generate(context.Background(), KeySpec{Alias: "coder-reader-undo-1", BudgetUSD: 5, Duration: "75m", Models: []string{"coding-best"},
		Metadata: map[string]string{"slug": "reader-undo", "purpose": "scheff-coder"}, Tags: tags}); err != nil {
		t.Fatal(err)
	}
	meta, _ := (*calls)[0].body["metadata"].(map[string]any)
	if meta["slug"] != "reader-undo" || meta["purpose"] != "scheff-coder" {
		t.Errorf("metadata = %v", meta)
	}
	got, _ := meta["tags"].([]any)
	parts := make([]string, 0, len(got))
	for _, g := range got {
		parts = append(parts, g.(string))
	}
	if strings.Join(parts, ",") != strings.Join(tags, ",") {
		t.Errorf("metadata.tags = %v, want %v", got, tags)
	}
}

func TestGenerate_WithoutTagsSendsNoTagsField(t *testing.T) {
	srv, calls := gateway(t, map[string]func(http.ResponseWriter){
		"/key/generate": answer(200, `{"key":"sk-run-abc","key_alias":"a"}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	if _, err := c.Generate(context.Background(), KeySpec{Alias: "a", BudgetUSD: 1, Duration: "1m", Models: []string{"m"}, Metadata: map[string]string{"purpose": "x"}}); err != nil {
		t.Fatal(err)
	}
	meta, _ := (*calls)[0].body["metadata"].(map[string]any)
	if _, has := meta["tags"]; has || meta["purpose"] != "x" {
		t.Errorf("metadata = %v, want purpose only", meta)
	}
	// Tags alone still make a metadata object.
	if _, err := c.Generate(context.Background(), KeySpec{Alias: "a", BudgetUSD: 1, Duration: "1m", Models: []string{"m"}, Tags: []string{"service:coder"}}); err != nil {
		t.Fatal(err)
	}
	meta, _ = (*calls)[1].body["metadata"].(map[string]any)
	if got, _ := meta["tags"].([]any); len(got) != 1 || got[0] != "service:coder" {
		t.Errorf("metadata = %v", meta)
	}
}

func TestGenerate_RefusesATagAHeaderCannotCarry(t *testing.T) {
	srv, calls := gateway(t, map[string]func(http.ResponseWriter){
		"/key/generate": answer(200, `{"key":"sk-run-abc","key_alias":"a"}`),
	})
	c := &Client{BaseURL: srv.URL, Key: "sk-master"}
	for _, bad := range []string{"project:reader undo", "kind:a,b", "coding", "Kind:coding"} {
		_, err := c.Generate(context.Background(), KeySpec{Alias: "a", BudgetUSD: 1, Duration: "1m", Models: []string{"m"}, Tags: []string{bad}})
		if err == nil || !strings.Contains(err.Error(), "tags") {
			t.Errorf("%q: err = %v, want a tags error", bad, err)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("the gateway was asked %d times for a key with a bad tag", len(*calls))
	}
}
