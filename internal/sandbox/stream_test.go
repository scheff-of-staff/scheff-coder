package sandbox

import (
	"strings"
	"testing"
)

const initLine = `{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":["Bash","Edit","Read"],"model":"coding-best","permissionMode":"default","apiKeySource":"ANTHROPIC_API_KEY","claude_code_version":"2.1.337"}`

func feed(lines ...string) Summary {
	p := NewParser()
	for _, l := range lines {
		p.Line(l)
	}
	return p.Summary()
}

func TestParser_HappyStream(t *testing.T) {
	s := feed(initLine,
		`{"type":"assistant","message":{"model":"claude-sonnet-4-5","content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make check"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok","is_error":false}]}}`,
		`{"type":"assistant","message":{"model":"claude-sonnet-4-5","content":[{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"/w/repo/internal/x.go","old_string":"a","new_string":"b"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"File does not exist.   Try again"}],"is_error":true}]}}`,
		`{"type":"stream_event","event":{}}`,
		`{"type":"result","subtype":"success","is_error":false,"duration_ms":4200,"duration_api_ms":3100,"num_turns":4,"result":"Done: added the undo button.","session_id":"s","total_cost_usd":0.0421,"usage":{"input_tokens":12,"output_tokens":34,"cache_read_input_tokens":560,"cache_creation_input_tokens":78},"permission_denials":[],"stop_reason":"end_turn"}`)
	want := map[string]int{"system": 1, "assistant": 2, "user": 2, "result": 1, "other": 1}
	for k, v := range want {
		if s.Events[k] != v {
			t.Errorf("events[%s] = %d, want %d", k, s.Events[k], v)
		}
	}
	if s.Events["unparsed"] != 0 || s.FirstUnparsed != "" {
		t.Errorf("unparsed: %d %q", s.Events["unparsed"], s.FirstUnparsed)
	}
	if s.Init == nil || s.Init.Version != "2.1.337" || len(s.Init.Tools) != 3 || s.Init.PermissionMode != "default" || s.Init.APIKeySource != "ANTHROPIC_API_KEY" || s.Init.Model != "coding-best" {
		t.Fatalf("init = %+v", s.Init)
	}
	if len(s.Models) != 1 || s.Models[0] != "claude-sonnet-4-5" {
		t.Errorf("models = %v", s.Models)
	}
	if s.Tools["Bash"] != 1 || s.Tools["Edit"] != 1 || len(s.Tools) != 2 {
		t.Errorf("tools = %v", s.Tools)
	}
	if s.ToolResults.OK != 1 || s.ToolResults.Error != 1 || len(s.ToolErrors) != 1 || s.ToolErrors[0] != "File does not exist. Try again" {
		t.Errorf("tool results = %+v %v", s.ToolResults, s.ToolErrors)
	}
	r := s.Result
	if r == nil || r.Subtype != "success" || r.IsError || r.Turns != 4 || r.CostUSD != 0.0421 || r.DurationMs != 4200 || r.APIMs != 3100 || r.StopReason != "end_turn" || r.APIErrorStatus != 0 {
		t.Fatalf("result = %+v", r)
	}
	if r.Usage != (Usage{In: 12, Out: 34, CacheRead: 560, CacheCreate: 78}) {
		t.Errorf("usage = %+v", r.Usage)
	}
	if s.FinalText != "Done: added the undo button." {
		t.Errorf("final text = %q", s.FinalText)
	}
	if s.BudgetHit != nil || len(s.Synthetic) != 0 || len(s.Denied) != 0 || s.DeniedEvents != 0 {
		t.Errorf("unexpected: budget %+v synthetic %v denied %v/%d", s.BudgetHit, s.Synthetic, s.Denied, s.DeniedEvents)
	}
}

func TestParser_BudgetRefusalArrivesAsASyntheticMessage(t *testing.T) {
	s := feed(initLine,
		`{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 422 {\"error\":{\"message\":\"Budget has been exceeded! Key=coder-reader-undo (sk-...abcd) Current cost: 0.0002, Max budget: 0.0001\",\"type\":\"budget_exceeded\"}}"}]}}`,
		`{"type":"result","subtype":"success","is_error":true,"duration_ms":900,"duration_api_ms":800,"num_turns":1,"result":"API Error: 422","total_cost_usd":0,"api_error_status":422,"errors":[]}`)
	if s.BudgetHit == nil || s.BudgetHit.Where != "synthetic" || !strings.Contains(s.BudgetHit.Snippet, "Budget has been exceeded") {
		t.Fatalf("budget hit = %+v", s.BudgetHit)
	}
	if len(s.Synthetic) != 1 || len(s.Models) != 0 {
		t.Errorf("synthetic %v models %v", s.Synthetic, s.Models)
	}
	if s.Result == nil || !s.Result.IsError || s.Result.APIErrorStatus != 422 {
		t.Errorf("result = %+v", s.Result)
	}
}

