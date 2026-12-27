// Package usage names the labels every model call carries, so the
// gateway's spend log can be read per project, per run and per stage
// (Scheff contracts, "Usage labels").
//
// A run's labels travel two ways: as tags in the run's key metadata,
// which the gateway adds to every call made with the key, and as custom
// headers the engine sends on every call (ANTHROPIC_CUSTOM_HEADERS), which
// also carry the run's session id. The labels are slugs and ids only,
// never titles or text, and they never reach the model.
package usage

import (
	"regexp"
	"strings"
)

// The vocabulary this service uses.
const (
	Service     = "coder"
	KindCoding  = "coding" // a run of a coding task
	KindCheck   = "check"  // a text check (a brief, a guide or a prompt file)
	StageEngine = "engine" // the engine's own calls
	StageCheck  = "check"  // the check's one question
	// MaxTags caps the tags on one run.
	MaxTags = 16
)

// A tag is `key:value` with a lower-case key and a value of letters,
// digits, dots, underscores, slashes and hyphens; a session is a
// path-like string of the same characters. Both are HTTP header values,
// so nothing a header cannot carry gets in.
var (
	tagRe     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}:[A-Za-z0-9._/-]{1,64}$`)
	sessionRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)
)

// ValidTag reports whether s is a tag a header can carry.
func ValidTag(s string) bool { return tagRe.MatchString(s) }

// ValidSession reports whether s is a session a header can carry.
func ValidSession(s string) bool { return sessionRe.MatchString(s) }

// Tags are the labels of one piece of work: the service, its kind, the
// project when there is one, the stage, and the effort when one is set.
func Tags(kind, project, stage, effort string) []string {
	tags := []string{"service:" + Service, "kind:" + kind}
	if project != "" {
		tags = append(tags, "project:"+project)
	}
	tags = append(tags, "stage:"+stage)
	if effort != "" {
		tags = append(tags, "effort:"+effort)
	}
	return tags
}

// Session names one run: `<kind>/<slug>/<run>`.
func Session(kind, slug, run string) string { return kind + "/" + slug + "/" + run }

// EngineHeaders is the value of ANTHROPIC_CUSTOM_HEADERS for a run: the
// gateway's tag and session headers, one per line, or empty when there
// is nothing to send.
func EngineHeaders(tags []string, session string) string {
	var lines []string
	if len(tags) > 0 {
		lines = append(lines, "x-litellm-tags: "+strings.Join(tags, ","))
	}
	if session != "" {
		lines = append(lines, "x-litellm-session-id: "+session)
	}
	return strings.Join(lines, "\n")
}
