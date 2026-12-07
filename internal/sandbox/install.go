package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const enginePackage = "@anthropic-ai/claude-code"

// InstallEngine makes sure the pinned engine is installed under dir and
// returns its executable. The image does not carry the engine (it is
// Anthropic's package, under its own terms); the sandbox fetches the
// pinned version from the npm registry, through the proxy like everything
// else, on its first start and whenever the pin changes. A matching
// install is left alone.
func InstallEngine(ctx context.Context, e Engine, dir, version, npm string) (string, error) {
	bin := filepath.Join(dir, "bin", "claude")
	stamp := filepath.Join(dir, ".version")
	if cur, err := os.ReadFile(stamp); err == nil && strings.TrimSpace(string(cur)) == version {
		if _, err := os.Stat(bin); err == nil {
			return bin, nil
		}
	}
	if err := os.MkdirAll(TmpDir(dir), 0o755); err != nil {
		return "", fmt.Errorf("engine install: %w", err)
	}
	defer os.RemoveAll(TmpDir(dir))
	cmd := exec.CommandContext(ctx, npm, "install", "-g", "--prefix", dir, "--no-fund", "--no-audit", enginePackage+"@"+version)
	cmd.Dir = dir
	cmd.Env = append(GitEnv(e, dir), "npm_config_cache="+filepath.Join(dir, ".npm"))
	groupKill(cmd)
	out := &tail{limit: 2000}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("engine install: npm: %v: %s", err, cut(out.String(), 300))
	}
	if _, err := os.Stat(bin); err != nil {
		return "", fmt.Errorf("engine install: npm finished but %s is missing", bin)
	}
	if err := os.WriteFile(stamp, []byte(version+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("engine install: %w", err)
	}
	return bin, nil
}

// ProbeEngine asks the engine for its version, for /healthz. It answers
// "unknown" rather than failing: the probe is information, not a gate.
func ProbeEngine(e Engine) string {
	ctx, cancel := context.WithTimeout(context.Background(), 20e9)
	defer cancel()
	home, err := os.MkdirTemp("", "engine-probe-")
	if err != nil {
		return "unknown"
	}
	defer os.RemoveAll(home)
	if err := os.Mkdir(TmpDir(home), 0o700); err != nil {
		return "unknown"
	}
	cmd := exec.CommandContext(ctx, e.Binary, "--version")
	cmd.Env = append(GitEnv(e, home), "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	groupKill(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if line == "" {
		return "unknown"
	}
	return cut(line, 60)
}
