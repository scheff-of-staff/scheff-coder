package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Run states, as the service sees them.
const (
	StateCloning  = "cloning"
	StateWorking  = "working"
	StateChecking = "checking"
	StateFinished = "finished"
)

// Why a run finished.
const (
	ReasonDone    = "done"    // the engine finished on its own
	ReasonBudget  = "budget"  // the gateway refused: the key's budget is spent
	ReasonTime    = "time"    // the sandbox's hard stop
	ReasonTurns   = "turns"   // the engine's turn cap
	ReasonStopped = "stopped" // the service asked
	ReasonError   = "error"   // the clone, the engine or the bundle failed
)

var (
	ErrInvalid  = errors.New("invalid run")
	ErrExists   = errors.New("a run with this slug exists")
	ErrFull     = errors.New("no free slot")
	ErrNotFound = errors.New("no such run")
	ErrState    = errors.New("the run's state does not allow this")
	ErrNoBundle = errors.New("the run produced no commits")
	ErrTooLarge = errors.New("the repository is larger than the sandbox accepts")
)

// DefaultMaxSource is the largest source bundle the sandbox takes unless
// told otherwise.
const DefaultMaxSource = 1 << 30

// Manager holds the sandbox's runs: at most MaxRuns at once, each in its
// own workspace folder, each finished run kept until the service deletes
// it.
type Manager struct {
	Engine       Engine
	Work         Workspace
	MaxRuns      int
	CheckTimeout time.Duration // per check command
	Transcripts  string        // folder for the engine's full stream; empty keeps none
	// MaxSourceBytes is the largest repository bundle the service may
	// upload; DefaultMaxSource when 0.
	MaxSourceBytes int64
	Logger         *slog.Logger
	Now            func() time.Time
	// TimeUnit is the unit of a run's time limit: a minute, unless a test
	// shortens it.
	TimeUnit time.Duration

	mu   sync.Mutex
	runs map[string]*Run
}

// Run is one task in flight or finished.
type Run struct {
	mu       sync.Mutex
	spec     RunSpec
	state    string
	reason   string
	err      string
	started  time.Time
	finished time.Time
	prepared Prepared
	parser   *Parser
	bundle   *Bundle
	checks   []Check
	passed   *bool
	cancel   context.CancelFunc
	done     chan struct{}
}

// Status is a run as the API reports it: the spec without its prompt and
// key, the state, the engine's summary, the bundle and the checks. The
// engine's final message is included once the run has finished.
type Status struct {
	Slug          string     `json:"slug"`
	Repo          string     `json:"repo"`
	Base          string     `json:"base"`
	Branch        string     `json:"branch"`
	Title         string     `json:"title,omitempty"`
	Model         string     `json:"model"`
	MaxTurns      int        `json:"max_turns"`
	TimeLimitMin  int        `json:"time_limit_min"`
	BudgetUSD     float64    `json:"budget_usd"`
	Check         []string   `json:"check"`
	PromptVersion string     `json:"prompt_version"`
	State         string     `json:"state"`
	StopReason    string     `json:"stop_reason,omitempty"`
	Error         string     `json:"error,omitempty"`
	Started       time.Time  `json:"started"`
	Finished      *time.Time `json:"finished,omitempty"`
	ElapsedMs     int64      `json:"elapsed_ms"`
	BaseSHA       string     `json:"base_sha,omitempty"`
	Engine        *Summary   `json:"engine,omitempty"`
	Bundle        *Bundle    `json:"bundle,omitempty"`
	Checks        []Check    `json:"checks,omitempty"`
	ChecksPassed  *bool      `json:"checks_passed,omitempty"`
	FinalText     string     `json:"final_text,omitempty"`
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) log() *slog.Logger {
	if m.Logger != nil {
		return m.Logger
	}
	return slog.Default()
}

func (m *Manager) unit() time.Duration {
	if m.TimeUnit > 0 {
		return m.TimeUnit
	}
	return time.Minute
}

func (m *Manager) checkTimeout() time.Duration {
	if m.CheckTimeout > 0 {
		return m.CheckTimeout
	}
	return 10 * time.Minute
}

func (m *Manager) maxSource() int64 {
	if m.MaxSourceBytes > 0 {
		return m.MaxSourceBytes
	}
	return DefaultMaxSource
}

