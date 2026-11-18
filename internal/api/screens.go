package api

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"github.com/xenius/cpanel-migration/internal/verify"
)

// screens returns the visual check's manifest of a job; {"pages": []} when
// it has not run.
func (s *Server) screens(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	b, err := os.ReadFile(filepath.Join(s.cfg.ScreensDir(id), verify.Manifest))
	if errors.Is(err, fs.ErrNotExist) {
		writeJSON(w, http.StatusOK, map[string]any{"pages": []any{}})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

var reScreenFile = regexp.MustCompile(`^\d+-(source|target|diff)\.jpg$`)

// screenFile serves one screenshot of a job.
func (s *Server) screenFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	name := r.PathValue("file")
	if !ok || !reScreenFile.MatchString(name) {
		writeErr(w, http.StatusBadRequest, "bad screenshot name")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(s.cfg.ScreensDir(id), name))
}