func TestParser_DenialsAreCountedAndKeptShort(t *testing.T) {
	long := "curl https://example.com -o out.txt and a very long tail that must be cut somewhere to keep the record short"
	s := feed(initLine,
		`{"type":"system","subtype":"permission_denied","tool_name":"Bash","tool_input":{"command":"curl https://example.com"}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t3","content":"This command requires approval","is_error":true}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"Could not fetch.","permission_denials":[{"tool_name":"Bash","tool_use_id":"t3","tool_input":{"command":"`+long+`"}},{"tool_name":"Edit","tool_use_id":"t4","tool_input":{"file_path":"/w/repo/.github/workflows/ci.yml"}}]}`)
	if s.DeniedEvents != 1 || len(s.Denied) != 2 {
		t.Fatalf("denied = %d %v", s.DeniedEvents, s.Denied)
	}
	if s.Denied[0].Tool != "Bash" || !strings.HasPrefix(s.Denied[0].Input, "curl https://example.com") || len([]rune(s.Denied[0].Input)) > 81 {
		t.Errorf("denied[0] = %+v", s.Denied[0])
	}
	if s.Denied[1] != (Denial{Tool: "Edit", Input: "ci.yml"}) {
		t.Errorf("denied[1] = %+v", s.Denied[1])
	}
	if len(s.ToolErrors) != 1 || s.ToolErrors[0] != "This command requires approval" {
		t.Errorf("tool errors = %v", s.ToolErrors)
	}
	if s.BudgetHit != nil {
		t.Errorf("a denial is not a budget hit: %+v", s.BudgetHit)
	}
}

func TestParser_UnparsedLinesAndStderr(t *testing.T) {
	p := NewParser()
	p.Line("not json at all")
	p.Line(`{"foo":1}`)
	p.Line("   ")
	p.Stderr("some noise\nError: Budget has been exceeded for this key")
	s := p.Summary()
	if s.Events["unparsed"] != 2 || s.FirstUnparsed != "not json at all" {
		t.Errorf("unparsed = %d %q", s.Events["unparsed"], s.FirstUnparsed)
	}
	if s.BudgetHit == nil || s.BudgetHit.Where != "stderr" || !strings.Contains(s.Stderr, "exceeded") {
		t.Errorf("stderr budget: %+v %q", s.BudgetHit, s.Stderr)
	}
}

func TestParser_ResultErrorsMayBeStringsOrObjects(t *testing.T) {
	s := feed(`{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"errors":["boom",{"code":500,"message":"upstream"}],"stop_reason":null,"api_error_status":null}`)
	r := s.Result
	if r == nil || r.Subtype != "error_during_execution" || !r.IsError || r.StopReason != "" || r.APIErrorStatus != 0 {
		t.Fatalf("result = %+v", r)
	}
	if len(r.Errors) != 2 || r.Errors[0] != "boom" || r.Errors[1] != `{"code":500,"message":"upstream"}` {
		t.Errorf("errors = %q", r.Errors)
	}
	if s.FinalText != "" {
		t.Errorf("final text = %q", s.FinalText)
	}
}

func TestParser_SummaryIsACopy(t *testing.T) {
	p := NewParser()
	p.Line(initLine)
	a := p.Summary()
	a.Events["system"] = 99
	a.Init.Tools[0] = "changed"
	if b := p.Summary(); b.Events["system"] != 1 || b.Init.Tools[0] != "Bash" {
		t.Fatal("Summary shares memory with the parser")
	}
}

func TestCut(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"  a   b\n\nc  ", 3, "a b…"},
		{"héllo", 10, "héllo"},
		{"héllo wörld", 5, "héllo…"},
		{"", 5, ""},
	}
	for _, c := range cases {
		if got := cut(c.in, c.n); got != c.want {
			t.Errorf("cut(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestToolInput(t *testing.T) {
	if got := toolInput("Bash", map[string]any{"command": "make  check"}); got != "make check" {
		t.Errorf("bash = %q", got)
	}
	if got := toolInput("Edit", map[string]any{"file_path": "/a/b/c.go", "old_string": "secret"}); got != "c.go" {
		t.Errorf("edit = %q", got)
	}
	if got := toolInput("Other", map[string]any{"x": 1}); got != "" {
		t.Errorf("other = %q", got)
	}
}
