package sandbox

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Header carries the sandbox token on every call but /healthz.
const Header = "X-Sandbox-Token"

const maxBody = 1 << 20

// sourceReadTime is how long an upload of a run's source may take: longer
// than the server's read timeout, which suits the small JSON calls.
const sourceReadTime = 10 * time.Minute

// Server is the sandbox's HTTP face, for the service only (the internal
// network, one shared token).
type Server struct {
	Manager       *Manager
	Token         string // empty allows every call: local development only
	Version       string
	EngineVersion string
	Logger        *slog.Logger
}

// Handler routes the sandbox API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("PUT /run/{slug}/source", s.auth(s.source))
	mux.HandleFunc("POST /run", s.auth(s.start))
	mux.HandleFunc("GET /run/{slug}", s.auth(s.status))
	mux.HandleFunc("POST /run/{slug}/stop", s.auth(s.stop))
	mux.HandleFunc("GET /run/{slug}/bundle", s.auth(s.bundle))
	mux.HandleFunc("DELETE /run/{slug}", s.auth(s.remove))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	})
	return mux
}

func (s *Server) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(Header)), []byte(s.Token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		h(w, r)
	}
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	maxRuns := s.Manager.MaxRuns
	if maxRuns <= 0 {
		maxRuns = 1
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "version": s.Version, "engine_version": s.EngineVersion,
		"running": s.Manager.Running(), "max_runs": maxRuns, "prompt_version": PromptVersion,
	})
}

// source takes the repository the service fetched for a run: a git
// bundle, the only way code enters the sandbox.
func (s *Server) source(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(sourceReadTime))
	n, err := s.Manager.PutSource(slug, r.Body)
	switch {
	case errors.Is(err, ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrExists):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "exists"})
	case errors.Is(err, ErrTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "too large"})
	case err != nil:
		s.log().Error("sandbox.source", "slug", slug, "err", err.Error())
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not store"})
	default:
		s.log().Info("sandbox.source_stored", "slug", slug, "size_bytes", n)
		writeJSON(w, http.StatusOK, map[string]any{"stored": slug, "size_bytes": n})
	}
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	var spec RunSpec
	if err := decode(http.MaxBytesReader(w, r.Body, maxBody), &spec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request body"})
		return
	}
	st, err := s.Manager.Start(spec)
	switch {
	case errors.Is(err, ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrExists):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "exists"})
	case errors.Is(err, ErrFull):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "full"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start"})
	default:
		s.log().Info("sandbox.run_accepted", "slug", st.Slug, "repo", st.Repo, "base", st.Base)
		writeJSON(w, http.StatusAccepted, st)
	}
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	st, err := s.Manager.Status(r.PathValue("slug"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	switch err := s.Manager.Stop(slug); {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
	case errors.Is(err, ErrState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "finished"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not stop"})
	default:
		s.log().Info("sandbox.run_stop", "slug", slug)
		st, _ := s.Manager.Status(slug)
		writeJSON(w, http.StatusOK, st)
	}
}

func (s *Server) bundle(w http.ResponseWriter, r *http.Request) {
	path, err := s.Manager.BundlePath(r.PathValue("slug"))
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
	case errors.Is(err, ErrState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not finished"})
	case errors.Is(err, ErrNoBundle):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no commits"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "no bundle"})
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+r.PathValue("slug")+`.bundle"`)
		http.ServeFile(w, r, path)
	}
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	switch err := s.Manager.Delete(slug); {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
	case errors.Is(err, ErrState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "active"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete"})
	default:
		s.log().Info("sandbox.run_deleted", "slug", slug)
		writeJSON(w, http.StatusOK, map[string]string{"deleted": slug})
	}
}

// decode reads one JSON document, refusing unknown fields and trailing
// data.
func decode(body io.Reader, v any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v) //nolint:errcheck // the client went away
}
