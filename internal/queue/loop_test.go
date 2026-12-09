package queue

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// relay is a runner whose runs end `continue` twice (back to approved)
// and then review, as a thread running on automatically does.
type relay struct {
	v    *vaultfs.Vault
	mu   sync.Mutex
	runs int
	done chan struct{}
}

func (r *relay) Run(_ context.Context, slug string) error {
	r.mu.Lock()
	r.runs++
	n := r.runs
	r.mu.Unlock()
	if err := r.v.Transition(slug, vaultfs.StatusApproved, vaultfs.StatusPreparing, map[string]string{"runs": strconv.Itoa(n)}, ""); err != nil {
		return err
	}
	_ = r.v.Transition(slug, vaultfs.StatusPreparing, vaultfs.StatusWorking, nil, "")
	_ = r.v.Transition(slug, vaultfs.StatusWorking, vaultfs.StatusPushing, nil, "")
	if n < 3 {
		return r.v.Transition(slug, vaultfs.StatusPushing, vaultfs.StatusApproved, nil, "continuing automatically")
	}
	err := r.v.Transition(slug, vaultfs.StatusPushing, vaultfs.StatusReview, nil, "")
	close(r.done)
	return err
}

// stays is a runner that returns without running: the project stays
// approved and its run count doesn't move.
type stays struct {
	mu   sync.Mutex
	runs int
}

func (s *stays) Run(context.Context, string) error {
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	return nil
}

func TestRun_ARunnerThatDidNotRunIsNotQueuedAgain(t *testing.T) {
	v := vault(t, map[string]string{"thread": project(vaultfs.StatusApproved)})
	r := &stays{}
	q := New(v, r, 1, time.Hour, quiet())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	time.Sleep(300 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runs != 1 {
		t.Fatalf("%d runs; a project left approved without a run must wait for the scan", r.runs)
	}
}

func TestRun_AnAutomaticContinuationIsQueuedAtOnce(t *testing.T) {
	v := vault(t, map[string]string{"thread": project(vaultfs.StatusApproved)})
	r := &relay{v: v, done: make(chan struct{})}
	// The scan comes once at the start and then only after an hour: the
	// second and third runs must not wait for it.
	q := New(v, r, 1, time.Hour, quiet())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		r.mu.Lock()
		defer r.mu.Unlock()
		t.Fatalf("only %d runs; the continuation waited for the scan", r.runs)
	}
	if p, _ := v.Load("thread"); p.Status != vaultfs.StatusReview {
		t.Errorf("state = %s", p.Status)
	}
}
