package sandbox

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"sync"
)

// budgetRe spots the gateway's refusal wherever it surfaces: in the
// engine's synthetic message, a system event, the result's errors or
// stderr.
var budgetRe = regexp.MustCompile(`(?i)budget|exceeded`)

const (
	maxToolErrors = 20
	maxSynthetic  = 10
	maxDenied     = 20
)

// Summary is what the sandbox keeps of the engine's stream: counts, the
// result, denials and the engine's own error text, cut short. Never model
// output, with one exception: the final message, which becomes the run's
// summary for the pull request and is not part of the JSON record.
type Summary struct {
	Events        map[string]int `json:"events"` // system, assistant, user, result, other, unparsed
	FirstUnparsed string         `json:"first_unparsed,omitempty"`
	Init          *Init          `json:"init,omitempty"`
	Models        []string       `json:"models,omitempty"`
	Tools         map[string]int `json:"tools,omitempty"` // tool name → uses
	ToolResults   ToolResults    `json:"tool_results"`
	ToolErrors    []string       `json:"tool_errors,omitempty"` // the harness's words on a failed tool call
	Synthetic     []string       `json:"synthetic,omitempty"`   // the engine speaking, not the model
	DeniedEvents  int            `json:"denied_events"`
	Denied        []Denial       `json:"denied,omitempty"`
	Result        *Result        `json:"result,omitempty"`
	BudgetHit     *BudgetHit     `json:"budget_hit,omitempty"`
	Stderr        string         `json:"stderr,omitempty"`
	FinalText     string         `json:"-"`
}

// Init is the engine's opening event.
type Init struct {
	Model          string   `json:"model"`
	PermissionMode string   `json:"permission_mode"`
	Version        string   `json:"version"`
	Tools          []string `json:"tools"`
	APIKeySource   string   `json:"api_key_source"`
}

// ToolResults counts tool calls by outcome.
type ToolResults struct {
	OK    int `json:"ok"`
	Error int `json:"error"`
}

// Denial is a tool call the allowlist refused: the tool and, for a shell
// command, its first characters; for a file, its name.
type Denial struct {
	Tool  string `json:"tool"`
	Input string `json:"input,omitempty"`
}

// Result is the engine's closing event.
type Result struct {
	Subtype        string   `json:"subtype"`
	IsError        bool     `json:"is_error"`
	Turns          int      `json:"turns"`
	DurationMs     int64    `json:"duration_ms"`
	APIMs          int64    `json:"api_ms"`
	CostUSD        float64  `json:"cost_usd"`
	StopReason     string   `json:"stop_reason,omitempty"`
	APIErrorStatus int      `json:"api_error_status,omitempty"`
	Usage          Usage    `json:"usage"`
	Errors         []string `json:"errors,omitempty"`
}

// Usage is the result's token counts.
type Usage struct {
	In          int64 `json:"in"`
	Out         int64 `json:"out"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
}

// BudgetHit records where the gateway's refusal was seen and its words.
type BudgetHit struct {
	Where   string `json:"where"` // synthetic, system, result, stderr
	Snippet string `json:"snippet"`
}

// Parser reads the engine's stream-json output one line at a time. It is
// safe for one writer and any number of Summary readers.
type Parser struct {
	mu sync.Mutex
	s  Summary
}

// NewParser returns an empty parser.
func NewParser() *Parser {
	return &Parser{s: Summary{Events: map[string]int{}, Tools: map[string]int{}}}
}

// Line consumes one line of the stream.
func (p *Parser) Line(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var head struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	if err := json.Unmarshal([]byte(line), &head); err != nil || head.Type == "" {
		p.s.Events["unparsed"]++
		if p.s.FirstUnparsed == "" {
			p.s.FirstUnparsed = cut(line, 120)
		}
		return
	}
	switch head.Type {
	case "system":
		p.s.Events["system"]++
		p.system(line, head.Subtype)
	case "assistant":
		p.s.Events["assistant"]++
		p.assistant(line)
	case "user":
		p.s.Events["user"]++
		p.user(line)
	case "result":
		p.s.Events["result"]++
		p.result(line, head.Subtype)
	default:
		p.s.Events["other"]++
	}
}

// Stderr records the engine's standard error (its tail) once the engine
// has exited.
func (p *Parser) Stderr(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	tail := text
	if r := []rune(tail); len(r) > 300 {
		tail = string(r[len(r)-300:])
	}
	p.s.Stderr = cut(tail, 300)
	p.budget("stderr", text)
}

// Summary is a copy of what has been read so far.
func (p *Parser) Summary() Summary {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.s
	s.Events = copyMap(p.s.Events)
	s.Tools = copyMap(p.s.Tools)
	s.Models = append([]string(nil), p.s.Models...)
	s.ToolErrors = append([]string(nil), p.s.ToolErrors...)
	s.Synthetic = append([]string(nil), p.s.Synthetic...)
	s.Denied = append([]Denial(nil), p.s.Denied...)
	if p.s.Init != nil {
		i := *p.s.Init
		i.Tools = append([]string(nil), i.Tools...)
		s.Init = &i
	}
	if p.s.Result != nil {
		r := *p.s.Result
		r.Errors = append([]string(nil), r.Errors...)
		s.Result = &r
	}
	if p.s.BudgetHit != nil {
		b := *p.s.BudgetHit
		s.BudgetHit = &b
	}
	return s
}

type block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   map[string]any  `json:"input"`
	IsError bool            `json:"is_error"`
	Content json.RawMessage `json:"content"`
}

func (p *Parser) system(line, subtype string) {
	switch subtype {
	case "init":
		var ev struct {
			Model          string   `json:"model"`
			PermissionMode string   `json:"permissionMode"`
			Version        string   `json:"claude_code_version"`
			Tools          []string `json:"tools"`
			APIKeySource   string   `json:"apiKeySource"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil {
			p.s.Init = &Init{Model: ev.Model, PermissionMode: ev.PermissionMode, Version: ev.Version, Tools: ev.Tools, APIKeySource: ev.APIKeySource}
		}
	case "permission_denied":
		p.s.DeniedEvents++
	default:
		p.budget("system", line)
	}
}

