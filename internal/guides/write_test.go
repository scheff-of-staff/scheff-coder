package guides

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

func TestWriteOverall(t *testing.T) {
	root := t.TempDir()
	if err := WriteOverall(root, "Tests first.\n", "none"); err != nil {
		t.Fatal(err)
	}
	f, _ := Overall(root)
	if f == nil || f.Text != "Tests first.\n" {
		t.Fatalf("after write: %+v", f)
	}
	// The previous hash must match what is there now.
	if err := WriteOverall(root, "Other.\n", "none"); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale write = %v", err)
	}
	if err := WriteOverall(root, "Other.\n", SHA("Tests first.\n")); err != nil {
		t.Fatal(err)
	}
	if err := WriteOverall(root, "Unchecked.\n", ""); err != nil {
		t.Fatalf("no previous hash given: %v", err)
	}
	if err := WriteOverall(root, strings.Repeat("x", sandbox.MaxGuide+1), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large = %v", err)
	}
	if err := WriteOverall(root, "a\x00b", ""); err == nil {
		t.Fatal("NUL accepted")
	}
	// Empty removes it.
	if err := WriteOverall(root, "  \n", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, Dir, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
}

func TestWriteOverall_RefusesLinksOnTheWay(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "06_Reference"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "06_Reference", "coding")); err != nil {
		t.Fatal(err)
	}
	if err := WriteOverall(root, "x", ""); err == nil {
		t.Fatal("wrote through a linked folder")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote outside: %v", entries)
	}
}

func TestWriteAndRemoveLocal(t *testing.T) {
	root := t.TempDir()
	if err := WriteLocal(root, "my-org/tiny-game", "sketch.md", "one screen\n", "none"); err != nil {
		t.Fatal(err)
	}
	if err := WriteLocal(root, "my-org/tiny-game", "ideas.txt", "more\n", ""); err != nil {
		t.Fatal(err)
	}
	files, _ := Local(root, "my-org/tiny-game")
	if len(files) != 2 || files[1].Name != "sketch.md" || files[1].Text != "one screen\n" {
		t.Fatalf("files = %+v", files)
	}
	if err := WriteLocal(root, "my-org/tiny-game", "sketch.md", "two screens\n", SHA("nope")); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale = %v", err)
	}
	for _, bad := range []string{"../x.md", "a/b.md", ".x.md", "x.sh", "X.md", ""} {
		if err := WriteLocal(root, "my-org/tiny-game", bad, "x", ""); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if err := WriteLocal(root, "nope", "a.md", "x", ""); err == nil {
		t.Error("a bad repository accepted")
	}
	if err := RemoveLocal(root, "my-org/tiny-game", "ideas.txt"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveLocal(root, "my-org/tiny-game", "ideas.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second remove = %v", err)
	}
	files, _ = Local(root, "my-org/tiny-game")
	if len(files) != 1 {
		t.Fatalf("after remove: %+v", files)
	}
}

func TestWriteLocal_TheFolderStaysWithinTheCaps(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < sandbox.MaxLocalFiles; i++ {
		if err := WriteLocal(root, "o/r", "f"+strings.Repeat("a", i+1)+".md", "x", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteLocal(root, "o/r", "one-more.md", "x", ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("21st file = %v", err)
	}
	// Replacing one of the twenty is fine.
	if err := WriteLocal(root, "o/r", "fa.md", "y", ""); err != nil {
		t.Fatalf("replace = %v", err)
	}
	root = t.TempDir()
	if err := WriteLocal(root, "o/r", "a.md", strings.Repeat("x", sandbox.MaxLocal-10), ""); err != nil {
		t.Fatal(err)
	}
	if err := WriteLocal(root, "o/r", "b.md", strings.Repeat("y", 11), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the bytes = %v", err)
	}
	if err := WriteLocal(root, "o/r", "a.md", strings.Repeat("x", sandbox.MaxLocal), ""); err != nil {
		t.Fatalf("replacing within the cap = %v", err)
	}
}
