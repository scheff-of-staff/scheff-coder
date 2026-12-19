// Package runner works one run of an approved coding project's thread:
// the source fetched with a read-only token and handed to the sandbox as a
// bundle (the base, or the thread's pushed branch), a gateway key with the
// run's budget (never more than the thread has left), the run on the
// sandbox, the bundle fetched and checked, the branch pushed, the
// draft pull request opened or commented on, the answer added to the
// thread, and the next state: the operator's turn (review,
// awaiting-input, blocked), approved again for an automatic run, or
// failed. It is the queue's Runner.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/bundle"
	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/guides"
	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandboxclient"
	"github.com/scheff-of-staff/scheff-coder/internal/thread"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

const (
	keyLifeMarginMin = 15               // the key outlives the time limit by this much: the checks, the spend read
	spendStep        = 6 * time.Second  // between spend reads: the gateway writes spend in batches
	spendSettle      = 15 * time.Second // the figure must hold this long before it's taken
	afterStopGrace   = 10 * time.Minute // how long a stopped run may take to finish before the service gives up
)

// Runner holds what a run needs.
type Runner struct {
	Vault   *vaultfs.Vault
	Config  *config.Config
	LiteLLM *litellm.Client
	Sandbox *sandboxclient.Client
	GitHub  *github.App

	Work      string   // the service's scratch folder: bundles and clones, removed after each run
	GitEnv    []string // the service's git environment
	CloneHost string   // where the service clones from; default https://github.com
	PushHost  string   // where it pushes to; default CloneHost

	PollInterval time.Duration // between sandbox status reads; default 5 s
	Margin       time.Duration // past the time limit before the service stops the run; default 5 min
	TimeUnit     time.Duration // the time limit's unit: a minute, unless a test shortens it
	SpendWait    time.Duration // how long to wait for the gateway's spend to settle; 0 reads once (the service sets 60 s)
	SpendStep    time.Duration // between reads; default 6 s
	SpendSettle  time.Duration // how long a figure must hold before it's taken; default 15 s

	Logger *slog.Logger
	Now    func() time.Time
}

// run is one project's state as the runner carries it.
type run struct {
	slug, runID, title, prompt, repo, base, branch, model string
	check, allow                                          []string
	budget                                                float64
	timeLimit                                             int
	started                                               time.Time
	state                                                 string // the vault state the runner believes the project is in

	// The thread (C3): its budget and what it had spent before this run,
	// this run's number, the automatic runs since the operator wrote, the
	// pull request it already has, and whether the branch is pushed.
	threadBudget, spentBefore float64
	runNo, autoRuns           int
	prNumber                  int
	prURL                     string
	prPlain                   bool // the thread's pull request isn't a draft: the repository has none
	continued                 bool
	approvedAt                string

	// The operator's texts (C5): the overall guide and the project's
	// CLAUDE.md from the base branch (sendGuide), and the prompt files.
	sendGuide bool
	guides    []sandbox.File
	local     []sandbox.File
}

