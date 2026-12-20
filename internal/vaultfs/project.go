// Package vaultfs reads and writes coding projects in an Obsidian-style
// Markdown vault.
//
// Write scope is the security boundary for the whole service (design:
// scheff-of-staff docs/coding-agent.md, "Security"): every write goes
// through a Vault method, and a method can only touch a project's own
// master file (04_Projects/<slug>.md: its front matter and ## Log) and
// its coding subtree (04_Projects/<slug>/coding/**). Slugs are
// validated against the same shape the dashboard enforces, and every
// derived path is re-checked to stay inside that subtree, so nothing a
// model wrote can steer a write elsewhere.
//
// State changes go through Transition, which checks the project is in
// the state the caller saw and that the edge exists, so two workers or
// a worker and the dashboard can never move a project twice.
package vaultfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProjectsDir is the vault-relative projects folder.
const ProjectsDir = "04_Projects"

// Kind is the front-matter kind of a coding project.
const Kind = "coding"

// SlugRe mirrors the dashboard's validProjectSlug.
var SlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Coding states (`coding_status`), from the design's states table.
const (
	StatusProposed  = "proposed"
	StatusApproved  = "approved"
	StatusPreparing = "preparing"
	StatusWorking   = "working"
	StatusAwaiting  = "awaiting-input"
	StatusPushing   = "pushing"
	StatusReview    = "review"
	StatusBlocked   = "blocked"
	StatusFailed    = "failed"
	StatusDone      = "done"
)

// Reasons a run stops in `blocked` (`blocked_reason`).
const (
	BlockedBudget  = "budget"
	BlockedTime    = "time"
	BlockedTests   = "tests"
	BlockedUnsafe  = "unsafe"
	BlockedNothing = "nothing"
	BlockedError   = "error"
	BlockedTurns   = "turns"   // the engine's turn cap, the second guard against loops
	BlockedStopped = "stopped" // the operator stopped the run
	BlockedAuto    = "auto"    // the run said continue, but the automatic runs are used up or it made no progress
)

// ValidBlockedReason reports whether r is one of the reasons. C1's
// "nothing" stays valid for old records; the loop no longer sets it.
func ValidBlockedReason(r string) bool {
	switch r {
	case BlockedBudget, BlockedTime, BlockedTests, BlockedUnsafe, BlockedNothing, BlockedError, BlockedTurns, BlockedStopped, BlockedAuto:
		return true
	}
	return false
}

// edges lists, per state, the states a project may move to. A task is a
// thread of runs: review, awaiting-input, blocked and failed are the
// operator's turn, and a reply queues the next run (back to approved) or
// Close ends it (done). A run that ends `continue` goes from pushing
// straight back to approved. A thread whose budget is spent stops in
// approved, before a key is made.
var edges = map[string][]string{
	StatusProposed:  {StatusApproved, StatusDone},
	StatusApproved:  {StatusPreparing, StatusBlocked, StatusFailed},
	StatusPreparing: {StatusWorking, StatusFailed},
	StatusWorking:   {StatusAwaiting, StatusPushing, StatusReview, StatusBlocked, StatusFailed},
	StatusPushing:   {StatusReview, StatusAwaiting, StatusApproved, StatusBlocked, StatusFailed},
	StatusAwaiting:  {StatusApproved, StatusDone},
	StatusReview:    {StatusApproved, StatusDone},
	StatusBlocked:   {StatusApproved, StatusDone},
	StatusFailed:    {StatusApproved, StatusDone},
	StatusDone:      {},
}

// YourTurn reports whether a state waits on the operator: a reply or
// Close moves it on.
func YourTurn(s string) bool {
	switch s {
	case StatusReview, StatusAwaiting, StatusBlocked, StatusFailed:
		return true
	}
	return false
}

// Known reports whether s is a coding state.
func Known(s string) bool {
	_, ok := edges[s]
	return ok
}

// CanTransition reports whether a project may move from one state to
// another.
func CanTransition(from, to string) bool {
	for _, t := range edges[from] {
		if t == to {
			return true
		}
	}
	return false
}

// CoarseStatus maps a coding state onto the project's coarse `status`
// every other Scheff consumer understands.
func CoarseStatus(s string) string {
	switch s {
	case StatusDone:
		return "done"
	case StatusBlocked, StatusFailed:
		return "paused"
	default:
		return "active"
	}
}

// Errors callers tell apart (the API maps them to 404, 409 and 400).
var (
	ErrNotCoding  = errors.New("not a coding project")
	ErrExists     = errors.New("project already exists")
	ErrState      = errors.New("project is not in the expected state")
	ErrTransition = errors.New("transition not allowed")
)

