package runner

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

func TestRecover_ClosesWhatARestartStranded(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	for _, slug := range []string{"left-preparing", "left-working", "left-pushing", "still-approved", "in-review"} {
		rg.approved(t, slug)
	}
	step := func(slug string, states ...string) {
		for i := 1; i < len(states); i++ {
			if err := rg.v.Transition(slug, states[i-1], states[i], nil, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	step("left-preparing", vaultfs.StatusApproved, vaultfs.StatusPreparing)
	step("left-working", vaultfs.StatusApproved, vaultfs.StatusPreparing, vaultfs.StatusWorking)
	step("left-pushing", vaultfs.StatusApproved, vaultfs.StatusPreparing, vaultfs.StatusWorking, vaultfs.StatusPushing)
	step("in-review", vaultfs.StatusApproved, vaultfs.StatusPreparing, vaultfs.StatusWorking, vaultfs.StatusPushing, vaultfs.StatusReview)

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	closed, err := Recover(rg.v, now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(closed, ","); got != "left-preparing,left-working,left-pushing" {
		t.Fatalf("closed = %s", got)
	}
	for _, slug := range []string{"left-preparing", "left-working", "left-pushing"} {
		p := rg.project(t, slug)
		if p.Status != vaultfs.StatusFailed || p.FM["status"] != "paused" || p.FM["finished"] != "2026-12-07T12:00:00Z" {
			t.Errorf("%s = %s %v", slug, p.Status, p.FM)
		}
		if text := rg.file(t, "04_Projects/"+slug+".md"); !strings.Contains(text, "the service restarted while the run was") {
			t.Errorf("%s: the Log does not say why", slug)
		}
	}
	if p := rg.project(t, "still-approved"); p.Status != vaultfs.StatusApproved {
		t.Errorf("an approved project was touched: %s", p.Status)
	}
	if p := rg.project(t, "in-review"); p.Status != vaultfs.StatusReview {
		t.Errorf("a project in review was touched: %s", p.Status)
	}
	// A second start finds nothing to do.
	if closed, err := Recover(rg.v, now, nil); err != nil || len(closed) != 0 {
		t.Errorf("second recover = %v, %v", closed, err)
	}
}
