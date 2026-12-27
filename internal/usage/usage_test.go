package usage

import (
	"strings"
	"testing"
)

// Usage labels tie every model call to what it was for, so the gateway's
// spend log reads per project, per run and per stage (Scheff contracts,
// "Usage labels"). They become HTTP headers, so only header-safe shapes
// pass.

func TestTags_NamesTheServiceKindProjectStageAndEffort(t *testing.T) {
	got := strings.Join(Tags(KindCoding, "reader-undo", StageEngine, "high"), ",")
	if got != "service:coder,kind:coding,project:reader-undo,stage:engine,effort:high" {
		t.Errorf("tags = %q", got)
	}
	// No project and no effort: those tags are left out, not left empty.
	got = strings.Join(Tags(KindCheck, "", StageCheck, ""), ",")
	if got != "service:coder,kind:check,stage:check" {
		t.Errorf("tags = %q", got)
	}
}

func TestSession_IsKindSlugRun(t *testing.T) {
	if s := Session(KindCoding, "reader-undo", "20261226T100000Z"); s != "coding/reader-undo/20261226T100000Z" {
		t.Errorf("session = %q", s)
	}
}

func TestValidTag(t *testing.T) {
	for _, ok := range []string{"service:coder", "project:reader-undo", "stage:gather-score", "effort:xhigh", "owner:operator", "k:" + strings.Repeat("a", 64), "kind:a/b.c_d-e"} {
		if !ValidTag(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "coder", "kind:", ":coding", "Kind:coding", "kind:a b", "kind:a,b", "kind:a\nb", "kind:a:b", "kind:\"a\"", "k:" + strings.Repeat("a", 65), "kind:a\u2013b"} {
		if ValidTag(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidSession(t *testing.T) {
	for _, ok := range []string{"coding/reader-undo/20261226T100000Z", "research/x/1", strings.Repeat("a", 128)} {
		if !ValidSession(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "a b", "a\nb", "a:b", "\"a\"", strings.Repeat("a", 129), "a,b"} {
		if ValidSession(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestEngineHeaders_AreTheGatewayHeadersOnePerLine(t *testing.T) {
	tags := []string{"service:coder", "kind:coding", "project:reader-undo", "stage:engine", "effort:high"}
	got := EngineHeaders(tags, "coding/reader-undo/20261226T100000Z")
	want := "x-litellm-tags: service:coder,kind:coding,project:reader-undo,stage:engine,effort:high\nx-litellm-session-id: coding/reader-undo/20261226T100000Z"
	if got != want {
		t.Errorf("headers = %q, want %q", got, want)
	}
	if got := EngineHeaders(tags, ""); got != "x-litellm-tags: service:coder,kind:coding,project:reader-undo,stage:engine,effort:high" {
		t.Errorf("tags only = %q", got)
	}
	if got := EngineHeaders(nil, "coding/x/1"); got != "x-litellm-session-id: coding/x/1" {
		t.Errorf("session only = %q", got)
	}
	if got := EngineHeaders(nil, ""); got != "" {
		t.Errorf("nothing = %q, want empty", got)
	}
}
