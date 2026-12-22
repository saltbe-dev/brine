package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/LucasUltremare/brine/internal/session"
)

// isUpload reports whether a request carries a file: those may be bigger
// than the JSON the other routes take.
func isUpload(r *http.Request) bool {
	p := r.URL.Path
	inSession := strings.HasPrefix(p, "/api/v1/sessions/")
	return (r.Method == http.MethodPost && (p == "/api/v1/chat/files" || (inSession && strings.HasSuffix(p, "/files")))) ||
		(r.Method == http.MethodPut && inSession && strings.HasSuffix(p, "/work/file"))
}

// readUpload reads the request's body as one file.
func readUpload(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(r.Body)
	var big *http.MaxBytesError
	if errors.As(err, &big) {
		return nil, errors.Join(session.ErrBadRequest, errors.New("the file is too big (at most 20 MB)"))
	}
	if err != nil {
		return nil, errors.Join(session.ErrBadRequest, err)
	}
	return b, nil
}

// addSessionFile: POST /api/v1/sessions/{id}/files?name=… with the file as
// the body. Answers its path in the session's container.
func (s *Server) addSessionFile(w http.ResponseWriter, r *http.Request) {
	s.addFile(w, r, r.PathValue("id"))
}

// addChatFile is the same for Brine's chat: the file goes to Brine's machine.
func (s *Server) addChatFile(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	x, err := s.M.BrineMachine(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	s.addFile(w, r, x.ID)
}

func (s *Server) addFile(w http.ResponseWriter, r *http.Request, id string) {
	data, err := readUpload(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	p, err := s.M.AddFile(r.Context(), id, r.URL.Query().Get("name"), data)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"path": p, "size": len(data)})
}

// The Files tab (session/workfiles.go). The path is in the query, so the
// audit log records it.

func (s *Server) listWork(w http.ResponseWriter, r *http.Request) {
	l, more, err := s.M.ListWork(r.Context(), r.PathValue("id"), r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"entries": l, "truncated": more})
}

func (s *Server) readWork(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	// A view-only device sees the code, never a .env's secrets.
	if session.IsEnvFile(p) && IdentityFrom(r.Context()).ReadOnly {
		writeJSON(w, 403, map[string]string{"error": "this device can only view: .env files stay closed"})
		return
	}
	f, err := s.M.ReadWork(r.Context(), r.PathValue("id"), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, f)
}

// writeWork: PUT …/work/file?path=…&version=… with the content as the body.
// No version: a new file; version=any overwrites.
func (s *Server) writeWork(w http.ResponseWriter, r *http.Request) {
	data, err := readUpload(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	v, committable, err := s.M.WriteWork(r.Context(), r.PathValue("id"), q.Get("path"), q.Get("version"), data)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"version": v, "committable": committable})
}

func (s *Server) makeWorkDir(w http.ResponseWriter, r *http.Request) {
	s.workDone(w, s.M.MakeWorkDir(r.Context(), r.PathValue("id"), r.URL.Query().Get("path")))
}

func (s *Server) moveWork(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.workDone(w, s.M.MoveWork(r.Context(), r.PathValue("id"), q.Get("path"), q.Get("to")))
}

func (s *Server) deleteWork(w http.ResponseWriter, r *http.Request) {
	s.workDone(w, s.M.DeleteWork(r.Context(), r.PathValue("id"), r.URL.Query().Get("path")))
}

func (s *Server) workDone(w http.ResponseWriter, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
