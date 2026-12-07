package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeNpm stands in for npm: it logs its arguments and, unless told to
// fail, creates the executable an install would.
func fakeNpm(t *testing.T, fail bool) (bin, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "npm.log")
	body := "#!/bin/sh\necho \"$@\" >> '" + logPath + "'\n"
	if fail {
		body += "echo 'npm ERR! network' >&2\nexit 1\n"
	} else {
		body += `prefix=""
while [ $# -gt 0 ]; do if [ "$1" = "--prefix" ]; then prefix="$2"; fi; shift; done
mkdir -p "$prefix/bin" && printf '#!/bin/sh\necho "2.1.337 (Claude Code)"\n' > "$prefix/bin/claude" && chmod 755 "$prefix/bin/claude"
`
	}
	bin = filepath.Join(dir, "npm")
	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, logPath
}

func npmCalls(t *testing.T, logPath string) []string {
	t.Helper()
	b, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestInstallEngine_InstallsOnceAndAgainWhenThePinChanges(t *testing.T) {
	npm, logPath := fakeNpm(t, false)
	dir := filepath.Join(t.TempDir(), "engine")
	ctx := context.Background()
	bin, err := InstallEngine(ctx, engine(), dir, "2.1.337", npm)
	if err != nil {
		t.Fatal(err)
	}
	if bin != filepath.Join(dir, "bin", "claude") {
		t.Fatalf("bin = %s", bin)
	}
	calls := npmCalls(t, logPath)
	if len(calls) != 1 || !strings.Contains(calls[0], "install -g --prefix "+dir) || !strings.Contains(calls[0], "@anthropic-ai/claude-code@2.1.337") {
		t.Fatalf("npm calls = %q", calls)
	}
	if _, err := InstallEngine(ctx, engine(), dir, "2.1.337", npm); err != nil {
		t.Fatal(err)
	}
	if calls := npmCalls(t, logPath); len(calls) != 1 {
		t.Errorf("a matching install was redone: %q", calls)
	}
	if _, err := InstallEngine(ctx, engine(), dir, "2.1.338", npm); err != nil {
		t.Fatal(err)
	}
	if calls := npmCalls(t, logPath); len(calls) != 2 || !strings.Contains(calls[1], "@2.1.338") {
		t.Errorf("a new pin was not installed: %q", calls)
	}
	if stamp, _ := os.ReadFile(filepath.Join(dir, ".version")); strings.TrimSpace(string(stamp)) != "2.1.338" {
		t.Errorf("stamp = %q", stamp)
	}
	// The installed engine answers the probe.
	e := engine()
	e.Binary = bin
	if got := ProbeEngine(e); got != "2.1.337 (Claude Code)" {
		t.Errorf("probe = %q", got)
	}
}

func TestInstallEngine_FailsPlainly(t *testing.T) {
	npm, _ := fakeNpm(t, true)
	dir := filepath.Join(t.TempDir(), "engine")
	_, err := InstallEngine(context.Background(), engine(), dir, "2.1.337", npm)
	if err == nil || !strings.Contains(err.Error(), "npm") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".version")); !os.IsNotExist(err) {
		t.Error("a failed install left a stamp")
	}
	e := engine()
	e.Binary = filepath.Join(dir, "missing")
	if got := ProbeEngine(e); got != "unknown" {
		t.Errorf("probe of a missing engine = %q", got)
	}
}

func TestInstallEngine_NpmGetsATempFolderThatExists(t *testing.T) {
	dir := t.TempDir()
	npm := filepath.Join(dir, "npm")
	body := "#!/bin/sh\ntest -d \"$TMPDIR\" || { echo \"no TMPDIR $TMPDIR\" >&2; exit 1; }\n" +
		"prefix=\"\"\nwhile [ $# -gt 0 ]; do if [ \"$1\" = \"--prefix\" ]; then prefix=\"$2\"; fi; shift; done\n" +
		"mkdir -p \"$prefix/bin\" && printf '#!/bin/sh\\necho x\\n' > \"$prefix/bin/claude\" && chmod 755 \"$prefix/bin/claude\"\n"
	if err := os.WriteFile(npm, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallEngine(context.Background(), engine(), filepath.Join(dir, "engine"), "2.1.337", npm); err != nil {
		t.Fatal(err)
	}
}
