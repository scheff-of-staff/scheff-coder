package check

import (
	"context"
	"strings"
	"testing"
)

// A text check's key is labelled too, so the gateway's spend log shows
// what the checks cost, apart from the runs.

func TestReview_LabelsItsKeyForUsageTracking(t *testing.T) {
	g := &fakeGateway{answer: `{"verdict":"allow","summary":"Plain.","findings":[]}`}
	m := &Model{Gateway: g, Alias: "coding-fast"}
	m.Review(context.Background(), Brief, "Add a settings page.")
	if g.generate != 1 {
		t.Fatalf("keys generated = %d", g.generate)
	}
	if got := strings.Join(g.spec.Tags, ","); got != "service:coder,kind:check,stage:check" {
		t.Errorf("key tags = %q", got)
	}
	if g.spec.Metadata["purpose"] != "scheff-coder-check" {
		t.Errorf("metadata = %v", g.spec.Metadata)
	}
}
