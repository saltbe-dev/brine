package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/LucasUltremare/brine/internal/projfiles"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// The project's Files screen (internal/projfiles, docs/files-tab.md). Paths
// are in the query, so the audit log records them.

func (s *Server) filesRoutes(mux *http.ServeMux) {
	const p, e = "/api/v1/projects/{id}/files", "/api/v1/projects/{id}/env"
	a := func(action string, h http.HandlerFunc, detail ...string) http.HandlerFunc {
		return s.auditedFunc(action, s.projectTarget, h, detail...)
	}
	mux.HandleFunc("GET "+p, s.filesOpen)
	mux.HandleFunc("GET "+p+"/tree", s.filesTree)
	mux.HandleFunc("GET "+p+"/file", s.filesRead)
	mux.HandleFunc("GET "+p+"/diff", s.filesDiff)
	mux.HandleFunc("PUT "+p+"/file", a("edit_project_file", s.filesWrite, "path"))
	mux.HandleFunc("DELETE "+p+"/file", a("delete_project_file", s.filesDelete, "path"))
	mux.HandleFunc("POST "+p+"/dir", a("make_project_folder", s.filesMkdir, "path"))
	mux.HandleFunc("POST "+p+"/move", a("rename_project_file", s.filesMove, "path", "to"))
	mux.HandleFunc("POST "+p+"/discard", a("discard_project_draft", s.filesDiscard, "path"))
	mux.HandleFunc("POST "+p+"/bring-in", a("bring_main_into_draft", s.filesBringIn))
	mux.HandleFunc("POST "+p+"/resolve", a("resolve_project_conflict", s.filesResolve, "path", "side"))
	mux.HandleFunc("POST "+p+"/send", s.filesSend)
	mux.HandleFunc("GET "+e, s.envList)
	mux.HandleFunc("GET "+e+"/file", s.envRead)
	mux.HandleFunc("PUT "+e+"/file", a("edit_project_env", s.envWrite, "path"))
	mux.HandleFunc("DELETE "+e+"/file", a("delete_project_env", s.envDelete, "path"))
	mux.HandleFunc("POST "+e+"/apply", a("apply_project_env", s.envApply))
	mux.HandleFunc("GET /api/v1/sessions/{id}/main-news", s.mainNews)
	mux.HandleFunc("POST /api/v1/sessions/{id}/main-news/bring", s.auditedFunc("bring_main_into_session", s.sessionTarget, s.mainNewsBring))
	mux.HandleFunc("POST /api/v1/sessions/{id}/main-news/dismiss", s.mainNewsDismiss)
}

// projectTarget names the project in the path.
func (s *Server) projectTarget(r *http.Request) string {
	v := r.PathValue("id")
	if p, err := s.M.Store().Project(r.Context(), v); err == nil {
		return p.Name
	}
	return v
}

func (s *Server) needFiles(w http.ResponseWriter) bool {
	if s.Files == nil {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("the Files screen is not available")))
		return false
	}
	return true
}

// files runs f and answers its result as JSON (204 for nil).
func (s *Server) files(w http.ResponseWriter, f func() (any, error)) {
	if !s.needFiles(w) {
		return
	}
	v, err := f()
	if err != nil {
		code := ""
		switch {
		case errors.Is(err, projfiles.ErrProtected):
			code = "protected"
		case errors.Is(err, projfiles.ErrBehind):
			code = "behind"
		case errors.Is(err, projfiles.ErrNoRemote):
			code = "no_remote"
		}
		if code != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": code})
			return
		}
		writeErr(w, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, 200, v)
}

func q(r *http.Request, k string) string { return r.URL.Query().Get(k) }

func (s *Server) filesOpen(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		// fetch=0: after an edit, the state without reading the remote.
		if q(r, "fetch") == "0" {
			return s.Files.Status(r.Context(), r.PathValue("id"))
		}
		return s.Files.Open(r.Context(), r.PathValue("id"))
	})
}

func (s *Server) filesTree(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		l, more, err := s.Files.List(r.Context(), r.PathValue("id"), q(r, "path"))
		return map[string]any{"entries": l, "truncated": more}, err
	})
}

func (s *Server) filesRead(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return s.Files.Read(r.Context(), r.PathValue("id"), q(r, "path")) })
}

func (s *Server) filesDiff(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return s.Files.Diff(r.Context(), r.PathValue("id")) })
}

func (s *Server) filesWrite(w http.ResponseWriter, r *http.Request) {
	data, err := readUpload(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.files(w, func() (any, error) {
		v, err := s.Files.Write(r.Context(), r.PathValue("id"), q(r, "path"), q(r, "version"), data)
		return map[string]string{"version": v}, err
	})
}

func (s *Server) filesDelete(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return nil, s.Files.Delete(r.Context(), r.PathValue("id"), q(r, "path")) })
}

func (s *Server) filesMkdir(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return nil, s.Files.Mkdir(r.Context(), r.PathValue("id"), q(r, "path")) })
}