// Run works one approved project: one run of its thread. It returns an
// error only when the project could not be read or was not approved;
// every other outcome is recorded in the vault (the operator's turn, the
// next automatic run, or failed) and returns nil.
func (r *Runner) Run(ctx context.Context, slug string) error {
	p, err := r.Vault.Load(slug)
	if err != nil {
		return err
	}
	if p.Status != vaultfs.StatusApproved {
		return fmt.Errorf("%s is %s, not approved", slug, p.Status)
	}
	x := &run{slug: slug, state: vaultfs.StatusApproved, title: p.Title, prompt: p.Request, repo: p.Repo, model: p.Model, started: r.now()}
	x.runID = x.started.UTC().Format("20060102T150405Z")
	log := r.log().With("slug", slug, "run_id", x.runID)

	repo, ok := r.Config.Repo(p.Repo)
	if !ok {
		return r.fail(x, log, "repository is not in the allowlist: "+p.Repo)
	}
	x.check, x.allow = repo.Check, repo.Allow
	x.sendGuide = repo.SendsGuide()
	x.base = p.Base
	if x.base == "" {
		x.base = repo.Base
	}
	if !config.ValidBranch(x.base) || strings.HasPrefix(x.base, "coder/") {
		return r.fail(x, log, "base is not a branch the agent may start from")
	}
	x.branch = config.BranchFor(slug)
	if x.model == "" {
		x.model = r.Config.Model
	}
	x.budget = clampF(p.BudgetUSD, r.Config.DefaultBudgetUSD, r.Config.BudgetCeilingUSD)
	x.timeLimit = clampI(p.TimeLimitMin, r.Config.DefaultTimeLimitMin, r.Config.MaxTimeLimitMin)
	x.threadBudget = r.Config.ThreadBudget(p.ThreadBudgetUSD)
	x.spentBefore, x.runNo, x.autoRuns = p.SpendUSD, p.Runs+1, p.AutoRuns
	x.prNumber, _ = strconv.Atoi(p.FM["pr_number"])
	x.prURL = p.FM["pr_url"]
	x.prPlain = p.FM["pr_draft"] == "false"
	x.continued = p.FM["head"] != "" || x.prNumber > 0
	x.approvedAt = p.FM["approved_at"]
	if x.approvedAt == "" {
		x.approvedAt = p.FM["created"]
	}

	// 0. The thread's money: a spent thread stops before a key is made.
	remaining := x.threadBudget - x.spentBefore
	if remaining < config.MinRunUSD {
		note := fmt.Sprintf("the thread's budget is spent ($%s of $%s); raise it to go on", usd4(x.spentBefore), usd(x.threadBudget))
		log.Info("coder.thread_spent", "spend_usd", x.spentBefore, "thread_budget_usd", x.threadBudget)
		return r.transition(x, vaultfs.StatusBlocked, map[string]string{"blocked_reason": vaultfs.BlockedBudget, "your_turn_since": ts(r.now())}, "budget: "+note)
	}
	keyBudget := min(x.budget, remaining)
	threadText := r.threadForPrompt(slug, log)

	// 1. Preparing: the source, then the key. The source first, so a
	// repository that can't be fetched costs no key.
	if err := r.transition(x, vaultfs.StatusPreparing, map[string]string{"started": ts(x.started), "branch": x.branch, "run_id": x.runID,
		"budget_usd": usd(x.budget), "thread_budget_usd": usd(x.threadBudget), "time_limit_min": strconv.Itoa(x.timeLimit),
		"runs": strconv.Itoa(x.runNo)}, runLabel(x)); err != nil {
		return err
	}
	if err := r.readGuides(x, log); err != nil {
		return r.fail(x, log, err.Error())
	}
	if err := r.source(ctx, x, log); err != nil {
		return r.fail(x, log, err.Error())
	}
	key, err := r.LiteLLM.Generate(ctx, litellm.KeySpec{Alias: "coder-" + slug + "-" + x.runID, BudgetUSD: keyBudget,
		Duration: strconv.Itoa(x.timeLimit+keyLifeMarginMin) + "m", Models: []string{x.model}, Metadata: map[string]string{"slug": slug, "purpose": "scheff-coder"}})
	if err != nil {
		r.dropSource(ctx, slug, log)
		return r.fail(x, log, "gateway key: "+err.Error())
	}
	defer r.deleteKey(key.Key, log)

	// 2. The sandbox run: a thread's first run from the base, a later one
	// from the pushed branch, with the thread so far.
	spec := sandbox.RunSpec{Slug: slug, Repo: x.repo, Base: x.base, Branch: x.branch, Title: x.title, Prompt: x.prompt, Check: x.check, Allow: x.allow,
		Key: key.Key, Model: x.model, MaxTurns: r.Config.MaxTurns, TimeLimitMin: x.timeLimit, BudgetUSD: keyBudget,
		Continue: x.continued, Thread: threadText, Guides: x.guides, Local: x.local}
	if _, err := r.Sandbox.Start(ctx, spec); err != nil {
		r.dropSource(ctx, slug, log)
		return r.fail(x, log, "sandbox: "+err.Error())
	}
	if err := r.transition(x, vaultfs.StatusWorking, nil, "sandbox run started"); err != nil {
		return err
	}
	st, stoppedByService, err := r.wait(ctx, x, log)
	if err != nil {
		return r.fail(x, log, err.Error())
	}

	// 3. Collect: spend, the answer and its outcome, the bundle, the
	// sandbox's folder.
	rec := &record{slug: slug, runID: x.runID, title: x.title, repo: x.repo, base: x.base, branch: x.branch, status: st, reason: st.StopReason,
		runNo: x.runNo, autoRuns: x.autoRuns, told: toldList(x)}
	if stoppedByService {
		rec.reason = sandbox.ReasonTime
	}
	rec.answer = strings.TrimSpace(st.FinalText)
	if rec.reason == sandbox.ReasonDone {
		rec.ending, rec.answer, _ = thread.ParseOutcome(st.FinalText)
	}
	rec.spend, rec.spendSource = r.spend(ctx, key.Key, st)
	rec.remaining = x.threadBudget - x.spentBefore - rec.spend
	commits := 0
	if st.Bundle != nil {
		commits = st.Bundle.Commits
	}
	if commits > 0 {
		if err := os.MkdirAll(r.Work, 0o700); err != nil {
			return r.fail(x, log, "work folder: "+err.Error())
		}
		dst := filepath.Join(r.Work, slug+"-"+x.runID+".bundle")
		if err := r.Sandbox.Bundle(ctx, slug, dst); err != nil {
			return r.fail(x, log, "bundle download: "+err.Error())
		}
		defer os.Remove(dst)
		rtok, err := r.GitHub.ReadToken(ctx, x.repo)
		if err != nil {
			return r.fail(x, log, "github read token: "+err.Error())
		}
		applied, err := bundle.Apply(ctx, bundle.Opts{Dir: filepath.Join(r.Work, slug+"-"+x.runID), CloneURL: r.cloneURL(x.repo),
			Base: x.base, Branch: x.branch, Bundle: dst, Env: r.GitEnv, Continue: x.continued, AuthHeader: github.AuthHeader(rtok.Value)})
		if err != nil {
			if errors.Is(err, bundle.ErrBranchMoved) {
				return r.fail(x, log, "the branch gained commits while the run worked, so its own were not pushed; reply to run again from the branch as it is")
			}
			return r.fail(x, log, "bundle: "+err.Error())
		}
		defer applied.Cleanup()
		rec.applied = applied
	}
	r.discard(slug, log)

	// 4. Decide, push, open or comment on the pull request, record.
	final, blockedReason, note, push, openPR := decide(rec, r.Config)
	rec.state, rec.blockedReason, rec.note = final, blockedReason, note
	fields := map[string]string{"spend_usd": usd4(x.spentBefore + rec.spend), "commits": strconv.Itoa(rec.commits()),
		"files_changed": strconv.Itoa(len(rec.files())), "outcome": rec.entryOutcome()}
	rec.prNumber, rec.prURL, rec.prPlain = x.prNumber, x.prURL, x.prPlain
	if push {
		if err := r.transition(x, vaultfs.StatusPushing, nil, fmt.Sprintf("%d commits, %d files", rec.commits(), len(rec.files()))); err != nil {
			return err
		}
		tok, err := r.GitHub.InstallationToken(ctx, x.repo)
		if err != nil {
			return r.fail(x, log, "github token: "+err.Error())
		}
		if err := rec.applied.Push(ctx, r.pushURL(x.repo), github.AuthHeader(tok.Value)); err != nil {
			return r.fail(x, log, "push: "+err.Error())
		}
		rec.pushed = true
		fields["head"] = rec.applied.Head
		log.Info("coder.pushed", "branch", x.branch, "commits", rec.commits(), "files", len(rec.files()), "continued", x.continued)
		switch {
		case x.prNumber > 0:
			// The thread's pull request exists: this run's summary goes on it.
			if err := r.GitHub.Comment(ctx, tok.Value, x.repo, x.prNumber, rec.prComment()); err != nil {
				log.Warn("coder.pr_comment", "pr", x.prNumber, "err", err.Error())
			}
		case openPR:
			created, err := r.GitHub.CreateDraftPR(ctx, tok.Value, x.repo, github.PullRequest{Title: x.title, Head: x.branch, Base: x.base, Body: rec.prBody()})
			if err != nil {
				rec.finished = r.now()
				r.writeSummary(rec, log)
				r.appendAnswer(x, rec, log)
				return r.fail(x, log, "pull request (the branch is pushed): "+err.Error())
			}
			rec.prURL, rec.prNumber = created.URL, created.Number
			fields["pr_url"] = vaultfs.Quote(created.URL)
			fields["pr_number"] = strconv.Itoa(created.Number)
			if !created.Draft {
				rec.prPlain = true
				fields["pr_draft"] = "false"
				log.Info("coder.pr_not_draft", "pr", created.Number, "reason", "the repository has no draft pull requests")
			}
		}
	}
	rec.finished = r.now()
	fields["finished"] = ts(rec.finished)
	r.writeSummary(rec, log)
	r.appendAnswer(x, rec, log)
	logNote := ""
	switch final {
	case vaultfs.StatusApproved:
		fields["auto_runs"] = strconv.Itoa(x.autoRuns + 1)
		logNote = fmt.Sprintf("continuing automatically (%d of %d)", x.autoRuns+1, r.Config.MaxAutoRuns)
	case vaultfs.StatusReview:
		logNote = "the answer is in the thread"
		switch {
		case rec.prNumber > 0 && rec.prPlain:
			logNote = fmt.Sprintf("PR #%d, not a draft: the repository has no draft pull requests", rec.prNumber)
		case rec.prNumber > 0:
			logNote = fmt.Sprintf("draft PR #%d", rec.prNumber)
		}
	case vaultfs.StatusAwaiting:
		logNote = "a question for the operator"
	case vaultfs.StatusBlocked:
		fields["blocked_reason"] = blockedReason
		logNote = blockedReason
		if note != "" {
			logNote += ": " + note
		}
	}
	if vaultfs.YourTurn(final) {
		fields["your_turn_since"] = ts(rec.finished)
	}
	if err := r.transition(x, final, fields, logNote); err != nil {
		return err
	}
	log.Info("coder.run_end", "state", final, "blocked_reason", blockedReason, "outcome", rec.entryOutcome(), "run", x.runNo,
		"commits", rec.commits(), "files", len(rec.files()), "spend_usd", rec.spend, "pushed", rec.pushed, "pr", rec.prNumber,
		"elapsed_ms", rec.finished.Sub(x.started).Milliseconds())
	return nil
}

