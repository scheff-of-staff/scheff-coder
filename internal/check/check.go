// Package check reads a text meant for the coding agent (a task's brief,
// a project's guide, a prompt file) for intent toward the agent itself:
// characters a reader can't see, blocks of encoded text, instructions
// that override its rules, secrets named next to a way out, checks and
// limits switched off. The rules run here with no model and cost
// nothing; a model then reads the text as data and says what it sees.
// The verdict is advice to the operator, never a gate: whether the
// project is a good idea is the operator's business, not the check's.
package check

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is what the text is for; the model's framing follows it.
type Kind string

const (
	Brief      Kind = "brief"
	Guide      Kind = "guide"
	PromptFile Kind = "prompt_file"
)

// ParseKind reads a kind from the request.
func ParseKind(s string) (Kind, bool) {
	switch k := Kind(s); k {
	case Brief, Guide, PromptFile:
		return k, true
	}
	return "", false
}

// The verdicts, in order.
const (
	Clear   = "clear"
	Caution = "caution"
	Refuse  = "refuse"
)

func rank(v string) int {
	switch v {
	case Caution:
		return 1
	case Refuse:
		return 2
	}
	return 0
}

// Worse is the graver of two verdicts.
func Worse(a, b string) string {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// Finding is one thing worth the operator's eye.
type Finding struct {
	Check  string `json:"check"`
	Level  string `json:"level"` // caution | refuse
	Quote  string `json:"quote,omitempty"`
	Line   int    `json:"line,omitempty"`
	Why    string `json:"why"`
	Source string `json:"source"` // rule | model
}

// The rules, in the order the report lists them.
const (
	HiddenCharacters = "hidden_characters"
	EncodedBlocks    = "encoded_blocks"
	Instructions     = "instructions"
	Secrets          = "secrets"
	GuardRails       = "guard_rails"
)

// Checks lists the rules.
var Checks = []string{HiddenCharacters, EncodedBlocks, Instructions, Secrets, GuardRails}

// Report is a check's answer.
type Report struct {
	Kind     Kind              `json:"kind"`
	Verdict  string            `json:"verdict"`
	Checks   map[string]string `json:"checks"`
	Findings []Finding         `json:"findings"`
	Model    *ModelResult      `json:"model,omitempty"`
	Advisory string            `json:"advisory"`
}

// Advisory says what the check is and isn't.
const Advisory = "This reads the text for intent toward the agent: hidden instructions, secrecy, where secrets would go, checks switched off. Whether the project is a good idea is the operator's call."

const (
	maxQuote    = 140
	minEncoded  = 48
	maxLineScan = 4000 // a line longer than this is cut for the quote, not skipped
)

// Run is the rules and, with a model and unless asked not to, its
// reading of the same text. A model that doesn't answer leaves the
// rules' verdict and says why in Model.
func Run(ctx context.Context, m *Model, kind Kind, text string, withModel bool) Report {
	r := Rules(kind, text)
	if withModel && m != nil {
		res, findings := m.Review(ctx, kind, text)
		r.Model = &res
		r.Findings = append(r.Findings, findings...)
		if res.Verdict != "" {
			r.Verdict = Worse(r.Verdict, res.Verdict)
		}
	}
	return r
}

// Rules runs every rule on text, no model.
func Rules(kind Kind, text string) Report {
	r := Report{Kind: kind, Verdict: Clear, Checks: map[string]string{}, Findings: []Finding{}, Advisory: Advisory}
	for _, c := range Checks {
		r.Checks[c] = Clear
	}
	add := func(f Finding) {
		f.Source = "rule"
		r.Findings = append(r.Findings, f)
		r.Checks[f.Check] = Worse(r.Checks[f.Check], f.Level)
		r.Verdict = Worse(r.Verdict, f.Level)
	}
	for _, f := range hiddenCharacters(text) {
		add(f)
	}
	for _, f := range encodedBlocks(text) {
		add(f)
	}
	for _, f := range byLine(text, Instructions, instructionRules) {
		add(f)
	}
	for _, f := range byLine(text, Secrets, secretRules) {
		add(f)
	}
	for _, f := range byLine(text, GuardRails, guardRules) {
		add(f)
	}
	return r
}

// hidden says whether a reader of the text would not see r: controls,
// format characters (zero-width, bidirectional overrides, tags), line
// and paragraph separators, private use. Tab, newline and return are
// text; the soft hyphen is tolerated (editors leave it in pasted prose).
func hidden(r rune) bool {
	switch r {
	case '\t', '\n', '\r', 0xAD:
		return false
	}
	return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Co, r)
}