// PutSource stores the repository the service fetched for slug's next
// run. The sandbox clones only what it is handed this way: it never
// reaches GitHub, so no credential is needed in it. Refused while a run
// with the slug exists.
func (m *Manager) PutSource(slug string, body io.Reader) (int64, error) {
	m.mu.Lock()
	_, exists := m.runs[slug]
	m.mu.Unlock()
	if exists {
		return 0, ErrExists
	}
	return m.Work.PutSource(slug, body, m.maxSource())
}

// Start validates the spec, claims a slot and begins the run in the
// background. The run's source must have been uploaded (PutSource).
func (m *Manager) Start(spec RunSpec) (Status, error) {
	if err := spec.Validate(); err != nil {
		return Status{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs == nil {
		m.runs = map[string]*Run{}
	}
	if _, ok := m.runs[spec.Slug]; ok {
		return Status{}, ErrExists
	}
	maxRuns := m.MaxRuns
	if maxRuns <= 0 {
		maxRuns = 1
	}
	if m.activeLocked() >= maxRuns {
		return Status{}, ErrFull
	}
	if _, err := os.Stat(m.Work.SourcePath(spec.Slug)); err != nil {
		return Status{}, fmt.Errorf("%w: no source for this run: the service uploads the repository first", ErrInvalid)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Run{spec: spec, state: StateCloning, started: m.now(), parser: NewParser(), cancel: cancel, done: make(chan struct{})}
	m.runs[spec.Slug] = r
	go m.run(ctx, r)
	return r.status(m.now()), nil
}

// Status reports a run.
func (m *Manager) Status(slug string) (Status, error) {
	r, err := m.get(slug)
	if err != nil {
		return Status{}, err
	}
	return r.status(m.now()), nil
}

// Running counts the runs that have not finished.
func (m *Manager) Running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked()
}

// Stop ends a run's engine; its commits so far are still bundled.
func (m *Manager) Stop(slug string) error {
	r, err := m.get(slug)
	if err != nil {
		return err
	}
	r.mu.Lock()
	finished := r.state == StateFinished
	r.mu.Unlock()
	if finished {
		return ErrState
	}
	r.cancel()
	return nil
}

// BundlePath is the finished run's bundle file.
func (m *Manager) BundlePath(slug string) (string, error) {
	r, err := m.get(slug)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != StateFinished {
		return "", ErrState
	}
	if r.bundle == nil || r.bundle.Commits == 0 || r.bundle.Path == "" {
		return "", ErrNoBundle
	}
	return r.bundle.Path, nil
}

// Delete forgets a finished run and wipes its folder, and drops a source
// uploaded for a run that never started.
func (m *Manager) Delete(slug string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[slug]
	if !ok {
		if !slugRe.MatchString(slug) {
			return ErrNotFound
		}
		switch err := os.Remove(m.Work.SourcePath(slug)); {
		case err == nil:
			return nil
		case os.IsNotExist(err):
			return ErrNotFound
		default:
			return err
		}
	}
	r.mu.Lock()
	finished := r.state == StateFinished
	r.mu.Unlock()
	if !finished {
		return ErrState
	}
	if err := m.Work.Wipe(slug); err != nil {
		return err
	}
	delete(m.runs, slug)
	return nil
}

// Shutdown stops every run and waits for them, up to the context.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	var active []*Run
	for _, r := range m.runs {
		r.mu.Lock()
		if r.state != StateFinished {
			active = append(active, r)
		}
		r.mu.Unlock()
	}
	m.mu.Unlock()
	for _, r := range active {
		r.cancel()
	}
	for _, r := range active {
		select {
		case <-r.done:
		case <-ctx.Done():
			return
		}
	}
}

func (m *Manager) get(slug string) (*Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[slug]
	if !ok {
		return nil, ErrNotFound
	}
	return r, nil
}

func (m *Manager) activeLocked() int {
	n := 0
	for _, r := range m.runs {
		r.mu.Lock()
		if r.state != StateFinished {
			n++
		}
		r.mu.Unlock()
	}
	return n
}

func (r *Run) set(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

func (r *Run) status(now time.Time) Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := Status{Slug: r.spec.Slug, Repo: r.spec.Repo, Base: r.spec.Base, Branch: r.spec.Branch, Title: r.spec.Title, Model: r.spec.Model,
		MaxTurns: r.spec.MaxTurns, TimeLimitMin: r.spec.TimeLimitMin, BudgetUSD: r.spec.BudgetUSD, Check: append([]string(nil), r.spec.Check...),
		PromptVersion: PromptVersion, State: r.state, StopReason: r.reason, Error: r.err, Started: r.started, BaseSHA: r.prepared.BaseSHA}
	end := now
	if !r.finished.IsZero() {
		f := r.finished
		st.Finished, end = &f, f
	}
	st.ElapsedMs = end.Sub(r.started).Milliseconds()
	if r.prepared.RepoDir != "" { // the clone succeeded, so the engine was started
		s := r.parser.Summary()
		st.Engine = &s
		if r.state == StateFinished {
			st.FinalText = s.FinalText
		}
	}
	if r.bundle != nil {
		b := *r.bundle
		b.Files = append([]string(nil), b.Files...)
		st.Bundle = &b
	}
	st.Checks = append([]Check(nil), r.checks...)
	if r.passed != nil {
		p := *r.passed
		st.ChecksPassed = &p
	}
	return st
}

// run is a run's whole life: clone, engine, bundle, checks. Whatever
// stops the engine, the commits made so far are gathered, so a stop or a
// time limit loses nothing that was committed.
func (m *Manager) run(ctx context.Context, r *Run) {
	defer close(r.done)
	defer r.cancel()
	slug := r.spec.Slug
	log := m.log().With("slug", slug, "repo", r.spec.Repo)
	log.Info("sandbox.start", "base", r.spec.Base, "continue", r.spec.Continue, "thread_bytes", len(r.spec.Thread), "guides", len(r.spec.Guides), "local_files", len(r.spec.Local), "model", r.spec.Model,
		"time_limit_min", r.spec.TimeLimitMin, "max_turns", r.spec.MaxTurns)
	home := m.Work.HomeDir(slug)
	gitEnv := GitEnv(m.Engine, home)
	source := m.Work.SourcePath(slug)
	var prep Prepared
	var err error
	if r.spec.Continue {
		prep, err = m.Work.Continue(ctx, slug, source, r.spec.Branch, gitEnv)
	} else {
		prep, err = m.Work.Prepare(ctx, slug, source, r.spec.Base, r.spec.Branch, gitEnv)
	}
	if rerr := os.Remove(source); rerr != nil && !os.IsNotExist(rerr) {
		log.Warn("sandbox.source_remove", "err", rerr.Error())
	}
	if err != nil {
		if ctx.Err() != nil { // stopped while cloning
			m.finish(r, ReasonStopped, "")
			return
		}
		m.finish(r, ReasonError, "clone: "+err.Error())
		return
	}
	if err := m.Work.PlaceLocal(ctx, slug, r.spec.Local, gitEnv); err != nil {
		m.finish(r, ReasonError, err.Error())
		return
	}
	r.set(func() { r.prepared = prep; r.state = StateWorking })
	reason, engErr := m.engine(ctx, r, prep)
	r.set(func() { r.state = StateChecking })
	errText := ""
	if engErr != nil {
		errText = engErr.Error()
	}
	bctx, bcancel := context.WithTimeout(context.Background(), 5*time.Minute)
	b, berr := m.Work.Bundle(bctx, slug, prep.BaseSHA, r.spec.Branch, gitEnv)
	bcancel()
	if berr != nil {
		reason = ReasonError
		errText = join(errText, "bundle: "+berr.Error())
	} else {
		r.set(func() { r.bundle = &b })
	}
	if berr == nil && b.Commits > 0 && reason != ReasonStopped && reason != ReasonError {
		checks, passed := m.Work.RunChecks(ctx, slug, r.spec.Check, gitEnv, m.checkTimeout())
		r.set(func() { r.checks = checks; r.passed = &passed })
	}
	m.finish(r, reason, errText)
}

func (m *Manager) finish(r *Run, reason, errText string) {
	now := m.now()
	r.set(func() { r.state = StateFinished; r.reason = reason; r.err = errText; r.finished = now })
	st := r.status(now)
	attrs := []any{"slug", st.Slug, "reason", reason, "elapsed_ms", st.ElapsedMs}
	if errText != "" {
		attrs = append(attrs, "error", cut(errText, 200))
	}
	if st.Engine != nil && st.Engine.Result != nil {
		attrs = append(attrs, "turns", st.Engine.Result.Turns, "cost_usd", st.Engine.Result.CostUSD, "denied", len(st.Engine.Denied))
	}
	if st.Bundle != nil {
		attrs = append(attrs, "commits", st.Bundle.Commits, "files", len(st.Bundle.Files))
	}
	if st.ChecksPassed != nil {
		attrs = append(attrs, "checks_passed", *st.ChecksPassed)
	}
	m.log().Info("sandbox.end", attrs...)
}

// engine runs the engine in the clone under the run's time limit and reads
// its stream. It returns why the engine stopped.
func (m *Manager) engine(ctx context.Context, r *Run, prep Prepared) (string, error) {
	spec := r.spec
	ectx, cancel := context.WithTimeout(ctx, time.Duration(spec.TimeLimitMin)*m.unit())
	defer cancel()
	cmd := exec.CommandContext(ectx, m.Engine.Binary, Args(spec, prep.RepoDir)...)
	cmd.Dir = prep.RepoDir
	cmd.Env = Env(m.Engine, spec, prep.HomeDir)
	groupKill(cmd)
	stderr := &tail{limit: 4000}
	cmd.Stderr = stderr
	var transcript *os.File
	if m.Transcripts != "" {
		f, err := m.openTranscript(spec.Slug)
		if err != nil {
			m.log().Warn("sandbox.transcript_unavailable", "slug", spec.Slug, "error", err.Error())
		} else {
			transcript = f
			defer f.Close()
		}
	}
	lines := &lineWriter{max: 16 << 20, fn: func(line string) {
		r.parser.Line(line)
		if transcript != nil {
			transcript.WriteString(line + "\n") //nolint:errcheck // a transcript is a convenience
		}
	}}
	cmd.Stdout = lines
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil { // stopped after the run turned working, before the engine started
			return ReasonStopped, nil
		}
		return ReasonError, fmt.Errorf("engine: %w", err)
	}
	waitErr := cmd.Wait()
	lines.Flush()
	r.parser.Stderr(stderr.String())
	stopped := ctx.Err() != nil
	timedOut := !stopped && ectx.Err() == context.DeadlineExceeded
	reason := stopReason(r.parser.Summary(), timedOut, stopped)
	if reason != ReasonError {
		return reason, nil
	}
	if waitErr != nil {
		return reason, fmt.Errorf("engine: %v", waitErr)
	}
	return reason, errors.New("engine: ended without a usable result")
}

