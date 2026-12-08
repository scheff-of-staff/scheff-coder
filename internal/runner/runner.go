// Package runner works one approved coding project from `approved` to
// `review`, `blocked` or `failed`: a gateway key with the run's budget, the
// run on the sandbox, the bundle fetched and checked, the branch pushed,
// the draft pull request, and the record in the vault. It is the queue's
// Runner.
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
	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandboxclient"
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
}

// Run works one approved project. It returns an error only when the
// project could not be read or was not approved; every other outcome is
// recorded in the vault (review, blocked or failed) and returns nil.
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

	// 1. Preparing: the key.
	if err := r.transition(x, vaultfs.StatusPreparing, map[string]string{"started": ts(x.started), "branch": x.branch, "run_id": x.runID,
		"budget_usd": usd(x.budget), "time_limit_min": strconv.Itoa(x.timeLimit)}, ""); err != nil {
		return err
	}
	key, err := r.LiteLLM.Generate(ctx, litellm.KeySpec{Alias: "coder-" + slug + "-" + x.runID, BudgetUSD: x.budget,
		Duration: strconv.Itoa(x.timeLimit+keyLifeMarginMin) + "m", Models: []string{x.model}, Metadata: map[string]string{"slug": slug, "purpose": "scheff-coder"}})
	if err != nil {
		return r.fail(x, log, "gateway key: "+err.Error())
	}
	defer r.deleteKey(key.Key, log)

	// 2. The sandbox run.
	spec := sandbox.RunSpec{Slug: slug, Repo: x.repo, Base: x.base, Branch: x.branch, Title: x.title, Prompt: x.prompt, Check: x.check, Allow: x.allow,
		Key: key.Key, Model: x.model, MaxTurns: r.Config.MaxTurns, TimeLimitMin: x.timeLimit, BudgetUSD: x.budget}
	_, err = r.Sandbox.Start(ctx, spec)
	if errors.Is(err, sandboxclient.ErrExists) {
		// A run left behind by an earlier service: discard it and start over.
		log.Warn("coder.sandbox_stale_run")
		if derr := r.Sandbox.Delete(ctx, slug); derr == nil {
			_, err = r.Sandbox.Start(ctx, spec)
		}
	}
	if err != nil {
		return r.fail(x, log, "sandbox: "+err.Error())
	}
	if err := r.transition(x, vaultfs.StatusWorking, nil, "sandbox run started"); err != nil {
		return err
	}
	st, stoppedByService, err := r.wait(ctx, x, log)
	if err != nil {
		return r.fail(x, log, err.Error())
	}

	// 3. Collect: spend, the bundle, the sandbox's folder.
	rec := &record{slug: slug, runID: x.runID, title: x.title, repo: x.repo, base: x.base, branch: x.branch, status: st, reason: st.StopReason}
	if stoppedByService {
		rec.reason = sandbox.ReasonTime
	}
	rec.spend, rec.spendSource = r.spend(ctx, key.Key, st)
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
		applied, err := bundle.Apply(ctx, bundle.Opts{Dir: filepath.Join(r.Work, slug+"-"+x.runID), CloneURL: r.cloneURL(x.repo),
			Base: x.base, Branch: x.branch, Bundle: dst, Env: r.GitEnv})
		if err != nil {
			return r.fail(x, log, "bundle: "+err.Error())
		}
		defer applied.Cleanup()
		rec.applied = applied
	}
	r.discard(slug, log)

	// 4. Decide, push, open the pull request, record.
	final, blockedReason, note, push, openPR := decide(rec, r.Config)
	rec.state, rec.blockedReason, rec.note = final, blockedReason, note
	fields := map[string]string{"spend_usd": usd4(rec.spend), "commits": strconv.Itoa(rec.commits()), "files_changed": strconv.Itoa(len(rec.files()))}
	if push {
		if err := r.transition(x, vaultfs.StatusPushing, nil, fmt.Sprintf("%d commits, %d files", rec.commits(), len(rec.files()))); err != nil {
			return err
		}
		tok, err := r.GitHub.InstallationToken(ctx, x.repo)
		if err != nil {
			return r.fail(x, log, "github token: "+err.Error())
		}
		if err := rec.applied.Push(ctx, r.pushURL(x.repo), github.PushAuthHeader(tok.Value)); err != nil {
			return r.fail(x, log, "push: "+err.Error())
		}
		rec.pushed = true
		log.Info("coder.pushed", "branch", x.branch, "commits", rec.commits(), "files", len(rec.files()))
		if openPR {
			created, err := r.GitHub.CreateDraftPR(ctx, tok.Value, x.repo, github.PullRequest{Title: x.title, Head: x.branch, Base: x.base, Body: rec.prBody()})
			if err != nil {
				rec.finished = r.now()
				r.writeSummary(rec, log)
				return r.fail(x, log, "pull request (the branch is pushed): "+err.Error())
			}
			rec.prURL, rec.prNumber = created.URL, created.Number
			fields["pr_url"] = vaultfs.Quote(created.URL)
			fields["pr_number"] = strconv.Itoa(created.Number)
		}
	}
	rec.finished = r.now()
	fields["finished"] = ts(rec.finished)
	r.writeSummary(rec, log)
	if final == vaultfs.StatusReview {
		if err := r.transition(x, vaultfs.StatusReview, fields, fmt.Sprintf("draft PR #%d", rec.prNumber)); err != nil {
			return err
		}
	} else {
		fields["blocked_reason"] = blockedReason
		logNote := blockedReason
		if note != "" {
			logNote += ": " + note
		}
		if err := r.transition(x, vaultfs.StatusBlocked, fields, logNote); err != nil {
			return err
		}
	}
	log.Info("coder.run_end", "state", final, "blocked_reason", blockedReason, "commits", rec.commits(), "files", len(rec.files()),
		"spend_usd", rec.spend, "pushed", rec.pushed, "pr", rec.prNumber, "elapsed_ms", rec.finished.Sub(x.started).Milliseconds())
	return nil
}

// decide maps what the sandbox reported to the project's end state: the
// final state, the blocked reason, a note for the Log, whether to push and
// whether to open a pull request.
func decide(rec *record, cfg *config.Config) (final, blockedReason, note string, push, openPR bool) {
	commits := rec.commits()
	checksPassed := rec.status.ChecksPassed != nil && *rec.status.ChecksPassed
	if commits == 0 {
		if rec.reason == sandbox.ReasonDone {
			return vaultfs.StatusBlocked, vaultfs.BlockedNothing, "the engine made no commits", false, false
		}
		return vaultfs.StatusBlocked, blockedFor(rec.reason), "no commits", false, false
	}
	if err := rec.applied.Check(cfg.DenyPaths, cfg.MaxFilesChanged); err != nil {
		return vaultfs.StatusBlocked, vaultfs.BlockedUnsafe, strings.TrimPrefix(err.Error(), "unsafe: "), false, false
	}
	switch {
	case rec.reason == sandbox.ReasonDone && checksPassed:
		return vaultfs.StatusReview, "", "", true, true
	case rec.reason == sandbox.ReasonDone:
		return vaultfs.StatusBlocked, vaultfs.BlockedTests, rec.checksSummary() + "; the branch is pushed", true, false
	}
	note = "the branch is pushed with " + strconv.Itoa(commits) + " commits"
	if len(rec.status.Checks) > 0 {
		note += "; " + rec.checksSummary()
	}
	return vaultfs.StatusBlocked, blockedFor(rec.reason), note, true, false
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
