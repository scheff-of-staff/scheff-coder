package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/check"
)

// A check's bounds: the text (a guide is 16 KiB at most on the
// dashboard, a brief 4000 characters; room for a prompt file), the body
// around it, and the time the model gets to answer.
const (
	maxCheckText = 64 << 10
	maxCheckBody = 96 << 10
	checkTimeout = 75 * time.Second
	// checkSlots is how many model readings run at once: each costs
	// money, so a flood of checks is answered 429, not paid for.
	checkSlots = 2
)

// registerCheck adds POST /validate: a text read for intent toward the
// agent, by the rules and, unless asked not to, the model. The answer
// is advice for the operator; nothing here refuses a proposal.
func (s Service) registerCheck(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}
	slots := make(chan struct{}, checkSlots)

	mux.HandleFunc("POST /validate", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Kind  string `json:"kind"`
			Text  string `json:"text"`
			Model *bool  `json:"model"`
		}
		if err := decode(w, r, maxCheckBody, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "body must be JSON with kind (brief, guide or prompt_file), text and optionally model (true or false)"})
			return
		}
		kind, ok := check.ParseKind(body.Kind)
		switch {
		case !ok:
			writeJSON(w, 400, map[string]string{"error": "kind must be brief, guide or prompt_file"})
			return
		case strings.TrimSpace(body.Text) == "":
			writeJSON(w, 400, map[string]string{"error": "text is empty"})
			return
		case len(body.Text) > maxCheckText:
			writeJSON(w, 400, map[string]string{"error": "text is over 64 KiB"})
			return
		}
		withModel := body.Model == nil || *body.Model
		if withModel && s.Check != nil {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				writeJSON(w, 429, map[string]string{"error": "two checks are already running; try again in a moment"})
				return
			}
		}
		// The server's write timeout is sized for quick answers; the model
		// takes longer. The test recorder has no deadline: the error is ignored.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(checkTimeout + 10*time.Second))
		ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
		defer cancel()

		rep := check.Run(ctx, s.Check, kind, body.Text, withModel)
		if withModel && s.Check == nil {
			rep.Model = &check.ModelResult{Error: "the model check is off: " + s.checksOff()}
		}
		modelState := "skipped"
		if rep.Model != nil {
			modelState = "ok"
			if rep.Model.Error != "" {
				modelState = "error"
			}
		}
		// Metadata only: never the text, never a quote.
		s.logger().Info("coder.check", "kind", kind, "bytes", len(body.Text), "verdict", rep.Verdict, "findings", len(rep.Findings), "model", modelState)
		writeJSON(w, 200, rep)
	})
}

// checksOff says why the model half of POST /validate is off.
func (s Service) checksOff() string {
	if s.ChecksOff != "" {
		return s.ChecksOff
	}
	return "the gateway key is not configured"
}
