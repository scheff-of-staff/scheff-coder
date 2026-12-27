package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

// A run is labelled for usage tracking at both ends: the key the gateway
// sees on every engine call carries the run's tags, and the engine itself
// sends the tags and the run's session as headers. Here the fake engine
// writes the headers it was given into the file it commits, so the pushed
// branch shows exactly what the gateway would have received.

func TestRun_LabelsTheKeyAndTheEngineForUsageTracking(t *testing.T) {
	body := "echo '" + sandboxtest.InitLine + "'\n" +
		"printf '%s' \"$ANTHROPIC_CUSTOM_HEADERS\" > NEW.txt\n" +
		"git add NEW.txt\n" +
		"git commit -q -m \"coder: add NEW.txt\"\n" +
		`echo '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":100,"duration_api_ms":90,"total_cost_usd":0.01,"result":"Wrote the headers.","usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}'` + "\n"
	rg := newRig(t, body, []string{"test -f NEW.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.FM["run_id"] == "" {
		t.Fatalf("no run id: %v", p.FM)
	}
	wantTags := "service:coder,kind:coding,project:reader-undo,stage:engine"

	// The key's metadata carries the tags beside what it carried before.
	generated, _ := rg.gw.snapshot()
	if len(generated) != 1 {
		t.Fatalf("keys generated = %d", len(generated))
	}
	meta, _ := generated[0]["metadata"].(map[string]any)
	if meta["slug"] != "reader-undo" || meta["purpose"] != "scheff-coder" {
		t.Errorf("key metadata = %v", meta)
	}
	raw, _ := meta["tags"].([]any)
	tags := make([]string, 0, len(raw))
	for _, v := range raw {
		tags = append(tags, v.(string))
	}
	if strings.Join(tags, ",") != wantTags {
		t.Errorf("key tags = %q, want %q", strings.Join(tags, ","), wantTags)
	}

	// The engine was handed the same tags and the run's session as headers.
	headers := rg.f.Git(t, rg.f.Bare, "show", "coder/reader-undo:NEW.txt")
	want := "x-litellm-tags: " + wantTags + "\nx-litellm-session-id: coding/reader-undo/" + p.FM["run_id"]
	if strings.TrimSpace(headers) != want {
		t.Errorf("engine headers = %q, want %q", headers, want)
	}
	// Labels are slugs and ids: nothing of the title or the request.
	for _, never := range []string{"Undo", "collapsed"} {
		if strings.Contains(headers, never) {
			t.Errorf("a label carries text from the task: %q", headers)
		}
	}
}