// Vault is a handle on the vault root. Writes to one project are
// serialized by a per-slug mutex so a worker and an HTTP handler can't
// interleave a half-written file.
type Vault struct {
	Root string
	// Now stamps Log bullets and created:; tests pin it.
	Now   func() time.Time
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New returns a Vault rooted at root (e.g. /vault/ScheffVault).
func New(root string) *Vault {
	return &Vault{Root: root, Now: func() time.Time { return time.Now().UTC() }, locks: map[string]*sync.Mutex{}}
}

func (v *Vault) lock(slug string) *sync.Mutex {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, ok := v.locks[slug]
	if !ok {
		m = &sync.Mutex{}
		v.locks[slug] = m
	}
	return m
}

// Project is a parsed coding project.
type Project struct {
	Slug         string
	Title        string
	FM           map[string]string // scalar front-matter values, unquoted
	Status       string            // coding_status
	Repo         string
	Base         string
	Branch       string
	Model        string
	Effort       string  // "" for the engine's default
	BudgetUSD    float64 // each run's
	SpendUSD     float64 // the thread's so far
	TimeLimitMin int
	Request      string // the ## Request body: the operator's prompt
	// The thread: its budget (0 on a C1 project: the runner's default
	// applies), the runs so far, and the automatic runs since the
	// operator last wrote.
	ThreadBudgetUSD float64
	Runs            int
	AutoRuns        int
}

// ListCoding returns the slugs of every coding project, sorted.
func (v *Vault) ListCoding() ([]string, error) { return v.list("") }

// ListWithStatus returns the slugs of the coding projects in one state,
// sorted.
func (v *Vault) ListWithStatus(status string) ([]string, error) { return v.list(status) }

func (v *Vault) list(status string) ([]string, error) {
	dir := filepath.Join(v.Root, ProjectsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		slug := strings.TrimSuffix(e.Name(), ".md")
		if !SlugRe.MatchString(slug) {
			continue
		}
		raw, err := readHead(filepath.Join(dir, e.Name()), 4096)
		if err != nil {
			continue
		}
		fm, _, ok := splitFrontMatter(raw)
		if !ok {
			continue
		}
		kv := parseFM(fm)
		if kv["kind"] == Kind && (status == "" || kv["coding_status"] == status) {
			out = append(out, slug)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Exists reports whether a project file with that slug exists.
func (v *Vault) Exists(slug string) bool {
	path, err := v.masterPath(slug)
	if err != nil {
		return false
	}
	_, err = os.Lstat(path)
	return err == nil
}

// Load reads and parses a coding project.
func (v *Vault) Load(slug string) (*Project, error) {
	path, err := v.masterPath(slug)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fmText, body, ok := splitFrontMatter(string(b))
	if !ok {
		return nil, fmt.Errorf("project %s has no front matter", slug)
	}
	kv := parseFM(fmText)
	if kv["kind"] != Kind {
		return nil, fmt.Errorf("%w: %s", ErrNotCoding, slug)
	}
	p := &Project{Slug: slug, FM: kv, Status: kv["coding_status"], Repo: kv["repo"], Base: kv["base"],
		Branch: kv["branch"], Model: kv["model"], Effort: kv["effort"]}
	p.BudgetUSD, _ = strconv.ParseFloat(kv["budget_usd"], 64)
	p.SpendUSD, _ = strconv.ParseFloat(kv["spend_usd"], 64)
	p.TimeLimitMin, _ = strconv.Atoi(kv["time_limit_min"])
	p.ThreadBudgetUSD, _ = strconv.ParseFloat(kv["thread_budget_usd"], 64)
	p.Runs, _ = strconv.Atoi(kv["runs"])
	p.AutoRuns, _ = strconv.Atoi(kv["auto_runs"])
	p.Title = firstH1(body)
	if p.Title == "" {
		p.Title = slug
	}
	p.Request = requestSection(body)
	return p, nil
}

// NewProject is what Create needs; the caller has validated it against
// the repository allowlist and the limits.
type NewProject struct {
	Title        string
	Request      string
	Repo         string
	Base         string
	Model        string
	Effort       string // written when set
	Source       string // "form" or "file"; goes into the Log, the prompt never does
	BudgetUSD    float64
	TimeLimitMin int
	// ThreadBudgetUSD is written when set; without it the runner's
	// default applies.
	ThreadBudgetUSD float64
}

// Create writes a new project file in `proposed`. It refuses an
// existing slug and an incomplete project.
func (v *Vault) Create(slug string, np NewProject) error {
	path, err := v.masterPath(slug)
	if err != nil {
		return err
	}
	if strings.TrimSpace(np.Title) == "" || strings.TrimSpace(np.Request) == "" || np.Repo == "" || np.Base == "" || np.Model == "" {
		return errors.New("title, request, repo, base and model are required")
	}
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	if _, err := os.Lstat(path); err == nil {
		return ErrExists
	}
	now := v.Now()
	source := np.Source
	if source == "" {
		source = "file"
	}
	lines := []string{
		"type: project",
		"kind: " + Kind,
		"coding_status: " + StatusProposed,
		"status: active",
		"created: " + now.Format(time.RFC3339),
		"repo: " + scalar(np.Repo),
		"base: " + scalar(np.Base),
		"budget_usd: " + strconv.FormatFloat(np.BudgetUSD, 'f', -1, 64),
	}
	if np.ThreadBudgetUSD > 0 {
		lines = append(lines, "thread_budget_usd: "+strconv.FormatFloat(np.ThreadBudgetUSD, 'f', -1, 64))
	}
	lines = append(lines,
		"spend_usd: 0",
		"time_limit_min: "+strconv.Itoa(np.TimeLimitMin),
		"model: "+scalar(np.Model),
	)
	if np.Effort != "" {
		lines = append(lines, "effort: "+scalar(np.Effort))
	}
	lines = append(lines,
		"tags:",
		"  - project",
		"  - coding",
	)
	fm := strings.Join(lines, "\n")
	body := "# " + oneLine(np.Title) + "\n\n## Request\n\n" + strings.TrimSpace(np.Request) + "\n\n## Log\n\n- " + LogLine(now, StatusProposed+" · "+source) + "\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicWrite(path, "---\n"+fm+"\n---\n\n"+body)
}

// Transition moves a project from one state to another, sets the coarse
// status to match, adds fields (never the two states themselves) and
// appends a Log bullet "<to>" or "<to> · <note>". ErrState when the
// project is not in `from`; ErrTransition when the edge does not exist.
func (v *Vault) Transition(slug, from, to string, fields map[string]string, note string) error {
	if !Known(from) || !Known(to) || !CanTransition(from, to) {
		return fmt.Errorf("%w: %s → %s", ErrTransition, from, to)
	}
	all := map[string]string{}
	for k, val := range fields {
		if k == "coding_status" || k == "status" {
			continue
		}
		all[k] = val
	}
	all["coding_status"] = to
	all["status"] = CoarseStatus(to)
	text := to
	if note != "" {
		text += " · " + note
	}
	return v.apply(slug, func(kv map[string]string) error {
		if kv["coding_status"] != from {
			return fmt.Errorf("%w: %s is %q, expected %q", ErrState, slug, kv["coding_status"], from)
		}
		return nil
	}, all, text)
}

// SetFields updates scalar front-matter keys in place (adding any that
// are missing) and optionally appends a Log bullet. Values are written
// verbatim; callers pass already-formatted scalars. The two state keys
// are refused: states change through Transition only.
func (v *Vault) SetFields(slug string, fields map[string]string, note string) error {
	if _, ok := fields["coding_status"]; ok {
		return fmt.Errorf("%w: coding_status changes through Transition", ErrTransition)
	}
	if _, ok := fields["status"]; ok {
		return fmt.Errorf("%w: status changes through Transition", ErrTransition)
	}
	return v.apply(slug, nil, fields, note)
}

// apply is the one writer of master files: lock, read, check, set the
// fields in a stable order, append the bullet, write atomically.
func (v *Vault) apply(slug string, check func(kv map[string]string) error, fields map[string]string, note string) error {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	return v.applyLocked(slug, check, nil, fields, note)
}

// applyLocked is apply for a caller that holds the project's lock. edit,
// when set, may change the body (after the check, before the bullet).
func (v *Vault) applyLocked(slug string, check func(kv map[string]string) error, edit func(body string) (string, error), fields map[string]string, note string) error {
	path, err := v.masterPath(slug)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmText, body, ok := splitFrontMatter(string(b))
	if !ok {
		return fmt.Errorf("project %s has no front matter", slug)
	}
	kv := parseFM(fmText)
	if kv["kind"] != Kind {
		return fmt.Errorf("%w: %s", ErrNotCoding, slug)
	}
	if check != nil {
		if err := check(kv); err != nil {
			return err
		}
	}
	if edit != nil {
		if body, err = edit(body); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmText = setFM(fmText, k, fields[k])
	}
	if note != "" {
		bullet := "- " + LogLine(v.Now(), note) + "\n"
		if !strings.Contains(body, "\n## Log") && !strings.HasPrefix(body, "## Log") {
			body = strings.TrimRight(body, "\n") + "\n\n## Log\n\n" + bullet
		} else {
			body = strings.TrimRight(body, "\n") + "\n" + bullet
		}
	}
	return atomicWrite(path, "---\n"+fmText+"\n---\n"+body)
}

// WriteCodingFile writes rel (e.g. "summary.md") under
// 04_Projects/<slug>/coding/, refusing anything that would escape it.
// Returns the vault-relative path written.
func (v *Vault) WriteCodingFile(slug, rel, content string) (string, error) {
	clean, err := v.codingPath(slug, rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return "", err
	}
	if err := atomicWrite(clean, content); err != nil {
		return "", err
	}
	relOut, _ := filepath.Rel(v.Root, clean)
	return filepath.ToSlash(relOut), nil
}

// AppendCodingFile adds text to the end of rel under the project's coding
// subtree, creating it with header first when it doesn't exist. It holds
// the project's lock, so the runner and the API never interleave.
func (v *Vault) AppendCodingFile(slug, rel, header, text string) error {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	return v.appendLocked(slug, rel, header, text)
}

// Reply is the operator's message on their turn, in one step under the
// project's lock: the project must be in a your-turn state (ErrState
// otherwise, and nothing is written); entry is appended to the thread
// file (created with header), and the project moves to approved with
// fields and a Log bullet. It returns the state the reply moved it from.
func (v *Vault) Reply(slug, header, entry string, fields map[string]string, note string) (string, error) {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	path, err := v.masterPath(slug)
	if err != nil {
		return "", err
	}
	raw, err := readHead(path, 1<<20)
	if err != nil {
		return "", err
	}
	fm, _, ok := splitFrontMatter(raw)
	if !ok {
		return "", fmt.Errorf("project %s has no front matter", slug)
	}
	kv := parseFM(fm)
	from := kv["coding_status"]
	if kv["kind"] != Kind {
		return "", fmt.Errorf("%w: %s", ErrNotCoding, slug)
	}
	if !YourTurn(from) {
		return from, fmt.Errorf("%w: %s is %q, not the operator's turn", ErrState, slug, from)
	}
	if err := v.appendLocked(slug, "thread.md", header, entry); err != nil {
		return from, err
	}
	all := map[string]string{}
	for k, val := range fields {
		if k != "coding_status" && k != "status" {
			all[k] = val
		}
	}
	all["coding_status"], all["status"] = StatusApproved, CoarseStatus(StatusApproved)
	text := StatusApproved
	if note != "" {
		text += " · " + note
	}
	return from, v.applyLocked(slug, func(kv map[string]string) error {
		if kv["coding_status"] != from {
			return fmt.Errorf("%w: %s changed under the reply", ErrState, slug)
		}
		return nil
	}, nil, all, text)
}

// SetRunSettings sets the model and effort the next run uses ("" effort:
// the engine's default). Only before approval or on the operator's turn;
// ErrState while a run is queued or on, and nothing is written. The
// caller has checked both against the settings.
func (v *Vault) SetRunSettings(slug, model, effort string) error {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	shown := effort
	if shown == "" {
		shown = "default"
	}
	return v.applyLocked(slug, func(kv map[string]string) error {
		if st := kv["coding_status"]; st != StatusProposed && !YourTurn(st) {
			return fmt.Errorf("%w: %s is %q; the model and effort change before approval or on the operator's turn", ErrState, slug, st)
		}
		return nil
	}, nil, map[string]string{"model": scalar(model), "effort": scalar(effort)}, "run settings · model "+model+", effort "+shown)
}

// SetRequest replaces the brief (the ## Request section) while the project
// is proposed; from approval on it is the record of what ran (ErrState).
// The caller has validated the text.
func (v *Vault) SetRequest(slug, request string) error {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	return v.applyLocked(slug, func(kv map[string]string) error {
		if kv["coding_status"] != StatusProposed {
			return fmt.Errorf("%w: %s is %q, not proposed", ErrState, slug, kv["coding_status"])
		}
		return nil
	}, func(body string) (string, error) {
		return replaceRequest(body, request)
	}, nil, "request edited")
}

func (v *Vault) appendLocked(slug, rel, header, text string) error {
	path, err := v.codingPath(slug, rel)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", rel)
	}
	old, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		old = []byte(header)
	case err != nil:
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicWrite(path, string(old)+text)
}

// ReadCodingFile reads a regular file under the project's coding subtree.
func (v *Vault) ReadCodingFile(slug, rel string) (string, error) {
	path, err := v.codingPath(slug, rel)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", rel)
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

// codingPath resolves rel under 04_Projects/<slug>/coding/, refusing
// anything that would escape it.
func (v *Vault) codingPath(slug, rel string) (string, error) {
	if !SlugRe.MatchString(slug) {
		return "", fmt.Errorf("invalid slug %q", slug)
	}
	base := filepath.Join(v.Root, ProjectsDir, slug, "coding")
	clean := filepath.Clean(filepath.Join(base, rel))
	if !strings.HasPrefix(clean, base+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes the coding dir", rel)
	}
	return clean, nil
}

func (v *Vault) masterPath(slug string) (string, error) {
	if !SlugRe.MatchString(slug) {
		return "", fmt.Errorf("invalid slug %q", slug)
	}
	return filepath.Join(v.Root, ProjectsDir, slug+".md"), nil
}

// LogLine renders a Log bullet's text: "**<time>** — coder: <text>".
// The caller prefixes "- ". Text is metadata only by contract.
func LogLine(at time.Time, text string) string {
	return "**" + at.UTC().Format(time.RFC3339) + "** — coder: " + strings.ReplaceAll(text, "\n", " ")
}

// ParseFrontMatter splits a Markdown file into its scalar front-matter
// values and body. ok is false when there's no front matter.
func ParseFrontMatter(s string) (map[string]string, string, bool) {
	fm, body, ok := splitFrontMatter(s)
	if !ok {
		return nil, s, false
	}
	return parseFM(fm), body, true
}

// Quote renders s as a double-quoted YAML scalar.
func Quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", " ")
	return `"` + s + `"`
}

// ── helpers ───────────────────────────────────────────────────────

var plainScalar = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// scalar writes s bare when it is a plain token and quoted otherwise.
func scalar(s string) string {
	if plainScalar.MatchString(s) {
		return s
	}
	return Quote(s)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
}

func atomicWrite(path, content string) error {
	tmp := path + ".tmp-coder"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readHead(path string, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, n)
	k, _ := f.Read(buf)
	return string(buf[:k]), nil
}

// splitFrontMatter returns (frontMatterText, body, ok). The front
// matter text excludes the --- fences.
func splitFrontMatter(s string) (string, string, bool) {
	if !strings.HasPrefix(s, "---\n") {
		return "", s, false
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", s, false
	}
	fm := rest[:end]
	body := rest[end+4:]
	body = strings.TrimPrefix(body, "\n")
	return fm, body, true
}

// parseFM reads top-level `key: value` scalars (indented lines and
// list items are skipped), stripping surrounding double quotes and
// unescaping \" and \\.
func parseFM(fm string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(fm, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '-' || line[0] == '#' {
			continue
		}
		i := strings.Index(line, ":")
		if i <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:i])
		val := strings.TrimSpace(line[i+1:])
		out[k] = unquote(val)
	}
	return out
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
		v = strings.ReplaceAll(v, `\"`, `"`)
		v = strings.ReplaceAll(v, `\\`, `\`)
	}
	return v
}

func setFM(fm, key, value string) string {
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(key) + `:.*$`)
	line := key + ": " + value
	if re.MatchString(fm) {
		return re.ReplaceAllLiteralString(fm, line)
	}
	return strings.TrimRight(fm, "\n") + "\n" + line
}

func firstH1(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(line[2:])
		}
	}
	return ""
}

// replaceRequest puts request between the "## Request" heading and the
// "## Log" heading.
func replaceRequest(body, request string) (string, error) {
	lines := strings.Split(body, "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if start < 0 && t == "## Request" {
			start = i
			continue
		}
		if start >= 0 && t == "## Log" {
			end = i
			break
		}
	}
	if start < 0 {
		return "", errors.New("the project has no ## Request section")
	}
	out := append([]string{}, lines[:start+1]...)
	out = append(out, "", strings.TrimSpace(request), "")
	return strings.Join(append(out, lines[end:]...), "\n"), nil
}

// requestSection returns the text after the "## Request" heading up to
// the "## Log" heading (or the end). Only the Log ends it, so a prompt
// may carry headings of its own.
func requestSection(body string) string {
	lines := strings.Split(body, "\n")
	var out []string
	in := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !in {
			if trimmed == "## Request" {
				in = true
			}
			continue
		}
		if trimmed == "## Log" {
			break
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