func (s *Server) filesMove(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		return nil, s.Files.Move(r.Context(), r.PathValue("id"), q(r, "path"), q(r, "to"))
	})
}

func (s *Server) filesDiscard(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return s.Files.Discard(r.Context(), r.PathValue("id"), q(r, "path")) })
}

func (s *Server) filesBringIn(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return s.Files.BringIn(r.Context(), r.PathValue("id")) })
}

func (s *Server) filesResolve(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		return s.Files.Resolve(r.Context(), r.PathValue("id"), q(r, "path"), q(r, "side"))
	})
}

// filesSend commits the draft and pushes it. Pressing Send in the review is
// the person's own decision to push, as with Publish in a session: it is
// audited, not sent for approval again.
func (s *Server) filesSend(w http.ResponseWriter, r *http.Request) {
	var req projfiles.SendRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s.files(w, func() (any, error) {
		sent, err := s.Files.Send(r.Context(), r.PathValue("id"), req, who(r))
		outcome, detail := "ok", "to main"
		if req.AsBranch {
			detail = "as a branch with a pull request"
		}
		if err != nil {
			outcome = "failed: " + err.Error()
		} else {
			detail = strings.TrimSpace(sent.Commit[:min(12, len(sent.Commit))] + " " + sent.Branch + " " + sent.PR + ": " + sent.Title)
		}
		s.auditUser(r.Context(), who(r), "send_project_files", s.projectTarget(r), detail, outcome)
		return sent, err
	})
}

func (s *Server) envList(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		l, err := s.Files.EnvList(r.Context(), r.PathValue("id"))
		return map[string]any{"files": l}, err
	})
}

func (s *Server) envRead(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return s.Files.EnvRead(r.Context(), r.PathValue("id"), q(r, "path")) })
}

func (s *Server) envWrite(w http.ResponseWriter, r *http.Request) {
	data, err := readUpload(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.files(w, func() (any, error) {
		v, err := s.Files.EnvWrite(r.Context(), r.PathValue("id"), q(r, "path"), q(r, "version"), data)
		return map[string]string{"version": v}, err
	})
}

func (s *Server) envDelete(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) { return nil, s.Files.EnvDelete(r.Context(), r.PathValue("id"), q(r, "path")) })
}

// envApply puts the project's .env files in its running sessions, replacing
// theirs.
func (s *Server) envApply(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		ctx := r.Context()
		p, err := s.M.Store().Project(ctx, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		files, err := s.Files.EnvFiles(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		all, err := s.M.Store().Sessions(ctx, false)
		if err != nil {
			return nil, err
		}
		type result struct {
			Session string            `json:"session"`
			Failed  map[string]string `json:"failed,omitempty"`
			Error   string            `json:"error,omitempty"`
		}
		out := []result{}
		for _, x := range all {
			if x.ProjectID != p.ID || x.Status != store.StatusRunning {
				continue
			}
			res := result{Session: x.Name}
			failed, err := s.M.PutEnvFiles(ctx, x.ID, files)
			if err != nil {
				res.Error = err.Error()
			} else if len(failed) > 0 {
				res.Failed = failed
			}
			out = append(out, res)
		}
		return map[string]any{"sessions": out, "files": len(files)}, nil
	})
}

func (s *Server) newsSession(ctx context.Context, id string) (store.Session, *projfiles.Sent, error) {
	x, err := s.M.Get(ctx, id)
	if err != nil {
		return x, nil, err
	}
	return x, s.Files.News(ctx, x), nil
}

// mainNews: what main got through Files since the session started.
func (s *Server) mainNews(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		_, n, err := s.newsSession(r.Context(), r.PathValue("id"))
		return map[string]any{"news": n}, err
	})
}

// mainNewsBring brings main into the session as github/<branch>, the way a
// task's review does (orch.Publisher.Import): the session's branch and
// files stay as they are; merging is the session's to do.
func (s *Server) mainNewsBring(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		ctx := r.Context()
		x, n, err := s.newsSession(ctx, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		if s.Orch == nil || s.Orch.Publisher == nil {
			return nil, errors.Join(session.ErrConflict, errors.New("bringing main in is not available"))
		}
		got, err := s.Orch.Publisher.Import(ctx, x, nil)
		if err != nil {
			return nil, errors.Join(session.ErrConflict, err)
		}
		if err := s.M.ApplyImport(ctx, x.ID, got.Default, false); err != nil {
			return nil, err
		}
		if n != nil {
			_ = s.Files.Seen(ctx, x.ID, n.Commit)
		}
		return map[string]string{"ref": "github/" + got.Default}, nil
	})
}

func (s *Server) mainNewsDismiss(w http.ResponseWriter, r *http.Request) {
	s.files(w, func() (any, error) {
		x, n, err := s.newsSession(r.Context(), r.PathValue("id"))
		if err != nil || n == nil {
			return nil, err
		}
		return nil, s.Files.Seen(r.Context(), x.ID, n.Commit)
	})
}
