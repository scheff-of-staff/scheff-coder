package projects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// Request is what the New project form sends.
type Request struct {
	Name        string `json:"name"`
	Description string `json:"description"` // one line, the README's
	ClaudeMD    string `json:"claude_md"`   // the project's guide, the operator's text
	Stack       string `json:"stack"`
	// An optional first task, proposed on the new repository (it still
	// waits for Approve). The title defaults to "<name>: first task".
	FirstTaskTitle string `json:"first_task_title"`
	FirstTask      string `json:"first_task"`
	// An optional project brief: the operator's longer spec for the whole
	// project, committed as docs/brief.md beside the guide.
	ProjectBrief string `json:"project_brief"`
}

const (
	maxGuide       = 16 << 10
	maxBrief       = 64 << 10
	maxDescription = 200
	maxTitle       = 200
)

var (
	// ErrRequest is a request the form got wrong (a 400).
	ErrRequest = errors.New("request")
	// ErrTaken is a repository by that name that isn't one of ours (a 409).
	ErrTaken = errors.New("a repository by that name exists already and the service didn't make it")
	// ErrStep is a step that failed; Create again picks up there (a 502).
	ErrStep = errors.New("step")
	// ErrTaskExists is Propose's answer when the first task's slug is taken.
	ErrTaskExists = errors.New("a task by that name exists")
)

// Validate trims the request and checks it. The error is fit for a 400.
func (r *Request) Validate() error {
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.Join(strings.Fields(r.Description), " ")
	r.ClaudeMD = strings.TrimRight(r.ClaudeMD, " \t\r\n")
	r.FirstTaskTitle = strings.Join(strings.Fields(r.FirstTaskTitle), " ")
	r.FirstTask = strings.TrimSpace(r.FirstTask)
	r.ProjectBrief = strings.TrimRight(r.ProjectBrief, " \t\r\n")
	switch {
	case !github.NameRe.MatchString(r.Name):
		return fmt.Errorf("%w: name is 1 to 100 lower-case letters, digits and hyphens, starting with a letter or digit", ErrRequest)
	case r.Description == "" || utf8.RuneCountInString(r.Description) > maxDescription:
		return fmt.Errorf("%w: description is one line, 1 to %d characters", ErrRequest, maxDescription)
	case r.ClaudeMD == "" || len(r.ClaudeMD) > maxGuide:
		return fmt.Errorf("%w: claude_md is 1 to %d bytes", ErrRequest, maxGuide)
	case !utf8.ValidString(r.ClaudeMD) || strings.ContainsRune(r.ClaudeMD, 0) || !utf8.ValidString(r.Description):
		return fmt.Errorf("%w: text must be UTF-8 without NUL", ErrRequest)
	case utf8.RuneCountInString(r.FirstTaskTitle) > maxTitle:
		return fmt.Errorf("%w: first_task_title is up to %d characters", ErrRequest, maxTitle)
	case len(r.ProjectBrief) > maxBrief:
		return fmt.Errorf("%w: project_brief is up to %d bytes", ErrRequest, maxBrief)
	case !utf8.ValidString(r.ProjectBrief) || strings.ContainsRune(r.ProjectBrief, 0):
		return fmt.Errorf("%w: project_brief must be UTF-8 without NUL", ErrRequest)
	}
	if _, ok := StackByID(r.Stack); !ok {
		return fmt.Errorf("%w: stack is one of go, node, python, site", ErrRequest)
	}
	if r.FirstTask != "" {
		prompt, err := config.ValidPrompt(r.FirstTask)
		if err != nil {
			return fmt.Errorf("%w: first_task: %v", ErrRequest, err)
		}
		r.FirstTask = prompt
	}
	if r.FirstTaskTitle == "" {
		r.FirstTaskTitle = r.Name + ": first task"
	}
	return nil
}

// Step is one step of Create and how it went: done, skipped (already
// so), failed, or pending (not reached).
type Step struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Note  string `json:"note,omitempty"`
}