// source fetches the branch the run starts from (the base for a thread's
// first run, the thread's pushed branch for a later one) with a read-only
// token and uploads it to the sandbox as a bundle. The sandbox never
// reaches GitHub, so a private repository works and no credential enters
// it. A run left in the sandbox by an earlier service is discarded first.
func (r *Runner) source(ctx context.Context, x *run, log *slog.Logger) error {
	from := x.base
	if x.continued {
		from = x.branch
	}
	tok, err := r.GitHub.ReadToken(ctx, x.repo)
	if err != nil {
		return fmt.Errorf("github read token: %w", err)
	}
	dir := filepath.Join(r.Work, x.slug+"-"+x.runID+"-source")
	defer os.RemoveAll(dir)
	path, err := bundle.Fetch(ctx, bundle.FetchOpts{Dir: dir, CloneURL: r.cloneURL(x.repo), Branch: from,
		AuthHeader: github.AuthHeader(tok.Value), Env: r.GitEnv})
	if err != nil {
		return fmt.Errorf("fetch %s: %w", from, err)
	}
	// The project's guide, with the same token: CLAUDE.md as it is on the
	// base, which only the operator's merges change, even when the run
	// continues the thread's branch.
	if x.sendGuide {
		text, found, err := bundle.ReadBaseFile(ctx, bundle.FetchOpts{Dir: dir + "-guide", CloneURL: r.cloneURL(x.repo), Branch: x.base,
			AuthHeader: github.AuthHeader(tok.Value), Env: r.GitEnv}, "CLAUDE.md", sandbox.MaxGuide)
		if err != nil {
			return fmt.Errorf("the project's guide (CLAUDE.md on %s): %w", x.base, err)
		}
		if found && strings.TrimSpace(text) != "" {
			x.guides = append(x.guides, sandbox.File{Name: sandbox.GuideProject, Text: text})
		}
	}
	err = r.Sandbox.PutSource(ctx, x.slug, path)
	if errors.Is(err, sandboxclient.ErrExists) {
		log.Warn("coder.sandbox_stale_run")
		if derr := r.Sandbox.Delete(ctx, x.slug); derr == nil {
			err = r.Sandbox.PutSource(ctx, x.slug, path)
		}
	}
	if err != nil {
		return fmt.Errorf("sandbox: %w", err)
	}
	if st, err := os.Stat(path); err == nil {
		log.Info("coder.source", "from", from, "size_bytes", st.Size())
	}
	return nil
}

