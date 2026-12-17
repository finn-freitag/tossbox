package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/finn-freitag/tossbox/internal/core"
	"github.com/finn-freitag/tossbox/internal/model"
)

type route func(pattern string, fn func(http.ResponseWriter, *http.Request) error)

// artifactRoutes registers off-node backups, personal templates, resize,
// moves and node draining.
func (s *Server) artifactRoutes(auth, admin route) {
	auth("POST /api/devices/{id}/backups/{backup}/export", s.exportBackup)
	auth("POST /api/devices/{id}/save-as-template", s.saveAsTemplate)
	auth("POST /api/devices/{id}/resize", s.resizeDevice)
	admin("POST /api/devices/{id}/move", s.moveDevice)

	auth("GET /api/backups", s.listOffNodeBackups)
	auth("GET /api/backups/{id}", s.getOffNodeBackup)
	auth("PATCH /api/backups/{id}", s.renameOffNodeBackup)
	auth("DELETE /api/backups/{id}", s.deleteOffNodeBackup)
	auth("GET /api/backups/{id}/download", s.downloadOffNodeBackup)
	auth("POST /api/backups/{id}/restore", s.restoreOffNodeBackup)

	auth("GET /api/user-templates", s.listUserTemplates)
	auth("GET /api/user-templates/{id}", s.getUserTemplate)
	auth("PATCH /api/user-templates/{id}", s.updateUserTemplate)
	auth("DELETE /api/user-templates/{id}", s.deleteUserTemplate)

	admin("GET /api/moves", s.listMoves)
	admin("POST /api/moves/{id}/cancel", s.cancelMove)
	admin("GET /api/nodes/{id}/drain", s.drainStatus)
	admin("POST /api/nodes/{id}/drain", s.drainNode)
	admin("POST /api/nodes/{id}/undrain", s.undrainNode)
}

func (s *Server) exportBackup(w http.ResponseWriter, r *http.Request) error {
	d, err := s.core.ExportBackup(r.Context(), principal(r), r.PathValue("id"), r.PathValue("backup"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, s.forCaller(r, d))
}

func (s *Server) saveAsTemplate(w http.ResponseWriter, r *http.Request) error {
	var req core.SaveTemplateRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.core.SaveAsTemplate(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, t)
}

func (s *Server) resizeDevice(w http.ResponseWriter, r *http.Request) error {
	var req core.ResizeRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	d, err := s.core.ResizeDevice(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s.forCaller(r, d))
}

func (s *Server) moveDevice(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		NodeID string `json:"node_id"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			return err
		}
	}
	m, err := s.core.MoveDevice(r.Context(), principal(r), r.PathValue("id"), req.NodeID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, m)
}

func (s *Server) listOffNodeBackups(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	b, err := s.core.ListOffNodeBackups(r.Context(), principal(r), q.Get("owner"), q.Get("all") == "true")
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, b)
}

func (s *Server) getOffNodeBackup(w http.ResponseWriter, r *http.Request) error {
	b, err := s.core.GetOffNodeBackup(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, b)
}

func (s *Server) renameOffNodeBackup(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	b, err := s.core.RenameOffNodeBackup(r.Context(), principal(r), r.PathValue("id"), req.Name)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, b)
}

func (s *Server) deleteOffNodeBackup(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.DeleteOffNodeBackup(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var rangeHeader = regexp.MustCompile(`^bytes=(\d{1,19})-$`)

// downloadOffNodeBackup streams the backup payload (tar, or tar.zst) from
// the artifact storage. "Range: bytes=N-" resumes a download.
func (s *Server) downloadOffNodeBackup(w http.ResponseWriter, r *http.Request) error {
	var offset int64
	partial := false
	if h := r.Header.Get("Range"); h != "" {
		m := rangeHeader.FindStringSubmatch(strings.TrimSpace(h))
		if m == nil {
			w.Header().Set("Content-Range", "bytes */*")
			return model.Errf(model.CodeValidation, "only ranges of the form bytes=N- are supported")
		}
		offset, _ = strconv.ParseInt(m[1], 10, 64)
		partial = offset > 0
	}
	dl, err := s.core.OpenBackupDownload(r.Context(), principal(r), r.PathValue("id"), offset)
	var rerr *core.RangeError
	if errors.As(err, &rerr) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", rerr.Size))
		return writeJSON(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": rerr.Error(), "code": model.CodeValidation})
	}
	if err != nil {
		return err
	}
	defer dl.Body.Close()
	h := w.Header()
	h.Set("Content-Type", dl.ContentType)
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeFilename(dl.Filename)))
	h.Set("Content-Length", strconv.FormatInt(dl.Size-dl.Offset, 10))
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-store")
	h.Set("ETag", `"`+dl.SHA256+`"`)
	h.Set("X-Content-SHA256", dl.SHA256)
	status := http.StatusOK
	if partial {
		status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", dl.Offset, dl.Size-1, dl.Size))
	}
	w.WriteHeader(status)
	if _, err := io.Copy(w, dl.Body); err != nil {
		// Headers are out: the client sees a short body (Content-Length).
		s.log.Warn("backup download aborted", "backup", r.PathValue("id"), "err", err)
	}
	return nil
}

func safeFilename(n string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '.' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, n)
}

func (s *Server) restoreOffNodeBackup(w http.ResponseWriter, r *http.Request) error {
	var req core.RestoreBackupRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			return err
		}
	}
	d, err := s.core.RestoreBackupAsDevice(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, s.forCaller(r, d))
}

func (s *Server) listUserTemplates(w http.ResponseWriter, r *http.Request) error {
	t, err := s.core.ListUserTemplates(r.Context(), principal(r), r.URL.Query().Get("all") == "true")
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, t)
}

func (s *Server) getUserTemplate(w http.ResponseWriter, r *http.Request) error {
	t, err := s.core.GetUserTemplate(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, t)
}

func (s *Server) updateUserTemplate(w http.ResponseWriter, r *http.Request) error {
	var req core.UpdateUserTemplateRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.core.UpdateUserTemplate(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, t)
}

func (s *Server) deleteUserTemplate(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.DeleteUserTemplate(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listMoves(w http.ResponseWriter, r *http.Request) error {
	node := r.URL.Query().Get("node")
	if node != "" && !validID(node) {
		return model.Errf(model.CodeValidation, "invalid node id")
	}
	m, err := s.core.ListMoves(r.Context(), node)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, m)
}

func (s *Server) cancelMove(w http.ResponseWriter, r *http.Request) error {
	m, err := s.core.CancelMove(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, m)
}

func (s *Server) drainStatus(w http.ResponseWriter, r *http.Request) error {
	v, err := s.core.DrainStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, v)
}

func (s *Server) drainNode(w http.ResponseWriter, r *http.Request) error {
	v, err := s.core.DrainNode(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, v)
}

func (s *Server) undrainNode(w http.ResponseWriter, r *http.Request) error {
	v, err := s.core.UndrainNode(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, v)
}
