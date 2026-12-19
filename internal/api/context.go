package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"path"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/guides"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

// textInfo describes one of the operator's texts by size and hash.
type textInfo struct {
	Present bool   `json:"present"`
	Bytes   int    `json:"bytes,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Error   string `json:"error,omitempty"`
}

type projectInfo struct {
	Sent bool   `json:"sent"`
	Base string `json:"base"`
	textInfo
	// Text is the repository's CLAUDE.md on the base: the one text the
	// dashboard can't read itself.
	Text string `json:"text,omitempty"`
}

type localInfo struct {
	Name   string `json:"name"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type contextCaps struct {
	GuideBytes int `json:"guide_bytes"`
	LocalFiles int `json:"local_files"`
	LocalBytes int `json:"local_bytes"`
}

type contextResponse struct {
	Repo        string      `json:"repo"`
	Overall     textInfo    `json:"overall"`
	Project     projectInfo `json:"project"`
	LocalFolder string      `json:"local_folder"`
	Local       []localInfo `json:"local"`
	LocalError  string      `json:"local_error,omitempty"`
	Caps        contextCaps `json:"caps"`
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// registerContext serves GET /context?repo=owner/name: what the next run
// on an allowlisted repository would be sent besides its brief (C5): the
// overall guide and the prompt files by size and hash (the dashboard
// holds their text), and the repository's CLAUDE.md from its default
// base, text included. A text that can't be read or is over its cap is
// reported in its place; the answer is still 200.
func (s Service) registerContext(mux *http.ServeMux) {
	mux.HandleFunc("GET /context", func(w http.ResponseWriter, r *http.Request) {
		if !authed(s.Tokens, r) {
			writeJSON(w, 401, map[string]string{"error": "missing or invalid " + Header})
			return
		}
		name := r.URL.Query().Get("repo")
		if name == "" {
			writeJSON(w, 400, map[string]string{"error": "repo is required"})
			return
		}
		repo, ok := s.Config.Repo(name)
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "not on the allowlist"})
			return
		}
		folder, err := guides.LocalFolder(repo.Name)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "not on the allowlist"})
			return
		}
		out := contextResponse{Repo: repo.Name, LocalFolder: path.Join(guides.Dir, "local", folder), Local: []localInfo{},
			Caps: contextCaps{GuideBytes: sandbox.MaxGuide, LocalFiles: sandbox.MaxLocalFiles, LocalBytes: sandbox.MaxLocal}}

		if f, err := guides.Overall(s.Vault.Root); err != nil {
			out.Overall.Error = err.Error()
		} else if f != nil {
			out.Overall = textInfo{Present: true, Bytes: len(f.Text), SHA256: sha(f.Text)}
		}

		if files, err := guides.Local(s.Vault.Root, repo.Name); err != nil {
			out.LocalError = err.Error()
		} else {
			for _, f := range files {
				out.Local = append(out.Local, localInfo{Name: f.Name, Bytes: len(f.Text), SHA256: sha(f.Text)})
			}
		}

		out.Project = projectInfo{Sent: repo.SendsGuide(), Base: repo.Base}
		switch {
		case !out.Project.Sent:
		case s.ProjectGuide == nil:
			out.Project.Error = "runs are off, so GitHub can't be read"
		default:
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			text, found, err := s.ProjectGuide(ctx, repo.Name, repo.Base)
			cancel()
			switch {
			case err != nil:
				out.Project.Error = err.Error()
			case found:
				out.Project.textInfo = textInfo{Present: true, Bytes: len(text), SHA256: sha(text)}
				out.Project.Text = text
			}
		}
		s.logger().Info("coder.context", "repo", repo.Name, "overall", out.Overall.Present, "project", out.Project.Present,
			"local_files", len(out.Local), "problems", out.Overall.Error != "" || out.Project.Error != "" || out.LocalError != "")
		writeJSON(w, 200, out)
	})
}
