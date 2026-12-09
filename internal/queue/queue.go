// Package queue hands approved coding projects to the runner, a few at
// a time.
//
// The vault is the source of truth: a project with
// coding_status: approved IS a queued job. POST /approve is only a
// nudge to look now; the periodic scan guarantees a missed nudge can
// never strand a project, and re-checking the state right before a run
// guarantees a nudge plus a scan can never run a project twice.
//
// Slots: the sandbox works max_runs projects at once (a setting, 1 to
// start). A task is a thread of runs: a run that ends on the operator's
// turn (a question, a result, a stop) frees its slot and the project
// waits, holding nothing, until a reply approves it again. A run that
// ends `continue` leaves the project approved, and the queue takes it
// again at once rather than at the next scan.
package queue

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// Runner executes one project from approved to its end state.
type Runner interface {
	Run(ctx context.Context, slug string) error
}

// Queue is a FIFO with dedupe and a fixed number of workers.
type Queue struct {
	Vault        *vaultfs.Vault
	Runner       Runner
	Slots        int
	ScanInterval time.Duration
	Logger       *slog.Logger

	mu      sync.Mutex
	pending map[string]bool
	running map[string]bool
	ch      chan string
}

// New builds a queue with the given number of slots (at least 1).
func New(v *vaultfs.Vault, r Runner, slots int, scan time.Duration, logger *slog.Logger) *Queue {
	if slots < 1 {
		slots = 1
	}
	if scan <= 0 {
		scan = time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Queue{Vault: v, Runner: r, Slots: slots, ScanInterval: scan, Logger: logger,
		pending: map[string]bool{}, running: map[string]bool{}, ch: make(chan string, 256)}
}

// Enqueue adds slug unless it is already pending or running. Returns
// whether it was newly queued.
func (q *Queue) Enqueue(slug string) bool {
	if !vaultfs.SlugRe.MatchString(slug) {
		return false
	}
	q.mu.Lock()
	if q.pending[slug] || q.running[slug] {
		q.mu.Unlock()
		return false
	}
	q.pending[slug] = true
	q.mu.Unlock()
	select {
	case q.ch <- slug:
		return true
	default:
		q.mu.Lock()
		delete(q.pending, slug)
		q.mu.Unlock()
		q.Logger.Warn("coder.queue_full", "slug", slug)
		return false
	}
}

// State reports the running slugs (sorted by nothing in particular) and
// the pending count.
func (q *Queue) State() (running []string, pending int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for s := range q.running {
		running = append(running, s)
	}
	return running, len(q.pending)
}

// Scan enqueues every approved project in the vault.
func (q *Queue) Scan() int {
	slugs, err := q.Vault.ListWithStatus(vaultfs.StatusApproved)
	if err != nil {
		q.Logger.Error("coder.scan", "err", err.Error())
		return 0
	}
	n := 0
	for _, s := range slugs {
		if q.Enqueue(s) {
			n++
		}
	}
	return n
}

// Run processes jobs on Slots workers until ctx is done.
func (q *Queue) Run(ctx context.Context) {
	go func() {
		q.Scan()
		t := time.NewTicker(q.ScanInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n := q.Scan(); n > 0 {
					q.Logger.Info("coder.scan_enqueued", "count", n)
				}
			}
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < q.Slots; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case slug := <-q.ch:
					q.mu.Lock()
					delete(q.pending, slug)
					q.running[slug] = true
					q.mu.Unlock()
					again := q.runOne(ctx, slug)
					q.mu.Lock()
					delete(q.running, slug)
					q.mu.Unlock()
					if again && ctx.Err() == nil {
						q.Enqueue(slug)
					}
				}
			}
		}()
	}
	wg.Wait()
}

// runOne runs one project and reports whether it is approved again
// afterwards, by a run of its own (the thread's run count moved): an
// automatic continuation to queue at once. A runner that returns without
// running leaves the count alone, so it can never loop here.
func (q *Queue) runOne(ctx context.Context, slug string) bool {
	p, err := q.Vault.Load(slug)
	if err != nil {
		q.Logger.Warn("coder.skip", "slug", slug, "err", err.Error())
		return false
	}
	if p.Status != vaultfs.StatusApproved {
		return false // already handled by an earlier nudge or scan, or edited meanwhile
	}
	q.Logger.Info("coder.start", "slug", slug, "repo", p.Repo, "budget_usd", p.BudgetUSD, "time_limit_min", p.TimeLimitMin)
	err = q.Runner.Run(ctx, slug)
	result, ran := "error", false
	if err == nil {
		result = "done"
		if after, lerr := q.Vault.Load(slug); lerr == nil {
			result, ran = after.Status, after.Runs > p.Runs
		}
	}
	q.Logger.Info("coder.end", "slug", slug, "result", result)
	return ran && result == vaultfs.StatusApproved
}