// StepNames are the steps in order.
var StepNames = []string{"reach", "name", "create", "files", "protect", "list", "task"}

// Result is how far Create got.
type Result struct {
	Repo     string `json:"repo"`
	URL      string `json:"url,omitempty"`
	Base     string `json:"base"`
	Steps    []Step `json:"steps"`
	Slug     string `json:"slug,omitempty"` // the first task, when proposed
	Complete bool   `json:"complete"`
}

// Propose proposes the first task on repo and returns its slug, or
// ErrTaskExists when a task by that slug exists.
type Propose func(ctx context.Context, repo, title, prompt string) (string, error)

// Creator runs Create, one at a time.
type Creator struct {
	Maker *github.Maker
	Store *Store
	// Reach says whether the coding App (the one that runs tasks) could
	// reach a repository made on owner now; a project it can't reach
	// would fail at its first run. See Reach in reach.go.
	Reach  func(owner string) error
	Now    func() time.Time
	Logger *slog.Logger
	mu     sync.Mutex
}

func (c *Creator) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now().UTC()
}

func (c *Creator) log() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}

type run struct {
	c   *Creator
	res Result
}

func (r *run) step(name, state, note string) {
	r.res.Steps = append(r.res.Steps, Step{Name: name, State: state, Note: note})
	r.c.log().Info("coder.project_step", "repo", r.res.Repo, "step", name, "state", state)
}

// fail stops at a step. note is the step's, in words for the operator;
// err is the cause in the words of whoever refused, nil when the note is
// the whole of it.
func (r *run) fail(name, note string, err error) (Result, error) {
	r.step(name, "failed", note)
	said := name + ": " + note
	cause := note
	if err != nil {
		cause = err.Error()
		said += ": " + cause
	}
	r.c.log().Error("coder.project_failed", "repo", r.res.Repo, "step", name, "err", cause)
	for _, n := range StepNames {
		if !r.has(n) {
			r.res.Steps = append(r.res.Steps, Step{Name: n, State: "pending"})
		}
	}
	return r.res, fmt.Errorf("%w %s", ErrStep, said)
}

func (r *run) has(name string) bool {
	for _, s := range r.res.Steps {
		if s.Name == name {
			return true
		}
	}
	return false
}