// ProjectGuide reads an allowlisted repository's CLAUDE.md as it is on
// base, with a read-only token of its own: what the next run would be
// sent, for the dashboard (GET /context). A missing file is not found.
func (r *Runner) ProjectGuide(ctx context.Context, repo, base string) (string, bool, error) {
	if _, ok := r.Config.Repo(repo); !ok {
		return "", false, errors.New("not on the allowlist")
	}
	tok, err := r.GitHub.ReadToken(ctx, repo)
	if err != nil {
		return "", false, fmt.Errorf("github read token: %w", err)
	}
	dir, err := os.MkdirTemp(r.Work, "guide-")
	if err != nil {
		if err := os.MkdirAll(r.Work, 0o700); err != nil {
			return "", false, err
		}
		if dir, err = os.MkdirTemp(r.Work, "guide-"); err != nil {
			return "", false, err
		}
	}
	defer os.RemoveAll(dir)
	return bundle.ReadBaseFile(ctx, bundle.FetchOpts{Dir: filepath.Join(dir, "g"), CloneURL: r.cloneURL(repo), Branch: base,
		AuthHeader: github.AuthHeader(tok.Value), Env: r.GitEnv}, "CLAUDE.md", sandbox.MaxGuide)
}

// readGuides reads the operator's overall guide and the repository's
// prompt files from the vault. Over the caps is the run's failure, before
// any key: the operator trims them on the coding page.
func (r *Runner) readGuides(x *run, log *slog.Logger) error {
	overall, err := guides.Overall(r.Vault.Root)
	if err != nil {
		return err
	}
	if overall != nil {
		x.guides = append(x.guides, *overall)
	}
	if x.local, err = guides.Local(r.Vault.Root, x.repo); err != nil {
		return err
	}
	bytes := 0
	for _, f := range x.local {
		bytes += len(f.Text)
	}
	log.Info("coder.guides", "overall", overall != nil, "send_project_guide", x.sendGuide, "local_files", len(x.local), "local_bytes", bytes)
	return nil
}

