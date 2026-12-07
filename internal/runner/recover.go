package runner

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// Recover marks the projects a previous instance left mid-run as failed:
// `preparing`, `working` and `pushing` are states only a live run holds,
// and after a restart no run is live. The sandbox run, if one exists, is
// left in place for inspection; the run's key expires on its own. It is
// called once, before the queue starts. Returns the slugs it closed.
func Recover(v *vaultfs.Vault, now time.Time, logger *slog.Logger) ([]string, error) {
	if logger == nil {
		logger = slog.Default()
	}
	var closed []string
	for _, state := range []string{vaultfs.StatusPreparing, vaultfs.StatusWorking, vaultfs.StatusPushing} {
		slugs, err := v.ListWithStatus(state)
		if err != nil {
			return closed, fmt.Errorf("list %s: %w", state, err)
		}
		for _, slug := range slugs {
			note := fmt.Sprintf("the service restarted while the run was %s; the sandbox run, if any, was left in place", state)
			if err := v.Transition(slug, state, vaultfs.StatusFailed, map[string]string{"finished": ts(now)}, note); err != nil {
				logger.Error("coder.recover_write", "slug", slug, "from", state, "err", err.Error())
				continue
			}
			logger.Warn("coder.recovered", "slug", slug, "from", state)
			closed = append(closed, slug)
		}
	}
	return closed, nil
}