func (p *Parser) assistant(line string) {
	var ev struct {
		Message struct {
			Model   string          `json:"model"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	if ev.Message.Model == "<synthetic>" {
		// The engine speaking, not the model: an API error, a turn cap. A
		// gateway refusal shows up here; the result's errors stay empty.
		text := contentText(ev.Message.Content)
		if len(p.s.Synthetic) < maxSynthetic {
			p.s.Synthetic = append(p.s.Synthetic, cut(text, 240))
		}
		p.budget("synthetic", text)
		return
	}
	if m := ev.Message.Model; m != "" && !hasString(p.s.Models, m) {
		p.s.Models = append(p.s.Models, m)
	}
	for _, b := range blocks(ev.Message.Content) {
		if b.Type == "tool_use" && b.Name != "" {
			p.s.Tools[b.Name]++
		}
	}
}

func (p *Parser) user(line string) {
	var ev struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	for _, b := range blocks(ev.Message.Content) {
		if b.Type != "tool_result" {
			continue
		}
		if !b.IsError {
			p.s.ToolResults.OK++
			continue
		}
		p.s.ToolResults.Error++
		if len(p.s.ToolErrors) < maxToolErrors {
			p.s.ToolErrors = append(p.s.ToolErrors, cut(contentText(b.Content), 200))
		}
	}
}

func (p *Parser) result(line, subtype string) {
	var ev struct {
		IsError        bool              `json:"is_error"`
		NumTurns       int               `json:"num_turns"`
		DurationMs     int64             `json:"duration_ms"`
		DurationAPIMs  int64             `json:"duration_api_ms"`
		TotalCostUSD   float64           `json:"total_cost_usd"`
		StopReason     json.RawMessage   `json:"stop_reason"`
		APIErrorStatus json.RawMessage   `json:"api_error_status"`
		Result         json.RawMessage   `json:"result"`
		Errors         []json.RawMessage `json:"errors"`
		Usage          struct {
			In          int64 `json:"input_tokens"`
			Out         int64 `json:"output_tokens"`
			CacheRead   int64 `json:"cache_read_input_tokens"`
			CacheCreate int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
		PermissionDenials []struct {
			ToolName  string         `json:"tool_name"`
			ToolInput map[string]any `json:"tool_input"`
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		p.s.Result = &Result{Subtype: subtype, IsError: true, Errors: []string{"result event not understood: " + cut(err.Error(), 120)}}
		return
	}
	r := &Result{Subtype: subtype, IsError: ev.IsError, Turns: ev.NumTurns, DurationMs: ev.DurationMs, APIMs: ev.DurationAPIMs, CostUSD: ev.TotalCostUSD,
		Usage: Usage{In: ev.Usage.In, Out: ev.Usage.Out, CacheRead: ev.Usage.CacheRead, CacheCreate: ev.Usage.CacheCreate}}
	json.Unmarshal(ev.StopReason, &r.StopReason)         //nolint:errcheck // null or absent stays empty
	json.Unmarshal(ev.APIErrorStatus, &r.APIErrorStatus) //nolint:errcheck // null or absent stays zero
	for _, raw := range ev.Errors {
		r.Errors = append(r.Errors, cut(rawText(raw), 240))
	}
	p.s.Result = r
	p.s.FinalText = contentText(ev.Result)
	for _, d := range ev.PermissionDenials {
		if len(p.s.Denied) < maxDenied {
			p.s.Denied = append(p.s.Denied, Denial{Tool: d.ToolName, Input: toolInput(d.ToolName, d.ToolInput)})
		}
	}
	p.budget("result", strings.Join(r.Errors, " "))
}

func (p *Parser) budget(where, text string) {
	if p.s.BudgetHit != nil {
		return
	}
	loc := budgetRe.FindStringIndex(text)
	if loc == nil {
		return
	}
	start, end := max(0, loc[0]-120), min(len(text), loc[1]+120)
	p.s.BudgetHit = &BudgetHit{Where: where, Snippet: cut(strings.ToValidUTF8(text[start:end], ""), 240)}
}

// toolInput is the short, non-content description of a tool call: a shell
// command's first characters, a file's name, nothing for anything else.
func toolInput(name string, input map[string]any) string {
	if name == "Bash" {
		if c, ok := input["command"].(string); ok {
			return cut(c, 80)
		}
		return ""
	}
	if fp, ok := input["file_path"].(string); ok {
		return path.Base(fp)
	}
	return ""
}

func blocks(raw json.RawMessage) []block {
	var bs []block
	if json.Unmarshal(raw, &bs) != nil {
		return nil
	}
	return bs
}

// contentText is a message's text: the string itself, or its text blocks
// joined.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []string
	for _, b := range blocks(raw) {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, " ")
}

// rawText is a JSON value as text: a string unquoted, anything else as is.
func rawText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// cut collapses whitespace and keeps the first n characters.
func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func hasString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func copyMap[K comparable, V any](m map[K]V) map[K]V {
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