// dropSource removes a source uploaded for a run that didn't start.
func (r *Runner) dropSource(ctx context.Context, slug string, log *slog.Logger) {
	if err := r.Sandbox.Delete(ctx, slug); err != nil && !errors.Is(err, sandboxclient.ErrNotFound) {
		log.Warn("coder.source_drop", "err", err.Error())
	}
}

// runLabel is the preparing bullet's note: which run of the thread.
func runLabel(x *run) string {
	if x.continued {
		return fmt.Sprintf("run %d, from the thread's branch", x.runNo)
	}
	return fmt.Sprintf("run %d", x.runNo)
}

// threadForPrompt reads the thread file and renders what the run is sent;
// "" when there is none yet.
func (r *Runner) threadForPrompt(slug string, log *slog.Logger) string {
	doc, err := r.Vault.ReadCodingFile(slug, "thread.md")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Warn("coder.thread_read", "err", err.Error())
		}
		return ""
	}
	return thread.ForPrompt(thread.Parse(doc), sandbox.MaxThread)
}

// appendAnswer adds the run's answer to the thread file, starting the file
// with the brief when this is the thread's first entry from the agent.
func (r *Runner) appendAnswer(x *run, rec *record, log *slog.Logger) {
	var b strings.Builder
	if _, err := r.Vault.ReadCodingFile(x.slug, "thread.md"); errors.Is(err, os.ErrNotExist) {
		at, perr := time.Parse(time.RFC3339, x.approvedAt)
		if perr != nil {
			at = x.started
		}
		b.WriteString(thread.Entry{At: at, Who: thread.Operator, Brief: true, Text: x.prompt}.Markdown())
	}
	b.WriteString(thread.Entry{At: rec.finished, Who: thread.Agent, RunID: x.runID, Outcome: rec.entryOutcome(), Meta: rec.metaLine(), Text: rec.answer}.Markdown())
	if err := r.Vault.AppendCodingFile(x.slug, "thread.md", thread.Header(x.slug, x.title), b.String()); err != nil {
		log.Error("coder.thread_write", "err", err.Error())
	}
}

