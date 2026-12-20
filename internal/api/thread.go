package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/thread"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// MaxReply is the longest operator message, in bytes.
const MaxReply = 4000

// liveTimeout bounds the sandbox status call behind GET /tasks/{slug}.
const liveTimeout = 3 * time.Second

// entry is one thread entry as the dashboard reads it.
type entry struct {
	At      string `json:"at"`
	Who     string `json:"who"`
	Brief   bool   `json:"brief,omitempty"`
	RunID   string `json:"run_id,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Meta    string `json:"meta,omitempty"`
	Text    string `json:"text"`
}

// live is a running task's progress: counts and timings from the sandbox,
// never the engine's words, the prompt or the key.
type live struct {
	State        string         `json:"state"`
	ElapsedMs    int64          `json:"elapsed_ms"`
	Turns        int            `json:"turns"`
	ToolCalls    int            `json:"tool_calls"`
	Tools        map[string]int `json:"tools,omitempty"`
	ToolErrors   int            `json:"tool_errors"`
	Denied       int            `json:"denied"`
	BudgetUSD    float64        `json:"budget_usd"`
	TimeLimitMin int            `json:"time_limit_min"`
	MaxTurns     int            `json:"max_turns"`
}

func toLive(st sandbox.Status) *live {
	l := &live{State: st.State, ElapsedMs: st.ElapsedMs, BudgetUSD: st.BudgetUSD, TimeLimitMin: st.TimeLimitMin, MaxTurns: st.MaxTurns}
	if e := st.Engine; e != nil {
		l.Turns = e.Events["assistant"]
		l.Tools = e.Tools
		for _, n := range e.Tools {
			l.ToolCalls += n
		}
		l.ToolErrors = e.ToolResults.Error
		l.Denied = e.DeniedEvents
	}
	return l
}

// load reads a coding project for a handler, answering 400, 404 or 500
// itself when it can't.
func (s Service) load(w http.ResponseWriter, slug, op string) (*vaultfs.Project, bool) {
	if !vaultfs.SlugRe.MatchString(slug) {
		writeJSON(w, 400, map[string]string{"error": "invalid slug"})
		return nil, false
	}
	p, err := s.Vault.Load(slug)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, vaultfs.ErrNotCoding) {
			writeJSON(w, 404, map[string]string{"error": "coding project not found"})
			return nil, false
		}
		s.logger().Error("coder."+op+"_read", "slug", slug, "err", err.Error())
		writeJSON(w, 500, map[string]string{"error": "could not read the project"})
		return nil, false
	}
	return p, true
}

func notYourTurn(w http.ResponseWriter, p *vaultfs.Project, what string) {
	writeJSON(w, 409, map[string]string{"error": "project is " + p.Status + "; " + what, "coding_status": p.Status})
}

// briefEntry is the thread's first entry, written by whoever starts the
// file: the brief, dated when it was approved.
func briefEntry(p *vaultfs.Project, now time.Time) string {
	at := now
	for _, k := range []string{"approved_at", "created"} {
		if t, err := time.Parse(time.RFC3339, p.FM[k]); err == nil {
			at = t
			break
		}
	}
	return thread.Entry{At: at, Who: thread.Operator, Brief: true, Text: p.Request}.Markdown()
}

func (s Service) registerThread(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}

	// POST /reply: the operator's message on their turn. It goes into the
	// thread and the task is queued for its next run.
	mux.HandleFunc("POST /reply", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug            string  `json:"slug"`
			Message         string  `json:"message"`
			ThreadBudgetUSD float64 `json:"thread_budget_usd"`
			Model           *string `json:"model"`
			Effort          *string `json:"effort"`
		}
		if err := decode(w, r, 32<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with slug, message and optionally thread_budget_usd, model, effort"})
			return
		}
		msg := strings.TrimSpace(body.Message)
		switch {
		case msg == "" || len(msg) > MaxReply:
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("message must be 1 to %d characters", MaxReply)})
			return
		case strings.ContainsRune(msg, 0):
			writeJSON(w, 400, map[string]string{"error": "message contains a NUL byte"})
			return
		}
		if msg := s.badRunSettings(body.Model, body.Effort); msg != "" {
			writeJSON(w, 400, map[string]string{"error": msg})
			return
		}
		p, ok := s.load(w, body.Slug, "reply")
		if !ok {
			return
		}
		if !vaultfs.YourTurn(p.Status) {
			notYourTurn(w, p, "a reply waits for the operator's turn")
			return
		}
		now := s.now()
		fields := map[string]string{"auto_runs": "0", "your_turn_since": `""`, "replied_at": now.Format(time.RFC3339)}
		if body.Model != nil {
			fields["model"] = vaultfs.Quote(*body.Model)
		}
		if body.Effort != nil {
			fields["effort"] = vaultfs.Quote(*body.Effort)
		}
		if b := body.ThreadBudgetUSD; b != 0 {
			if b <= p.SpendUSD || b > s.Config.ThreadBudgetCeilingUSD {
				writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("thread_budget_usd must be above the $%.2f spent and at most %g", p.SpendUSD, s.Config.ThreadBudgetCeilingUSD)})
				return
			}
			fields["thread_budget_usd"] = fmt.Sprint(b)
		}
		budget := p.ThreadBudgetUSD
		if body.ThreadBudgetUSD != 0 {
			budget = body.ThreadBudgetUSD
		}
		if budget = s.Config.ThreadBudget(budget); budget-p.SpendUSD < config.MinRunUSD {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("the thread's budget is spent ($%.2f of $%.2f); raise thread_budget_usd to go on", p.SpendUSD, budget)})
			return
		}
		var text strings.Builder
		if _, err := s.Vault.ReadCodingFile(body.Slug, "thread.md"); errors.Is(err, os.ErrNotExist) {
			text.WriteString(briefEntry(p, now))
		}
		text.WriteString(thread.Entry{At: now, Who: thread.Operator, Text: msg}.Markdown())
		from, err := s.Vault.Reply(body.Slug, thread.Header(body.Slug, p.Title), text.String(), fields, "reply from "+p.Status)
		switch {
		case errors.Is(err, vaultfs.ErrState):
			notYourTurn(w, &vaultfs.Project{Status: from}, "a reply waits for the operator's turn")
			return
		case err != nil:
			s.logger().Error("coder.reply_write", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not record the reply"})
			return
		}
		queued := false
		if s.Enqueue != nil {
			queued = s.Enqueue(body.Slug)
		}
		s.logger().Info("coder.reply", "slug", body.Slug, "from", from, "bytes", len(msg), "thread_budget_usd", body.ThreadBudgetUSD, "model", deref(body.Model), "effort", deref(body.Effort), "queued", queued)
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "coding_status": vaultfs.StatusApproved, "queued": queued})
	})

	// POST /close: the operator ends the thread on their turn (or drops a
	// proposal). The branch and the pull request stay as they are.
	mux.HandleFunc("POST /close", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug string `json:"slug"`
		}
		if err := decode(w, r, 4096, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": `body must be {"slug": "<project-slug>"}`})
			return
		}
		p, ok := s.load(w, body.Slug, "close")
		if !ok {
			return
		}
		if !vaultfs.YourTurn(p.Status) && p.Status != vaultfs.StatusProposed {
			notYourTurn(w, p, "only a proposal or a task on the operator's turn can be closed")
			return
		}
		err := s.Vault.Transition(body.Slug, p.Status, vaultfs.StatusDone, map[string]string{"closed_at": s.now().Format(time.RFC3339)}, "closed")
		switch {
		case errors.Is(err, vaultfs.ErrState):
			notYourTurn(w, p, "it changed while closing; reload")
			return
		case err != nil:
			s.logger().Error("coder.close_write", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not update the project"})
			return
		}
		s.logger().Info("coder.close", "slug", body.Slug, "from", p.Status)
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "coding_status": vaultfs.StatusDone})
	})

	// POST /stop: ask the sandbox to stop a working run. The run ends as
	// it would at its limits: work so far is committed and comes back.
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug string `json:"slug"`
		}
		if err := decode(w, r, 4096, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": `body must be {"slug": "<project-slug>"}`})
			return
		}
		p, ok := s.load(w, body.Slug, "stop")
		if !ok {
			return
		}
		if p.Status != vaultfs.StatusPreparing && p.Status != vaultfs.StatusWorking {
			notYourTurn(w, p, "only a running task can be stopped")
			return
		}
		if s.Stop == nil {
			writeJSON(w, 503, map[string]string{"error": "runs are off; there is nothing to stop"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if err := s.Stop(ctx, body.Slug); err != nil {
			s.logger().Warn("coder.stop_refused", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 409, map[string]string{"error": "the sandbox has no such run (still starting, or already finishing); try again shortly",
				"coding_status": p.Status})
			return
		}
		s.logger().Info("coder.stop", "slug", body.Slug)
		writeJSON(w, 202, map[string]any{"slug": body.Slug, "stopping": true})
	})

	// POST /settings: the model and effort the next run uses, before
	// approval or on the operator's turn. Either may be left out to keep it.
	mux.HandleFunc("POST /settings", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug   string  `json:"slug"`
			Model  *string `json:"model"`
			Effort *string `json:"effort"`
		}
		if err := decode(w, r, 4<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with slug and model, effort or both"})
			return
		}
		if body.Model == nil && body.Effort == nil {
			writeJSON(w, 400, map[string]string{"error": "give model, effort or both"})
			return
		}
		if msg := s.badRunSettings(body.Model, body.Effort); msg != "" {
			writeJSON(w, 400, map[string]string{"error": msg})
			return
		}
		p, ok := s.load(w, body.Slug, "settings")
		if !ok {
			return
		}
		model, effort := p.Model, p.Effort
		if model == "" {
			model = s.Config.Model
		}
		if body.Model != nil {
			model = *body.Model
		}
		if body.Effort != nil {
			effort = *body.Effort
		}
		err := s.Vault.SetRunSettings(body.Slug, model, effort)
		switch {
		case errors.Is(err, vaultfs.ErrState):
			notYourTurn(w, p, "the model and effort change before approval or on the operator's turn")
			return
		case err != nil:
			s.logger().Error("coder.settings_write", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not update the project"})
			return
		}
		s.logger().Info("coder.settings", "slug", body.Slug, "model", model, "effort", effort)
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "model": model, "effort": effort})
	})

	// POST /request: edit the brief while the task is proposed.
	mux.HandleFunc("POST /request", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug   string `json:"slug"`
			Prompt string `json:"prompt"`
		}
		if err := decode(w, r, 64<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with slug and prompt"})
			return
		}
		prompt, err := config.ValidPrompt(body.Prompt)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		p, ok := s.load(w, body.Slug, "request")
		if !ok {
			return
		}
		err = s.Vault.SetRequest(body.Slug, prompt)
		switch {
		case errors.Is(err, vaultfs.ErrState):
			notYourTurn(w, p, "the brief can change only while proposed; reply instead")
			return
		case err != nil:
			s.logger().Error("coder.request_write", "slug", body.Slug, "err", err.Error())
			writeJSON(w, 500, map[string]string{"error": "could not update the project"})
			return
		}
		s.logger().Info("coder.request", "slug", body.Slug, "bytes", len(prompt))
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "coding_status": vaultfs.StatusProposed})
	})

	// GET /tasks/{slug}: one task with its brief, its thread and, while it
	// runs, the run's live numbers.
	mux.HandleFunc("GET /tasks/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		slug := r.PathValue("slug")
		p, ok := s.load(w, slug, "task")
		if !ok {
			return
		}
		entries := []entry{}
		doc, err := s.Vault.ReadCodingFile(slug, "thread.md")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logger().Warn("coder.thread_read", "slug", slug, "err", err.Error())
		}
		for _, e := range thread.Parse(doc) {
			entries = append(entries, entry{At: e.At.Format(time.RFC3339), Who: e.Who, Brief: e.Brief, RunID: e.RunID, Outcome: e.Outcome, Meta: e.Meta, Text: e.Text})
		}
		var lv *live
		if s.Live != nil && (p.Status == vaultfs.StatusPreparing || p.Status == vaultfs.StatusWorking) {
			ctx, cancel := context.WithTimeout(r.Context(), liveTimeout)
			st, err := s.Live(ctx, slug)
			cancel()
			if err == nil {
				lv = toLive(st)
			}
		}
		writeJSON(w, 200, map[string]any{"task": s.toTask(p), "request": p.Request, "your_turn": vaultfs.YourTurn(p.Status),
			"choices": map[string]any{"models": s.Config.Models, "efforts": config.Efforts},
			"thread":  entries, "live": lv})
	})
}

// badRunSettings checks a requested model and effort against the
// settings; "" when both are fine (or absent). The message never repeats
// the value.
func (s Service) badRunSettings(model, effort *string) string {
	if model != nil && !s.Config.ValidModel(*model) {
		return fmt.Sprintf("model must be one of %q", s.Config.Models)
	}
	if effort != nil && !config.ValidEffort(*effort) {
		return fmt.Sprintf("effort must be one of %q", config.Efforts)
	}
	return ""
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
