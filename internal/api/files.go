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
	return (r.Method == http.MethodPost &&
		(p == "/api/v1/chat/files" || (strings.HasPrefix(p, "/api/v1/sessions/") && strings.HasSuffix(p, "/files")))) ||
		// The Files screen saves a file as the body.
		(r.Method == http.MethodPut && strings.HasPrefix(p, "/api/v1/projects/") &&
			(strings.HasSuffix(p, "/files/file") || strings.HasSuffix(p, "/env/file")))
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