// Create makes the project. It is resumable: a repository the service
// made earlier is taken up where its record says it stopped; a
// repository nobody recorded is ErrTaken, never touched.
func (c *Creator) Create(ctx context.Context, req Request, propose Propose) (Result, error) {
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	if c.Maker == nil || c.Store == nil || c.Reach == nil || propose == nil {
		return Result{}, errors.New("projects: the creator is not wired")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	owner := c.Maker.Owner
	full := owner + "/" + req.Name
	stack, _ := StackByID(req.Stack)
	r := &run{c: c, res: Result{Repo: full, Base: "main"}}

	// 1. reach: the coding App must be able to run on the new project.
	if err := c.Reach(owner); err != nil {
		return r.fail("reach", ReachNote(owner, err), reachCause(err))
	}
	r.step("reach", "done", "the coding App reaches "+owner)

	// 2. name: ours, someone else's, or free.
	exists, err := c.Maker.RepoExists(ctx, req.Name)
	if err != nil {
		return r.fail("name", "could not check the name on GitHub", err)
	}
	rec, known := c.Store.Get(full)
	switch {
	case exists && !known:
		r.step("name", "failed", "a repository by that name exists already and the service didn't make it")
		return r.res, ErrTaken
	case exists:
		r.step("name", "done", "the repository is one of ours, made "+rec.CreatedAt)
		r.res.URL, r.res.Base = rec.URL, rec.Base
		r.step("create", "skipped", "the repository exists")
	default:
		if known {
			r.step("name", "done", "recorded but not on GitHub; made again")
		} else {
			r.step("name", "done", "free")
		}
		// The record first, so a repository is never left unowned.
		rec = Record{Name: full, Base: "main", Stack: stack.ID, Check: stack.Check, Allow: stack.Allow, CreatedAt: c.now().Format(time.RFC3339)}
		if err := c.Store.Put(rec); err != nil {
			return r.fail("create", "could not record the repository before making it", err)
		}
		made, err := c.Maker.CreateRepo(ctx, req.Name, req.Description)
		if err != nil {
			return r.fail("create", "GitHub refused to create the repository", err)
		}
		rec.URL, rec.Base = made.URL, made.DefaultBranch
		if err := c.Store.Put(rec); err != nil {
			return r.fail("create", "could not record the repository", err)
		}
		r.res.URL, r.res.Base = rec.URL, rec.Base
		r.step("create", "done", "private, empty, at "+made.URL)
	}

	// 3. files: README first (it starts the branch), the guide, the brief
	// when there is one, then the stack's files. Each is one commit; one
	// already there is left alone.
	files := []File{
		{"README.md", readme(req.Name, req.Description), "Add README"},
		{"CLAUDE.md", req.ClaudeMD + "\n", "Add CLAUDE.md, the project's guide"},
	}
	if req.ProjectBrief != "" {
		files = append(files, File{"docs/brief.md", req.ProjectBrief + "\n", "Add docs/brief.md, the project's brief"})
	}
	files = append(files, stack.Files(req.Name)...)
	written, present := 0, 0
	for _, f := range files {
		if rec.has(f.Path) {
			present++
			continue
		}
		there, err := c.Maker.FileExists(ctx, req.Name, rec.Base, f.Path)
		if err != nil {
			return r.fail("files", "could not look for "+f.Path, err)
		}
		if !there {
			if err := c.Maker.PutFile(ctx, req.Name, rec.Base, f.Path, f.Message, []byte(f.Content)); err != nil {
				return r.fail("files", "could not write "+f.Path, err)
			}
			written++
		} else {
			present++
		}
		rec.Files = append(rec.Files, f.Path)
		if err := c.Store.Put(rec); err != nil {
			return r.fail("files", "could not record "+f.Path, err)
		}
	}
	r.step("files", "done", fmt.Sprintf("%d written, %d already there", written, present))

	// 4. protect: the base branch takes changes by pull request only.
	if rec.Protected {
		r.step("protect", "skipped", rec.Base+" is protected")
	} else {
		protected, err := c.Maker.Protected(ctx, req.Name, rec.Base)
		if err != nil {
			return r.fail("protect", "could not read "+rec.Base+"'s protection", err)
		}
		if !protected {
			if err := c.Maker.Protect(ctx, req.Name, rec.Base); err != nil {
				return r.fail("protect", "GitHub refused to protect "+rec.Base, err)
			}
		}
		rec.Protected = true
		if err := c.Store.Put(rec); err != nil {
			return r.fail("protect", "could not record the protection", err)
		}
		r.step("protect", "done", rec.Base+" takes pull requests only, administrators included")
	}

	// 5. list: on the allowlist from now on.
	if rec.Complete {
		r.step("list", "skipped", "on the allowlist")
	} else {
		rec.Complete = true
		if err := c.Store.Put(rec); err != nil {
			return r.fail("list", "could not put the repository on the allowlist", err)
		}
		r.step("list", "done", "on the allowlist, check "+strings.Join(rec.Check, " && "))
	}

	// 6. task: the first task, if any.
	if req.FirstTask == "" {
		r.step("task", "skipped", "no first task")
	} else {
		slug, err := propose(ctx, full, req.FirstTaskTitle, req.FirstTask)
		switch {
		case errors.Is(err, ErrTaskExists):
			r.step("task", "skipped", "a task "+slug+" exists")
			r.res.Slug = slug
		case err != nil:
			return r.fail("task", "the first task was not proposed", err)
		default:
			r.res.Slug = slug
			r.step("task", "done", "proposed "+slug+"; it waits for Approve")
		}
	}
	r.res.Complete = true
	return r.res, nil
}
