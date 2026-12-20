// Package config reads the service's settings file (coder.json): the
// repository allowlist with each repository's check commands, the model
// alias, the limits and their ceilings, and the deny paths a pushed diff
// may not touch. The deploy renders it from settings and mounts it
// read-only, like the research housekeeper's scope: the service cannot
// widen its own allowlist.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Repo is one allowed repository.
type Repo struct {
	Name string `json:"name"` // owner/name on GitHub
	// Base is the default base branch; "main" when omitted.
	Base string `json:"base"`
	// Check lists the commands the engine may run and the sandbox runs
	// once more before handing over (for example "make check").
	Check []string `json:"check"`
	// Allow lists more commands the engine may run while it works, each
	// by prefix (for example "go test", for one package's tests). They
	// are never the gate: only Check decides whether the branch passes.
	Allow []string `json:"allow"`
}

// Config is the parsed settings file with defaults applied.
type Config struct {
	Repos []Repo `json:"repos"`
	Model string `json:"model"`
	// Models are the gateway aliases a task may choose; Model, the
	// default, is always one of them. Effort is a new task's effort, ""
	// for the engine's own default (nothing sent).
	Models []string `json:"models"`
	Effort string   `json:"effort"`
	// NewRepoOwner is the organisation every new project is created in
	// (POST /projects); "" turns new projects off.
	NewRepoOwner string `json:"new_repo_owner"`
	// Created lists the repositories the service created itself
	// (repos.json): the allowlist's second source, read behind the
	// settings. Set by the service at start, never from the file.
	Created func() []Repo `json:"-"`
	// SmallModel is the alias the engine calls for its own housekeeping,
	// the sandbox's SANDBOX_SMALL_MODEL; a run's key allows it too.
	SmallModel string `json:"small_model"`
	// CheckModel is the alias POST /validate asks to read a text for
	// intent toward the agent; the small model unless set.
	CheckModel          string   `json:"check_model"`
	DefaultBudgetUSD    float64  `json:"default_budget_usd"`
	BudgetCeilingUSD    float64  `json:"budget_ceiling_usd"`
	DefaultTimeLimitMin int      `json:"default_time_limit_min"`
	MaxTimeLimitMin     int      `json:"max_time_limit_min"`
	MaxRuns             int      `json:"max_runs"`
	MaxTurns            int      `json:"max_turns"`
	MaxFilesChanged     int      `json:"max_files_changed"`
	DenyPaths           []string `json:"deny_paths"`
	// A thread (a task's runs together) has a budget of its own, each run
	// a slice of it; runs started without the operator stop after
	// MaxAutoRuns in a row.
	DefaultThreadBudgetUSD float64 `json:"default_thread_budget_usd"`
	ThreadBudgetCeilingUSD float64 `json:"thread_budget_ceiling_usd"`
	MaxAutoRuns            int     `json:"max_auto_runs"`
}

// DefaultDenyPaths are the paths a pushed diff may never touch: a pull
// request's CI runs with the repository's secrets, and credential-like
// files have no business in a change the agent made.
var DefaultDenyPaths = []string{".github/**", "*.pem", "*.key", ".env*"}

// Limits on the limits, so a settings typo cannot open the door.
const (
	maxRunsCeiling       = 4
	minPrompt            = 20
	maxPrompt            = 4000
	threadCeilingCeiling = 500
	maxAutoRunsCeiling   = 10
	defaultMaxAutoRuns   = 3
	defaultThreadBudget  = 20
	defaultThreadCeiling = 50
)

