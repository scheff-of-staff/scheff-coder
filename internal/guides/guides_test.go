package guides

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOverall(t *testing.T) {
	root := t.TempDir()
	f, err := Overall(root)
	if err != nil || f != nil {
		t.Fatalf("no guide: %v %v", f, err)
	}
	write(t, root, "06_Reference/coding/CLAUDE.md", "Tests first.\n")
	f, err = Overall(root)
	if err != nil || f == nil || f.Name != sandbox.GuideOverall || f.Text != "Tests first.\n" {
		t.Fatalf("guide = %+v, %v", f, err)
	}
	write(t, root, "06_Reference/coding/CLAUDE.md", strings.Repeat("x", sandbox.MaxGuide+1))
	if _, err := Overall(root); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "16") {
		t.Fatalf("too large = %v", err)
	}
	write(t, root, "06_Reference/coding/CLAUDE.md", "")
	if f, err := Overall(root); err != nil || f != nil {
		t.Fatalf("an empty guide is no guide: %+v %v", f, err)
	}
}

func TestOverall_RefusesALink(t *testing.T) {
	root := t.TempDir()
	write(t, root, "elsewhere.md", "secret")
	if err := os.MkdirAll(filepath.Join(root, Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere.md"), filepath.Join(root, Dir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if f, err := Overall(root); err == nil {
		t.Fatalf("followed a link: %+v", f)
	}
}

func TestLocalFolder(t *testing.T) {
	if got, err := LocalFolder("my-org/tiny-game"); err != nil || got != "my-org--tiny-game" {
		t.Fatalf("folder = %q, %v", got, err)
	}
	for _, bad := range []string{"", "nope", "a/b/c", "../x", "o/..", "o/r.git", "o/.."} {
		if _, err := LocalFolder(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestLocal(t *testing.T) {
	root := t.TempDir()
	files, err := Local(root, "my-org/tiny-game")
	if err != nil || len(files) != 0 {
		t.Fatalf("no folder: %v %v", files, err)
	}
	dir := "06_Reference/coding/local/my-org--tiny-game/"
	write(t, root, dir+"sketch.md", "a screen")
	write(t, root, dir+"ideas.txt", "more")
	write(t, root, dir+"Notes.docx", "skipped: not a prompt file name")
	write(t, root, dir+".hidden.md", "skipped")
	write(t, root, dir+"sub/inner.md", "skipped: folders aren't read")
	write(t, root, "06_Reference/coding/local/my-org--other/x.md", "another repository's")
	write(t, root, "elsewhere.md", "outside")
	if err := os.Symlink(filepath.Join(root, "elsewhere.md"), filepath.Join(root, dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	files, err = Local(root, "my-org/tiny-game")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name+"="+f.Text)
	}
	if got := strings.Join(names, ","); got != "ideas.txt=more,sketch.md=a screen" {
		t.Fatalf("files = %s", got)
	}
}

func TestLocal_Caps(t *testing.T) {
	root := t.TempDir()
	dir := "06_Reference/coding/local/o--r/"
	for i := 0; i <= sandbox.MaxLocalFiles; i++ {
		write(t, root, dir+"f"+strings.Repeat("a", i+1)+".md", "x")
	}
	if _, err := Local(root, "o/r"); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "files") {
		t.Fatalf("too many = %v", err)
	}
	root = t.TempDir()
	write(t, root, dir+"a.md", strings.Repeat("x", sandbox.MaxLocal/2+1))
	write(t, root, dir+"b.md", strings.Repeat("y", sandbox.MaxLocal/2+1))
	if _, err := Local(root, "o/r"); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "KB") {
		t.Fatalf("too large = %v", err)
	}
}