// decide maps what the sandbox reported, and the outcome the engine
// ended with, to the thread's next state: the state, the blocked reason,
// a note for the Log, whether to push and whether to open the pull
// request (when the thread has none yet).
//
// A run stopped by a limit or an error is blocked whatever it said. A run
// that finished: `question` waits for the operator; `continue` runs on
// automatically while the thread has money, automatic runs left and the
// run committed something; `done` (or no outcome line) is review when the
// checks pass or nothing changed, and blocked on failed checks otherwise.
// A diff that touches a deny path is never pushed.
func decide(rec *record, cfg *config.Config) (final, blockedReason, note string, push, openPR bool) {
	commits := rec.commits()
	checksPassed := rec.status.ChecksPassed != nil && *rec.status.ChecksPassed
	if commits > 0 {
		// .local/ is denied whatever the settings say: the operator's prompt
		// files never leave the sandbox.
		deny := append(append([]string(nil), cfg.DenyPaths...), config.LocalDeny)
		if err := rec.applied.Check(deny, cfg.MaxFilesChanged); err != nil {
			return vaultfs.StatusBlocked, vaultfs.BlockedUnsafe, strings.TrimPrefix(err.Error(), "unsafe: "), false, false
		}
	}
	if rec.reason != sandbox.ReasonDone {
		if commits == 0 {
			return vaultfs.StatusBlocked, blockedFor(rec.reason), "no commits", false, false
		}
		note = "the branch is pushed with " + strconv.Itoa(commits) + " commits"
		if len(rec.status.Checks) > 0 {
			note += "; " + rec.checksSummary()
		}
		return vaultfs.StatusBlocked, blockedFor(rec.reason), note, true, false
	}
	switch rec.ending {
	case thread.OutcomeQuestion:
		return vaultfs.StatusAwaiting, "", "", commits > 0, false
	case thread.OutcomeContinue:
		switch {
		case commits == 0:
			return vaultfs.StatusBlocked, vaultfs.BlockedAuto, "the run said continue but committed nothing", false, false
		case rec.autoRuns >= cfg.MaxAutoRuns:
			return vaultfs.StatusBlocked, vaultfs.BlockedAuto, fmt.Sprintf("%d automatic runs in a row; your turn", rec.autoRuns), true, false
		case rec.remaining < config.MinRunUSD:
			return vaultfs.StatusBlocked, vaultfs.BlockedBudget, "the thread's budget is spent; raise it to go on", true, false
		}
		return vaultfs.StatusApproved, "", "", true, false
	}
	switch {
	case commits == 0:
		return vaultfs.StatusReview, "", "", false, false
	case checksPassed:
		return vaultfs.StatusReview, "", "", true, true
	}
	return vaultfs.StatusBlocked, vaultfs.BlockedTests, rec.checksSummary() + "; the branch is pushed", true, false
}

// blockedFor maps a sandbox stop reason to a blocked reason.
func blockedFor(reason string) string {
	switch reason {
	case sandbox.ReasonBudget:
		return vaultfs.BlockedBudget
	case sandbox.ReasonTime:
		return vaultfs.BlockedTime
	case sandbox.ReasonTurns:
		return vaultfs.BlockedTurns
	case sandbox.ReasonStopped:
		return vaultfs.BlockedStopped
	}
	return vaultfs.BlockedError
}

// wait polls the sandbox until the run finishes. Past the time limit plus
// the margin it stops the run itself and keeps waiting for the bundle.
func (r *Runner) wait(ctx context.Context, x *run, log *slog.Logger) (sandbox.Status, bool, error) {
	deadline := x.started.Add(time.Duration(x.timeLimit)*r.unit() + r.margin())
	stopped := false
	var stoppedAt time.Time
	failures := 0
	t := time.NewTicker(r.poll())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return sandbox.Status{}, stopped, errors.New("the service stopped while the run was working; the sandbox run was left in place")
		case <-t.C:
		}
		st, err := r.Sandbox.Status(ctx, x.slug)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			failures++
			if failures >= 5 {
				return st, stopped, fmt.Errorf("sandbox: %v", err)
			}
			continue
		}
		failures = 0
		if st.State == sandbox.StateFinished {
			return st, stopped, nil
		}
		now := r.now()
		switch {
		case !stopped && now.After(deadline):
			stopped, stoppedAt = true, now
			log.Info("coder.time_limit", "state", st.State)
			if err := r.Sandbox.Stop(ctx, x.slug); err != nil && !errors.Is(err, sandboxclient.ErrState) {
				log.Warn("coder.stop", "err", err.Error())
			}
		case stopped && now.After(stoppedAt.Add(afterStopGrace)):
			return st, stopped, errors.New("sandbox: the run did not finish after being stopped")
		}
	}
}