// RepoRe is the shape of a GitHub owner/name.
// ModelRe is a gateway model alias: it starts with a letter or digit, so
// it can never be read as a flag on the engine's command line.
var ModelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,99}$`)

// Efforts are the engine's effort levels a task may choose; "" is the
// engine's own default and sends nothing.
var Efforts = []string{"", "low", "medium", "high", "xhigh", "max"}

// ValidEffort says whether e is one of Efforts.
func ValidEffort(e string) bool {
	for _, x := range Efforts {
		if e == x {
			return true
		}
	}
	return false
}

// ValidModel says whether m is on the settings' list of models.
func (c *Config) ValidModel(m string) bool {
	for _, x := range c.Models {
		if m == x {
			return true
		}
	}
	return false
}

var RepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)

// OwnerRe is a GitHub owner (organisation or account) name.
var OwnerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

// Load reads and validates the settings file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse decodes the settings, applies the defaults and validates them.
// Unknown keys are an error: a misspelled limit must not silently fall
// back to its default.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("coder.json: %w", err)
	}
	c.defaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("coder.json: %w", err)
	}
	return &c, nil
}

func (c *Config) defaults() {
	if c.Model == "" {
		c.Model = "coding-best"
	}
	if c.SmallModel == "" {
		c.SmallModel = "coding-fast"
	}
	if c.CheckModel == "" {
		c.CheckModel = c.SmallModel
	}
	if !c.ValidModel(c.Model) {
		c.Models = append([]string{c.Model}, c.Models...)
	}
	if c.DefaultBudgetUSD == 0 {
		c.DefaultBudgetUSD = 5
	}
	if c.BudgetCeilingUSD == 0 {
		c.BudgetCeilingUSD = 10
	}
	if c.DefaultTimeLimitMin == 0 {
		c.DefaultTimeLimitMin = 60
	}
	if c.MaxTimeLimitMin == 0 {
		c.MaxTimeLimitMin = 120
	}
	if c.MaxRuns == 0 {
		c.MaxRuns = 1
	}
	if c.MaxTurns == 0 {
		c.MaxTurns = 200
	}
	if c.MaxFilesChanged == 0 {
		c.MaxFilesChanged = 200
	}
	if c.DenyPaths == nil {
		c.DenyPaths = append([]string(nil), DefaultDenyPaths...)
	}
	if c.DefaultThreadBudgetUSD == 0 {
		c.DefaultThreadBudgetUSD = max(defaultThreadBudget, c.DefaultBudgetUSD)
	}
	if c.ThreadBudgetCeilingUSD == 0 {
		c.ThreadBudgetCeilingUSD = max(defaultThreadCeiling, c.DefaultThreadBudgetUSD, c.BudgetCeilingUSD)
	}
	if c.MaxAutoRuns == 0 {
		c.MaxAutoRuns = defaultMaxAutoRuns
	}
	for i := range c.Repos {
		if c.Repos[i].Base == "" {
			c.Repos[i].Base = "main"
		}
	}
}

// Validate checks the settings after defaults. An empty allowlist is
// valid: the service starts and refuses every proposal.
func (c *Config) Validate() error {
	models := map[string]bool{}
	for _, m := range c.Models {
		if !ModelRe.MatchString(m) {
			return fmt.Errorf("models: %q is not a model alias", m)
		}
		if models[m] {
			return fmt.Errorf("models: %q listed twice", m)
		}
		models[m] = true
	}
	if !ModelRe.MatchString(c.SmallModel) {
		return fmt.Errorf("small_model: %q is not a model alias", c.SmallModel)
	}
	if !ModelRe.MatchString(c.CheckModel) {
		return fmt.Errorf("check_model: %q is not a model alias", c.CheckModel)
	}
	if !ValidEffort(c.Effort) {
		return fmt.Errorf("effort must be one of %q", Efforts)
	}
	if c.NewRepoOwner != "" && !OwnerRe.MatchString(c.NewRepoOwner) {
		return fmt.Errorf("new_repo_owner: %q is not a GitHub owner", c.NewRepoOwner)
	}
	seen := map[string]bool{}
	for _, r := range c.Repos {
		if !RepoRe.MatchString(r.Name) || strings.Contains(r.Name, "..") {
			return fmt.Errorf("repo %q is not owner/name", r.Name)
		}
		if seen[r.Name] {
			return fmt.Errorf("repo %q listed twice", r.Name)
		}
		seen[r.Name] = true
		if !ValidBranch(r.Base) {
			return fmt.Errorf("repo %q: base %q is not a branch name", r.Name, r.Base)
		}
		if len(r.Check) == 0 {
			return fmt.Errorf("repo %q has no check command", r.Name)
		}
		for _, cmd := range r.Check {
			if strings.TrimSpace(cmd) == "" {
				return fmt.Errorf("repo %q has a blank check command", r.Name)
			}
		}
		for _, cmd := range r.Allow {
			if err := ValidAllow(cmd); err != nil {
				return fmt.Errorf("repo %q: allow: %w", r.Name, err)
			}
		}
	}
	if c.DefaultBudgetUSD <= 0 || c.BudgetCeilingUSD < c.DefaultBudgetUSD {
		return errors.New("budget_ceiling_usd must be at least default_budget_usd, both positive")
	}
	if c.DefaultTimeLimitMin <= 0 || c.MaxTimeLimitMin < c.DefaultTimeLimitMin {
		return errors.New("max_time_limit_min must be at least default_time_limit_min, both positive")
	}
	if c.MaxRuns < 1 || c.MaxRuns > maxRunsCeiling {
		return fmt.Errorf("max_runs must be between 1 and %d", maxRunsCeiling)
	}
	if c.MaxTurns < 1 || c.MaxFilesChanged < 1 {
		return errors.New("max_turns and max_files_changed must be positive")
	}
	if len(c.DenyPaths) == 0 {
		return errors.New("deny_paths must not be empty")
	}
	if c.DefaultThreadBudgetUSD < c.DefaultBudgetUSD || c.ThreadBudgetCeilingUSD < c.DefaultThreadBudgetUSD {
		return errors.New("thread budgets: default_thread_budget_usd must be at least default_budget_usd, and thread_budget_ceiling_usd at least that")
	}
	if c.ThreadBudgetCeilingUSD < c.BudgetCeilingUSD || c.ThreadBudgetCeilingUSD > threadCeilingCeiling {
		return fmt.Errorf("thread_budget_ceiling_usd must be between budget_ceiling_usd and %d", threadCeilingCeiling)
	}
	if c.MaxAutoRuns < 1 || c.MaxAutoRuns > maxAutoRunsCeiling {
		return fmt.Errorf("max_auto_runs must be between 1 and %d", maxAutoRunsCeiling)
	}
	return nil
}

// maxCommand bounds one allow entry.
const maxCommand = 200

// ValidAllow checks one entry of a repository's allow list. An entry is a
// command prefix the engine may run, so it must be one line without a
// wildcard (a "*" would open the shell), and not git: the sandbox allows
// git verb by verb, none that reaches a remote or rewrites history. The
// messages never repeat the entry.
func ValidAllow(cmd string) error {
	c := strings.TrimSpace(cmd)
	switch {
	case c == "":
		return errors.New("a command is blank")
	case len(c) > maxCommand:
		return fmt.Errorf("a command is longer than %d bytes", maxCommand)
	case strings.ContainsAny(c, "\r\n\x00"):
		return errors.New("a command spans lines")
	case strings.Contains(c, "*"):
		return errors.New("a command has a wildcard")
	case strings.Fields(c)[0] == "git":
		return errors.New("git is the sandbox's to allow, verb by verb")
	}
	return nil
}

// Repo looks a repository up in the allowlist.
func (c *Config) Repo(name string) (Repo, bool) {
	for _, r := range c.Repos {
		if r.Name == name {
			return r, true
		}
	}
	if c.Created != nil {
		for _, r := range c.Created() {
			if r.Name == name {
				return r, true
			}
		}
	}
	return Repo{}, false
}

// Listed is one allowed repository with where it came from: "settings"
// (coder.json) or "created" (repos.json, a project the service made).
type Listed struct {
	Repo
	Source string `json:"source"`
}

// AllRepos is the whole allowlist, settings first; a name in both
// sources appears once, as the settings have it.
func (c *Config) AllRepos() []Listed {
	out := make([]Listed, 0, len(c.Repos))
	seen := map[string]bool{}
	for _, r := range c.Repos {
		out = append(out, Listed{Repo: r, Source: "settings"})
		seen[r.Name] = true
	}
	if c.Created != nil {
		for _, r := range c.Created() {
			if !seen[r.Name] {
				out = append(out, Listed{Repo: r, Source: "created"})
				seen[r.Name] = true
			}
		}
	}
	return out
}

// Proposal is a coding task as proposed (form or vault file), before
// defaults.
type Proposal struct {
	Repo         string
	Base         string
	Prompt       string
	BudgetUSD    float64
	TimeLimitMin int
	// ThreadBudgetUSD is the whole thread's budget; at least one run's.
	ThreadBudgetUSD float64
}

// Normalize applies the defaults to a proposal and validates it against
// the allowlist and the ceilings. The error text is fit for a 400.
// ValidPrompt trims a brief and checks it: minPrompt to maxPrompt bytes,
// no NUL, and no line reading "## Log" (it would end the request section
// of the project file).
func ValidPrompt(prompt string) (string, error) {
	prompt = strings.TrimSpace(prompt)
	if n := len(prompt); n < minPrompt || n > maxPrompt {
		return prompt, fmt.Errorf("prompt must be %d to %d characters, got %d", minPrompt, maxPrompt, n)
	}
	if strings.ContainsRune(prompt, 0) {
		return prompt, errors.New("prompt contains a NUL byte")
	}
	for _, line := range strings.Split(prompt, "\n") {
		if strings.TrimSpace(line) == "## Log" {
			return prompt, errors.New("prompt may not contain a line reading \"## Log\" (it ends the request section)")
		}
	}
	return prompt, nil
}

// MinRunUSD is the least a thread must have left to start a run, or to
// run on automatically.
const MinRunUSD = 0.10

// ThreadBudget is a project's effective thread budget: its own value, or
// the default when it has none, held to the ceiling.
func (c *Config) ThreadBudget(v float64) float64 {
	if v <= 0 {
		v = c.DefaultThreadBudgetUSD
	}
	return min(v, c.ThreadBudgetCeilingUSD)
}

func (c *Config) Normalize(p Proposal) (Proposal, error) {
	r, ok := c.Repo(p.Repo)
	if !ok {
		return p, fmt.Errorf("repository %q is not in the allowlist", p.Repo)
	}
	if p.Base == "" {
		p.Base = r.Base
	}
	if !ValidBranch(p.Base) {
		return p, fmt.Errorf("base %q is not a branch name", p.Base)
	}
	if strings.HasPrefix(p.Base, "coder/") {
		return p, errors.New("base may not be one of the agent's own branches")
	}
	prompt, err := ValidPrompt(p.Prompt)
	if err != nil {
		return p, err
	}
	p.Prompt = prompt
	if p.BudgetUSD == 0 {
		p.BudgetUSD = c.DefaultBudgetUSD
	}
	if p.BudgetUSD < 0 || p.BudgetUSD > c.BudgetCeilingUSD {
		return p, fmt.Errorf("budget_usd must be between 0 and %g", c.BudgetCeilingUSD)
	}
	if p.TimeLimitMin == 0 {
		p.TimeLimitMin = c.DefaultTimeLimitMin
	}
	if p.TimeLimitMin < 0 || p.TimeLimitMin > c.MaxTimeLimitMin {
		return p, fmt.Errorf("time_limit_min must be between 1 and %d", c.MaxTimeLimitMin)
	}
	if p.ThreadBudgetUSD == 0 {
		p.ThreadBudgetUSD = c.DefaultThreadBudgetUSD
	}
	if p.ThreadBudgetUSD < 0 || p.ThreadBudgetUSD > c.ThreadBudgetCeilingUSD {
		return p, fmt.Errorf("thread_budget_usd must be between 0 and %g", c.ThreadBudgetCeilingUSD)
	}
	p.ThreadBudgetUSD = max(p.ThreadBudgetUSD, p.BudgetUSD)
	return p, nil
}

var branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

// ValidBranch reports whether s is a plain git branch name: the
// characters git allows minus the odd ones, no "..", no trailing "/" or
// ".lock", no empty path segment.
func ValidBranch(s string) bool {
	if !branchRe.MatchString(s) || strings.Contains(s, "..") || strings.Contains(s, "//") ||
		strings.HasSuffix(s, "/") || strings.HasSuffix(s, ".lock") || strings.HasPrefix(s, "/") {
		return false
	}
	return true
}

// BranchFor is the agent's branch for a project: coder/<slug>. The
// service pushes this ref and no other.
func BranchFor(slug string) string { return "coder/" + slug }

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify turns a title into a slug of the dashboard's shape (lower
// case, digits, hyphens, at most 40 characters) or "" when nothing is
// left.
func Slugify(title string) string {
	s := nonSlug.ReplaceAllString(strings.ToLower(title), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}
