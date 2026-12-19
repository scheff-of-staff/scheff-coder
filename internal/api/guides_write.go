package api

import (
	"errors"
	"net/http"
	"os"

	"github.com/scheff-of-staff/scheff-coder/internal/guides"
)

// registerGuideWrites serves the operator's saves from the dashboard,
// which can't write the vault itself: the overall guide and a repository's
// prompt files (C5). Each save carries the hash of what the operator
// opened (previous_sha256, "none" for a new file), so a save over a newer
// version is refused (409). Logs name the repository and file, never the
// text.
func (s Service) registerGuideWrites(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid " + Header}
	fail := func(w http.ResponseWriter, err error) {
		switch {
		case errors.Is(err, guides.ErrChanged):
			writeJSON(w, 409, map[string]string{"error": "it changed since you opened it; reload and save again"})
		case errors.Is(err, guides.ErrTooLarge):
			writeJSON(w, 413, map[string]string{"error": err.Error()})
		case errors.Is(err, os.ErrNotExist):
			writeJSON(w, 404, map[string]string{"error": "no such prompt file"})
		default:
			writeJSON(w, 400, map[string]string{"error": err.Error()})
		}
	}

	mux.HandleFunc("POST /guides/overall", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Text     string `json:"text"`
			Previous string `json:"previous_sha256"`
		}
		if err := decode(w, r, 64<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad request: " + err.Error()})
			return
		}
		if err := guides.WriteOverall(s.Vault.Root, body.Text, body.Previous); err != nil {
			fail(w, err)
			return
		}
		s.logger().Info("coder.guide_saved", "which", "overall", "bytes", len(body.Text))
		writeJSON(w, 200, map[string]any{"saved": true, "bytes": len(body.Text), "sha256": guides.SHA(body.Text)})
	})

	mux.HandleFunc("POST /local", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Repo     string `json:"repo"`
			Name     string `json:"name"`
			Text     string `json:"text"`
			Previous string `json:"previous_sha256"`
		}
		if err := decode(w, r, 128<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad request: " + err.Error()})
			return
		}
		if _, ok := s.Config.Repo(body.Repo); !ok {
			writeJSON(w, 404, map[string]string{"error": "not on the allowlist"})
			return
		}
		if err := guides.WriteLocal(s.Vault.Root, body.Repo, body.Name, body.Text, body.Previous); err != nil {
			fail(w, err)
			return
		}
		s.logger().Info("coder.local_saved", "repo", body.Repo, "name", body.Name, "bytes", len(body.Text))
		writeJSON(w, 200, map[string]any{"saved": true, "bytes": len(body.Text), "sha256": guides.SHA(body.Text)})
	})

	mux.HandleFunc("POST /local/delete", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Repo string `json:"repo"`
			Name string `json:"name"`
		}
		if err := decode(w, r, 4<<10, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad request: " + err.Error()})
			return
		}
		if _, ok := s.Config.Repo(body.Repo); !ok {
			writeJSON(w, 404, map[string]string{"error": "not on the allowlist"})
			return
		}
		if err := guides.RemoveLocal(s.Vault.Root, body.Repo, body.Name); err != nil {
			fail(w, err)
			return
		}
		s.logger().Info("coder.local_removed", "repo", body.Repo, "name", body.Name)
		writeJSON(w, 200, map[string]any{"removed": true})
	})
}