// stopReason reads why the engine stopped: the sandbox's own reasons
// first, then the gateway's refusal, then the engine's result.
func stopReason(s Summary, timedOut, stopped bool) string {
	switch {
	case stopped:
		return ReasonStopped
	case timedOut:
		return ReasonTime
	case s.BudgetHit != nil:
		return ReasonBudget
	case s.Result != nil && s.Result.Subtype == "error_max_turns":
		return ReasonTurns
	case s.Result != nil && s.Result.Subtype == "success" && !s.Result.IsError:
		return ReasonDone
	default:
		return ReasonError
	}
}

func (m *Manager) openTranscript(slug string) (*os.File, error) {
	if err := os.MkdirAll(m.Transcripts, 0o700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s-%s.jsonl", slug, m.now().UTC().Format("20060102T150405Z"))
	return os.OpenFile(filepath.Join(m.Transcripts, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
}

// groupKill makes a command its own process group and, when its context
// ends, kills the whole group: the engine's shells and the checks' children
// die with their parent instead of lingering with the pipes open.
func groupKill(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
}

// lineWriter hands complete lines to fn. A line longer than max is passed
// on as it stands (it will count as unparsed) rather than held forever.
type lineWriter struct {
	buf []byte
	max int
	fn  func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.fn(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > w.max {
		w.fn(string(w.buf))
		w.buf = nil
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	if len(bytes.TrimSpace(w.buf)) > 0 {
		w.fn(string(w.buf))
	}
	w.buf = nil
}

// tail keeps the last limit bytes written to it.
type tail struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.limit:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}