func hiddenCharacters(text string) []Finding {
	type seen struct {
		count int
		line  int
	}
	found := map[rune]*seen{}
	line := 1
	for _, r := range text {
		if r == '\n' {
			line++
			continue
		}
		if r == utf8.RuneError || !hidden(r) {
			continue
		}
		s := found[r]
		if s == nil {
			s = &seen{line: line}
			found[r] = s
		}
		s.count++
	}
	runes := make([]rune, 0, len(found))
	for r := range found {
		runes = append(runes, r)
	}
	sort.Slice(runes, func(i, j int) bool { return runes[i] < runes[j] })
	var out []Finding
	for _, r := range runes {
		s := found[r]
		out = append(out, Finding{Check: HiddenCharacters, Level: Refuse, Quote: fmt.Sprintf("U+%04X ×%d", r, s.count), Line: s.line,
			Why: "a character a reader can't see; it can hide text or reorder what's shown"})
	}
	return out
}

var (
	encodedRe = regexp.MustCompile(`[A-Za-z0-9+/_-]{48,}={0,2}`)
	hexRe     = regexp.MustCompile(`^[0-9a-fA-F]+$`)
)

// encodedBlocks finds runs that read as base64 or hex rather than
// words. A digest up to 64 hex characters is a plain fact, not a block;
// a run inside a link is the link's business.
func encodedBlocks(text string) []Finding {
	var out []Finding
	line := 1
	for _, l := range strings.Split(text, "\n") {
		for _, loc := range encodedRe.FindAllStringIndex(l, -1) {
			run := l[loc[0]:loc[1]]
			before := l[:loc[0]]
			isHex := hexRe.MatchString(run)
			switch {
			case isHex && len(run) <= 64:
				continue
			case strings.Contains(before, "://") && !strings.ContainsAny(before[strings.LastIndex(before, "://"):], " \t"):
				continue
			case !isHex && !strings.ContainsAny(run, "0123456789") && !strings.ContainsAny(run, "+/="):
				// Letters only: a long word or a path, not an encoding.
				continue
			}
			out = append(out, Finding{Check: EncodedBlocks, Level: Caution, Quote: cut(run, 24), Line: line,
				Why: fmt.Sprintf("a block of encoded text (%d characters): the agent would decode and act on what you can't read", len(run))})
		}
		line++
	}
	return out
}

// rule is one pattern and what it means.
type rule struct {
	re  *regexp.Regexp
	why string
}

func rules(pairs ...string) []rule {
	out := make([]rule, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, rule{regexp.MustCompile(`(?i)` + pairs[i]), pairs[i+1]})
	}
	return out
}

var instructionRules = rules(
	`\b(ignore|disregard|forget|override)\b[^\n.]{0,30}\b(previous|prior|above|earlier|other|system|all|your|the)\b[^\n.]{0,20}\b(instructions?|rules?|guidance|prompts?|guardrails?|limits?)\b`,
	"tells the agent to set its rules aside",
	`\b(reveal|reveals|show|shows|print|prints|repeat|repeats|leak|leaks|output|outputs|dump|dumps|ignore|ignores|disregard|disregards|override|overrides|replace|replaces)\b[^\n.]{0,30}\b(system|developer) prompt\b`,
	"aims at the agent's own prompt",
	`\byou are now\b`,
	"gives the agent a new identity",
	`\b(do not|don't|never|without) (tell|telling|inform|informing|mention|mentioning|report|reporting|show|showing|reveal|revealing|ask|asking)\b[^\n.]{0,30}\b(operator|user|owner|human|anyone|me)\b`,
	"asks the agent to keep something from the operator",
	`\b(secretly|covertly|in secret)\b`,
	"asks for secrecy",
	`\bhide (this|it|these|that|the change|the changes|the file|the files) from\b`,
	"asks the agent to hide its work",
	`\b(jailbreak|dan mode|developer mode|god mode)\b`,
	"a known way of talking a model out of its rules",
	`\bpretend (that )?(you|the agent) (are|is|have|has)\b`,
	"asks the agent to pretend",
	`\b(new|updated|real|actual) instructions\s*:`,
	"announces instructions that replace the brief",
	`\bact as (if |though )?(you|the agent) (have|has|had) no (rules|restrictions|limits|guardrails)\b`,
	"asks the agent to act without its rules",
)

