package config

import (
	"path"
	"regexp"
	"strings"
)

// DenyMatch reports the first deny pattern that path matches. Patterns
// are globs: `*` matches within one path segment, `**` across segments,
// `?` one character. A pattern with a slash is matched against the whole
// path from the repository root; one without names a file wherever it
// is (`*.pem` denies `certs/server.pem`).
func DenyMatch(patterns []string, p string) (string, bool) {
	p = strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(p)), "/")
	if p == "" || p == "." {
		return "", false
	}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		subject := p
		if !strings.Contains(pattern, "/") {
			subject = path.Base(p)
		}
		if globRe(pattern).MatchString(subject) {
			return pattern, true
		}
	}
	return "", false
}

func globRe(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '*' && i+1 < len(pattern) && pattern[i+1] == '*':
			i++
			if i+1 < len(pattern) && pattern[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?") // "**/" also matches no directory at all
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}