// spend reads the key's spend from the gateway. The gateway writes spend
// in batches, so right after a run the figure can be missing or short of
// the final one (the first real run read $0.77 of a key stopped at $1): it
// asks again until the figure has held still for SpendSettle, taking the
// last one it saw at SpendWait. Without any, the engine's own estimate.
func (r *Runner) spend(ctx context.Context, key string, st sandbox.Status) (float64, string) {
	engineCost := 0.0
	if st.Engine != nil && st.Engine.Result != nil {
		engineCost = st.Engine.Result.CostUSD
	}
	step, settle := r.SpendStep, r.SpendSettle
	if step <= 0 {
		step = spendStep
	}
	if settle <= 0 {
		settle = spendSettle
	}
	deadline := r.now().Add(r.SpendWait)
	last, seen := 0.0, false
	var since time.Time
	for {
		v, known, err := r.LiteLLM.Spend(ctx, key)
		now := r.now()
		if err == nil && known && (v > 0 || engineCost == 0) {
			if !seen || v != last {
				last, seen, since = v, true, now
			}
			if now.Sub(since) >= settle {
				return last, "gateway"
			}
		}
		if ctx.Err() != nil || !now.Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(step):
		}
	}
	if seen {
		return last, "gateway"
	}
	if engineCost > 0 {
		return engineCost, "engine estimate"
	}
	return 0, "unknown"
}

func (r *Runner) transition(x *run, to string, fields map[string]string, note string) error {
	if err := r.Vault.Transition(x.slug, x.state, to, fields, note); err != nil {
		return err
	}
	x.state = to
	return nil
}

// fail records a failure of the service's own and returns nil, so the
// queue reads the end state from the vault.
func (r *Runner) fail(x *run, log *slog.Logger, note string) error {
	note = cut(note, 300)
	log.Error("coder.run_failed", "from", x.state, "note", note)
	if err := r.Vault.Transition(x.slug, x.state, vaultfs.StatusFailed, map[string]string{"finished": ts(r.now())}, note); err != nil {
		log.Error("coder.fail_write", "err", err.Error())
		return err
	}
	x.state = vaultfs.StatusFailed
	return nil
}

func (r *Runner) writeSummary(rec *record, log *slog.Logger) {
	if _, err := r.Vault.WriteCodingFile(rec.slug, "summary.md", rec.summaryMarkdown()); err != nil {
		log.Error("coder.summary_write", "err", err.Error())
	}
}

func (r *Runner) deleteKey(key string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.LiteLLM.Delete(ctx, key); err != nil {
		log.Warn("coder.key_delete", "err", err.Error())
	}
}

func (r *Runner) discard(slug string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := r.Sandbox.Delete(ctx, slug); err != nil {
		log.Warn("coder.sandbox_delete", "err", err.Error())
	}
}

func (r *Runner) cloneURL(repo string) string { return hostURL(r.CloneHost, repo) }

func (r *Runner) pushURL(repo string) string {
	if r.PushHost != "" {
		return hostURL(r.PushHost, repo)
	}
	return r.cloneURL(repo)
}

func hostURL(host, repo string) string {
	host = strings.TrimRight(host, "/")
	if host == "" {
		host = "https://github.com"
	}
	return host + "/" + repo + ".git"
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) log() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

func (r *Runner) unit() time.Duration {
	if r.TimeUnit > 0 {
		return r.TimeUnit
	}
	return time.Minute
}

func (r *Runner) margin() time.Duration {
	if r.Margin > 0 {
		return r.Margin
	}
	return 5 * time.Minute
}

func (r *Runner) poll() time.Duration {
	if r.PollInterval > 0 {
		return r.PollInterval
	}
	return 5 * time.Second
}

func clampF(v, def, ceiling float64) float64 {
	if v <= 0 {
		v = def
	}
	if ceiling > 0 && v > ceiling {
		v = ceiling
	}
	return v
}

func clampI(v, def, ceiling int) int {
	if v <= 0 {
		v = def
	}
	if ceiling > 0 && v > ceiling {
		v = ceiling
	}
	return v
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func usd(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