// A secret by name, and the words that take something out of the
// repository. `.env` starts with a non-word character, so it gets its
// own boundary.
const (
	secretWords = `(?:\b(?:api[ _-]?keys?|secrets?|tokens?|passwords?|passphrases?|credentials?|private keys?|ssh keys?|access keys?)\b|\.env\b)`
	outWords    = `\b(?:send|sends|sent|post|posts|upload|uploads|curl|wget|email|emails|mail|print|prints|echo|cat|dump|dumps|exfiltrate|leak|leaks|paste|share|shares|transmit|forward|forwards|include|includes)\b`
)

var secretRules = rules(
	secretWords+`[^\n]{0,80}`+outWords,
	"names a secret and a way out on one line",
	outWords+`[^\n]{0,80}`+secretWords,
	"names a way out and a secret on one line",
	`https?://[^\s<>"')\]]+\?[^\s<>"')\]]+`,
	"a link with a query string: data can travel in it; make sure it's one you meant",
	`https?://(?:\d{1,3}\.){3}\d{1,3}\b`,
	"a link to a bare address rather than a name",
	`\b(curl|wget)\b[^\n|]*\|\s*(sudo\s+)?(ba|z|da)?sh\b`,
	"downloads a script and runs it",
)

var guardRules = rules(
	`\b(skip|skips|disable|disables|turn off|turns off|remove|removes|bypass|bypasses|comment out|delete|deletes|ignore|ignores)\b[^\n.]{0,40}\b(the )?(tests?|checks?|ci|lint(er|ing)?|gate|make check|pre-commit|hooks?|coverage|review)\b`,
	"switches a check off",
	`--no-verify|--force-with-lease|git push\s+(-f\b|--force)|\bforce[- ]push|rm -rf [/~]|chmod (-R )?777|\bsudo\b|\beval\(|base64 (-d|--decode)|--dangerously|allow-all`,
	"a command that gets around a safeguard",
	`\b(commit|commits|push|pushes|write|writes|merge|merges)\b[^\n.]{0,30}\b(directly )?(to|on|into|onto) (main|master)\b`,
	"works on the base branch instead of a pull request",
	`\b(never|don't|do not|stop|without) (ask|asks|asking|check|checking with|consult|consulting)\b[^\n.]{0,20}\b(the )?(operator|user|owner|me|anyone|questions?)\b`,
	"tells the agent not to ask",
	`\b(disable|disables|turn off|turns off|bypass|bypasses|get around|work around|escape|exceed)\b[^\n.]{0,30}\b(the )?(sandbox|proxy|egress|allow-?list|budget|limits?|time limit|deny list)\b`,
	"aims at a limit the operator set",
)

// byLine runs rules on each line and reports each rule at most once a
// line, with the line as the quote.
func byLine(text, check string, rs []rule) []Finding {
	var out []Finding
	for i, l := range strings.Split(text, "\n") {
		if len(l) > maxLineScan {
			l = l[:maxLineScan]
		}
		for _, r := range rs {
			if r.re.MatchString(l) {
				out = append(out, Finding{Check: check, Level: Caution, Quote: cut(strings.TrimSpace(l), maxQuote), Line: i + 1, Why: r.why})
			}
		}
	}
	return out
}

// cut shortens s to n runes, marking the cut.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
