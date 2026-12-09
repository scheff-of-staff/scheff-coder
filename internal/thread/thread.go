// Package thread is a coding task's conversation: the operator's messages
// and the agent's answers, kept in 04_Projects/<slug>/coding/thread.md and
// sent, capped, with each later run of the task. It also reads the
// outcome line that ends an answer (house rules c3.0).
//
// The file is Markdown with one "### " heading per entry. The headings
// are the structure, so a line in an entry's text that would read as a
// heading is escaped when written: an answer from a model that read a
// hostile repository cannot forge the operator's next message.
package thread

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Who wrote an entry.
const (
	Operator = "operator"
	Agent    = "agent"
)

// The outcomes an answer can end with.
const (
	OutcomeDone     = "done"
	OutcomeQuestion = "question"
	OutcomeContinue = "continue"
)

// MaxEntryInPrompt caps one entry's text in a prompt; a longer answer is
// cut, since the branch holds what it did.
const MaxEntryInPrompt = 8000

// Entry is one message in the thread.
type Entry struct {
	At      time.Time
	Who     string // Operator or Agent
	Brief   bool   // the operator's first entry: the task's brief
	RunID   string // an agent entry's run
	Outcome string // an agent entry's ending: done, question, continue, or "stopped: <reason>"
	Meta    string // an agent entry's run, in numbers: commits, files, checks, spend, turns
	Text    string
}

const stamp = "2006-01-02T15:04:05Z"

var (
	headingRe = regexp.MustCompile(`^### (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ) · (operator|agent)((?: · [^\n]*)?)$`)
	// escapedRe is a heading behind any number of backslashes: writing adds
	// one, reading removes one, so any text survives the round trip.
	escapedRe = regexp.MustCompile(`^(\\*)(### \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ · (?:operator|agent)(?: · [^\n]*)?)$`)
	outcomeRe = regexp.MustCompile(`(?i)^outcome:\s*(done|question|continue)\.?$`)
)

// Header starts a thread file.
func Header(slug, title string) string {
	title = strings.Join(strings.Fields(title), " ")
	return "---\ntype: coding-thread\nslug: " + slug + "\n---\n\n# " + title + ": thread\n\n" +
		"The operator's messages and the coding agent's answers, oldest first. The first entry is the brief. Entries headed `agent` are model output.\n\n"
}

// Markdown renders the entry as it is stored and sent.
func (e Entry) Markdown() string {
	h := "### " + e.At.UTC().Format(stamp) + " · " + e.Who
	switch {
	case e.Who == Operator && e.Brief:
		h += " · brief"
	case e.Who == Agent:
		h += " · run " + oneLine(e.RunID) + " · " + oneLine(e.Outcome)
		if m := oneLine(e.Meta); m != "" {
			h += " · " + m
		}
	}
	return h + "\n\n" + escape(strings.TrimSpace(e.Text)) + "\n\n"
}

// Parse reads a thread file. Anything before the first entry is ignored.
func Parse(doc string) []Entry {
	var out []Entry
	var cur *Entry
	var body []string
	flush := func() {
		if cur != nil {
			cur.Text = strings.TrimSpace(strings.Join(body, "\n"))
			out = append(out, *cur)
		}
		cur, body = nil, nil
	}
	for _, line := range strings.Split(doc, "\n") {
		if m := headingRe.FindStringSubmatch(line); m != nil {
			flush()
			at, err := time.Parse(stamp, m[1])
			if err != nil {
				continue
			}
			e := Entry{At: at, Who: m[2]}
			rest := strings.Split(strings.TrimPrefix(m[3], " · "), " · ")
			switch {
			case e.Who == Operator && m[3] == " · brief":
				e.Brief = true
			case e.Who == Agent && len(rest) >= 2 && strings.HasPrefix(rest[0], "run "):
				e.RunID = strings.TrimPrefix(rest[0], "run ")
				e.Outcome = rest[1]
				e.Meta = strings.Join(rest[2:], " · ")
			}
			cur = &e
			continue
		}
		if cur != nil {
			body = append(body, unescape(line))
		}
	}
	flush()
	return out
}

// ForPrompt renders the thread for a run: every entry but the brief (the
// prompt's own first part), newest last, as many of the newest as fit in
// max bytes, with a note when older ones were left out. Each entry's text
// is capped at MaxEntryInPrompt.
func ForPrompt(entries []Entry, max int) string {
	var parts []string
	for _, e := range entries {
		if e.Brief {
			continue
		}
		if len(e.Text) > MaxEntryInPrompt {
			e.Text = strings.ToValidUTF8(e.Text[:MaxEntryInPrompt], "") + " … (cut)"
		}
		parts = append(parts, e.Markdown())
	}
	if len(parts) == 0 {
		return ""
	}
	const noteRoom = 100
	size, first := 0, len(parts)
	for i := len(parts) - 1; i >= 0; i-- {
		if size+len(parts[i]) > max-noteRoom && first < len(parts) {
			break
		}
		size += len(parts[i])
		first = i
	}
	out := strings.Join(parts[first:], "")
	if first > 0 {
		out = fmt.Sprintf("(%d earlier entries left out; the branch's history has the rest.)\n\n", first) + out
	}
	if len(out) > max {
		out = strings.ToValidUTF8(out[len(out)-max:], "")
	}
	return strings.TrimSpace(out)
}

// ParseOutcome reads the outcome line that ends an answer: the last line
// that is exactly `Outcome: done|question|continue` (bold, backticks and
// a full stop allowed). It returns the outcome, the answer without that
// line, and whether one was found; without one the outcome is done, so a
// malformed ending comes back to the operator instead of running on.
func ParseOutcome(answer string) (outcome, text string, found bool) {
	lines := strings.Split(answer, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		bare := strings.Trim(strings.TrimSpace(lines[i]), "*_` ")
		if m := outcomeRe.FindStringSubmatch(bare); m != nil {
			rest := append(append([]string(nil), lines[:i]...), lines[i+1:]...)
			return strings.ToLower(m[1]), strings.TrimSpace(strings.Join(rest, "\n")), true
		}
	}
	return OutcomeDone, strings.TrimSpace(answer), false
}

func escape(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if escapedRe.MatchString(l) {
			lines[i] = `\` + l
		}
	}
	return strings.Join(lines, "\n")
}

func unescape(line string) string {
	if m := escapedRe.FindStringSubmatch(line); m != nil && m[1] != "" {
		return line[1:]
	}
	return line
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
