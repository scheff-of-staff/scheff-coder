package queue

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

func project(status string) string {
	return "---\nkind: coding\ncoding_status: " + status + "\nstatus: active\nrepo: o/r\nbase: main\nbudget_usd: 5\nspend_usd: 0\ntime_limit_min: 60\nmodel: m\n---\n# T\n\n## Request\n\nDo the thing, carefully and completely.\n\n## Log\n"
}

func vault(t *testing.T, files map[string]string) *vaultfs.Vault {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, vaultfs.ProjectsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return vaultfs.New(root)
}

// gate is a runner that reports each start and holds every run until
// released, so the test can observe how many run at once.
type gate struct {
	mu      sync.Mutex
	started []string
	release chan struct{}
	seen    chan string
}

func newGate() *gate { return &gate{release: make(chan struct{}), seen: make(chan string, 16)} }

func (g *gate) Run(ctx context.Context, slug string) error {
	g.mu.Lock()
	g.started = append(g.started, slug)
	g.mu.Unlock()
	g.seen <- slug
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return nil
}

func (g *gate) list() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := append([]string(nil), g.started...)
	sort.Strings(out)
	return out
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(discard{}, nil)) }

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func waitFor(t *testing.T, ch chan string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d of %d runs started", i, n)
		}
	}
}

func TestEnqueue_DedupesAndRejectsBadSlugs(t *testing.T) {
	q := New(vault(t, nil), newGate(), 1, time.Hour, quiet())
	if !q.Enqueue("a") || q.Enqueue("a") {
		t.Fatal("first enqueue must succeed, second must dedupe")
	}
	if q.Enqueue("../a") || q.Enqueue("Bad Slug") || q.Enqueue("") {
		t.Fatal("bad slugs accepted")
	}
	running, pending := q.State()
	if len(running) != 0 || pending != 1 {
		t.Fatalf("State = %v %d", running, pending)
	}
}

func TestScan_EnqueuesApprovedOnly(t *testing.T) {
	v := vault(t, map[string]string{
		"a": project(vaultfs.StatusApproved),
		"b": project(vaultfs.StatusProposed),
		"c": project(vaultfs.StatusApproved),
		"d": project(vaultfs.StatusWorking),
		"r": strings.Replace(project(vaultfs.StatusApproved), "kind: coding", "kind: research", 1),
	})
	q := New(v, newGate(), 1, time.Hour, quiet())
	if n := q.Scan(); n != 2 {
		t.Fatalf("Scan enqueued %d", n)
	}
	if n := q.Scan(); n != 0 {
		t.Fatalf("second Scan enqueued %d (dedupe)", n)
	}
	if _, pending := q.State(); pending != 2 {
		t.Fatalf("pending = %d", pending)
	}
}

func TestRun_UsesTheSlotsAndRechecksTheState(t *testing.T) {
	v := vault(t, map[string]string{
		"a": project(vaultfs.StatusApproved),
		"b": project(vaultfs.StatusApproved),
		"c": project(vaultfs.StatusApproved),
		"e": project(vaultfs.StatusApproved),
	})
	g := newGate()
	q := New(v, g, 2, time.Hour, quiet())
	// "e" is edited back to proposed after it was queued: it must not run.
	for _, s := range []string{"a", "b", "c", "e"} {
		q.Enqueue(s)
	}
	if err := v.Transition("e", vaultfs.StatusApproved, vaultfs.StatusFailed, nil, "edited"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)

	waitFor(t, g.seen, 2)
	running, pending := q.State()
	if len(running) != 2 {
		t.Fatalf("two slots should be busy, running = %v (pending %d)", running, pending)
	}
	time.Sleep(50 * time.Millisecond) // nothing else may start while both slots are taken
	if n := len(g.list()); n != 2 {
		t.Fatalf("%d runs started with 2 slots", n)
	}
	close(g.release)
	waitFor(t, g.seen, 1)
	deadline := time.Now().Add(3 * time.Second)
	for {
		running, pending = q.State()
		if len(running) == 0 && pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue did not drain: running %v pending %d", running, pending)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := g.list(); strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("ran %v; e must be skipped", got)
	}
}

func TestRun_StopsWithTheContext(t *testing.T) {
	v := vault(t, map[string]string{"a": project(vaultfs.StatusApproved)})
	g := newGate()
	q := New(v, g, 1, 10*time.Millisecond, quiet())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { q.Run(ctx); close(done) }()
	waitFor(t, g.seen, 1) // the first scan found it
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
