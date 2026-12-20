// Package projects creates the operator's new projects: a private
// repository in the coding organisation with a first commit (README, the
// project's CLAUDE.md, a .gitignore that keeps prompt files out, a
// Makefile whose `make check` passes on the empty project), the base
// branch protected, the repository on the service's own allowlist
// (repos.json) and, if asked, a first task proposed. Resumable: a step
// that fails stops there, and Create again picks up from the first step
// not done. Nothing is ever deleted.
package projects

import (
	"encoding/json"
	"strings"
)

// Stack is one of the project kinds the New project form offers. It
// decides the files a new repository starts with and the commands the
// agent may run there beyond `make check`.
type Stack struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Check []string `json:"check"`
	Allow []string `json:"allow"`
	// Note is one line for the project's guide: what the stack is and
	// what `make check` runs.
	Note string `json:"note"`
}

// File is one file of a new repository's first commits.
type File struct {
	Path    string
	Content string
	Message string
}

var stacks = []Stack{
	{ID: "go", Label: "Go", Check: []string{"make check"}, Allow: []string{"go test", "go vet", "go build", "gofmt"},
		Note: "Go, standard library first. `make check` runs gofmt, go vet and go test; the program starts in `cmd/`."},
	{ID: "node", Label: "Node / TypeScript", Check: []string{"make check"}, Allow: []string{"npm test", "npm run", "node --test", "npx tsc"},
		Note: "Node (ES modules). `make check` runs `npm test` (node --test); add `typescript` as a devDependency and `tsc --noEmit` to the test script when the code turns to TypeScript."},
	{ID: "python", Label: "Python", Check: []string{"make check"}, Allow: []string{"python3 -m unittest", "python3 -m compileall", "python3 -m pytest"},
		Note: "Python 3, standard library first. `make check` compiles every file and runs the tests in `tests/` with unittest."},
	{ID: "site", Label: "Static site", Check: []string{"make check"}, Allow: []string{"node --check"},
		Note: "A static site: HTML, CSS and plain JavaScript, no build step. `make check` wants an index.html and syntax-checks every .js file."},
}

// Stacks lists the kinds, in the order the form shows them.
func Stacks() []Stack {
	out := make([]Stack, len(stacks))
	copy(out, stacks)
	return out
}

// StackByID finds a kind.
func StackByID(id string) (Stack, bool) {
	for _, s := range stacks {
		if s.ID == id {
			return s, true
		}
	}
	return Stack{}, false
}

const gitignoreHead = `# Prompt files the coding agent reads at .local/; never committed.
.local/
.env
.env.*
`

// Files are the stack's files beyond README and CLAUDE.md, in commit
// order: .gitignore, Makefile, then what the kind needs to make `make
// check` pass on the empty project.
func (s Stack) Files(name string) []File {
	switch s.ID {
	case "go":
		return []File{
			{".gitignore", gitignoreHead + "/bin/\n/dist/\n*.test\n*.out\n", "Add .gitignore"},
			{"Makefile", `# make check is the gate: the coding agent runs it before it hands over,
# and the repository's CI should run the same. Keep it green.
.PHONY: check fmt-check vet test build
check: fmt-check vet test
fmt-check:
	@out="$$(gofmt -l .)"; test -z "$$out" || { echo "$$out"; echo "gofmt: format the files above"; exit 1; }
vet:
	go vet ./...
test:
	go test ./...
build:
	go build ./...
`, "Add Makefile: make check is the gate"},
			{"go.mod", "module " + name + "\n\ngo 1.26\n", "Add go.mod"},
			{"cmd/" + name + "/main.go", `// Command ` + name + ` is the program's entry point.
package main

import "fmt"

func main() {
	fmt.Println(greeting())
}

func greeting() string { return "` + name + `: hello" }
`, "Add the program's entry point"},
			{"cmd/" + name + "/main_test.go", `package main

import "testing"

func TestGreeting(t *testing.T) {
	if greeting() == "" {
		t.Fatal("the greeting is empty")
	}
}
`, "Add a first test so make check runs something"},
		}
	case "node":
		pkg, _ := json.MarshalIndent(map[string]any{"name": name, "private": true, "version": "0.1.0", "type": "module",
			"scripts": map[string]string{"test": "node --test"}}, "", "  ")
		return []File{
			{".gitignore", gitignoreHead + "node_modules/\n/dist/\n", "Add .gitignore"},
			{"Makefile", `# make check is the gate: the coding agent runs it before it hands over,
# and the repository's CI should run the same. Keep it green.
.PHONY: check test
check: test
test:
	npm test
`, "Add Makefile: make check is the gate"},
			{"package.json", string(pkg) + "\n", "Add package.json"},
			{"test/smoke.test.js", `import test from "node:test";
import assert from "node:assert/strict";

test("the project starts green", () => {
  assert.equal(1 + 1, 2);
});
`, "Add a first test so make check runs something"},
		}
	case "python":
		return []File{
			{".gitignore", gitignoreHead + "__pycache__/\n*.pyc\n.venv/\n/dist/\n/build/\n", "Add .gitignore"},
			{"Makefile", `# make check is the gate: the coding agent runs it before it hands over,
# and the repository's CI should run the same. Keep it green.
.PHONY: check test
check: test
	python3 -m compileall -q -x '/(\.venv|\.local|node_modules)/' .
test:
	python3 -m unittest discover -s tests -t .
`, "Add Makefile: make check is the gate"},
			{"tests/__init__.py", "", "Add the tests package"},
			{"tests/test_smoke.py", `import unittest


class SmokeTest(unittest.TestCase):
    def test_the_project_starts_green(self):
        self.assertEqual(1 + 1, 2)
`, "Add a first test so make check runs something"},
		}
	case "site":
		return []File{
			{".gitignore", gitignoreHead + "node_modules/\n", "Add .gitignore"},
			{"Makefile", `# make check is the gate: the coding agent runs it before it hands over,
# and the repository's CI should run the same. Keep it green.
.PHONY: check
check:
	@test -f index.html || { echo "index.html is missing"; exit 1; }
	@for f in $$(find . -name '*.js' -not -path './node_modules/*' -not -path './.local/*'); do node --check "$$f" || exit 1; done
`, "Add Makefile: make check is the gate"},
			{"index.html", `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + name + `</title>
</head>
<body>
<h1>` + name + `</h1>
</body>
</html>
`, "Add index.html"},
		}
	}
	return nil
}

// readme is a new repository's README: the name and the one line.
func readme(name, description string) string {
	return "# " + name + "\n\n" + strings.TrimSpace(description) + "\n"
}
