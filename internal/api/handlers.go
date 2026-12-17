package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/core"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/google/uuid"
)

func newID() string          { return uuid.NewString() }
func validID(id string) bool { _, err := uuid.Parse(id); return err == nil }

// ---------------------------------------------------------------- templates

func (s *Server) templates(w http.ResponseWriter, r *http.Request) error {
	t, err := s.core.Templates(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, t)
}

func (s *Server) reloadTemplates(w http.ResponseWriter, r *http.Request) error {
	n, errs := s.core.ReloadTemplates(r.Context())
	return writeJSON(w, http.StatusOK, map[string]any{"count": n, "errors": errs})
}

func (s *Server) createOptions(w http.ResponseWriter, r *http.Request) error {
	o, err := s.core.CreateOptionsFor(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

// ---------------------------------------------------------------- devices

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	all := q.Get("all") != "false"
	f := core.DeviceFilter{Tags: q["tag"]}
	if q.Has("folder") {
		f.Folder = q.Get("folder")
		if f.Folder == "" {
			f.Folder = "none"
		}
	}
	d, err := s.core.ListDevices(r.Context(), principal(r), q.Get("owner"), all, f)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, d)
}

func (s *Server) createDevice(w http.ResponseWriter, r *http.Request) error {
	var req core.CreateDeviceRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	d, err := s.core.CreateDevice(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, d)
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) error {
	d, err := s.core.DeviceView(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, d)
}

func (s *Server) updateDevice(w http.ResponseWriter, r *http.Request) error {
	var req core.UpdateDeviceRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	d, err := s.core.UpdateDevice(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, d)
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.DeleteDevice(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

func (s *Server) rdpFile(w http.ResponseWriter, r *http.Request) error {
	name, body, err := s.core.RDPFile(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/x-rdp")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	_, err = w.Write([]byte(body))
	return err
}

func (s *Server) sshConfig(w http.ResponseWriter, r *http.Request) error {
	body, err := s.core.SSHConfig(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, err = w.Write([]byte(body))
	return err
}

func (s *Server) resetDevicePassword(w http.ResponseWriter, r *http.Request) error {
	d, err := s.core.ResetDevicePassword(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, d)
}

func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name   string `json:"name"`
		Export *bool  `json:"export"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			return err
		}
	}
	d, err := s.core.CreateBackup(r.Context(), principal(r), r.PathValue("id"), req.Name, req.Export)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, s.forCaller(r, d))
}

func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request) error {
	d, err := s.core.DeleteBackup(r.Context(), principal(r), r.PathValue("id"), r.PathValue("backup"), r.URL.Query().Get("keep_export") == "true")
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s.forCaller(r, d))
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) error {
	d, err := s.core.RestoreBackup(r.Context(), principal(r), r.PathValue("id"), r.PathValue("backup"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, s.forCaller(r, d))
}

func (s *Server) setBackupSchedule(w http.ResponseWriter, r *http.Request) error {
	var req core.BackupScheduleRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	d, err := s.core.SetBackupSchedule(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s.forCaller(r, d))
}

func (s *Server) guacamole(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Service string `json:"service"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			return err
		}
	}
	u, err := s.core.GuacamoleURL(r.Context(), principal(r), r.PathValue("id"), req.Service)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]string{"url": u})
}

// ---------------------------------------------------------------- nodes

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) error {
	n, err := s.core.ListNodes(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, n)
}

func (s *Server) createNode(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	res, err := s.core.CreateNode(r.Context(), principal(r), req.Name, req.Address)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, res)
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request) error {
	n, err := s.core.GetNode(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, n)
}

func (s *Server) updateNode(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name    *string `json:"name"`
		Address *string `json:"address"`
		// ram_overcommit: a ratio >= 1, or null for the global setting.
		RAMOvercommit json.RawMessage `json:"ram_overcommit"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	u := core.NodeUpdate{Name: req.Name, Address: req.Address}
	if req.RAMOvercommit != nil {
		u.SetRAMOvercommit = true
		if string(req.RAMOvercommit) != "null" {
			var v float64
			if err := json.Unmarshal(req.RAMOvercommit, &v); err != nil {
				return model.Errf(model.CodeValidation, "ram_overcommit must be a number or null")
			}
			u.RAMOvercommit = &v
		}
	}
	n, err := s.core.UpdateNode(r.Context(), r.PathValue("id"), u)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, n)
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.DeleteNode(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) nodeToken(w http.ResponseWriter, r *http.Request) error {
	res, err := s.core.RegenerateNodeToken(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, res)
}

// ---------------------------------------------------------------- users

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	u, err := s.core.ListUsers(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, u)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	var req core.CreateUserRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	u, err := s.core.CreateUser(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, u)
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) error {
	u, err := s.core.GetUser(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, u)
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) error {
	var req core.UpdateUserRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	u, err := s.core.UpdateUser(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.DeleteUser(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- settings

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) error {
	st, err := s.core.Settings(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, st)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) error {
	st, err := s.core.Settings(r.Context())
	if err != nil {
		return err
	}
	// Decoding onto the current settings makes partial updates work.
	if err := decode(r, &st); err != nil {
		return err
	}
	st, err = s.core.UpdateSettings(r.Context(), principal(r), st)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, st)
}

// ---------------------------------------------------------------- SSE

// SSEKeepalive is how often an event stream sends a keepalive and checks
// that its session and role are still valid.
var SSEKeepalive = 25 * time.Second

func (s *Server) eventsHandler(w http.ResponseWriter, r *http.Request) error {
	fl, ok := w.(http.Flusher)
	if !ok {
		return model.Errf(model.CodeInternal, "streaming unsupported")
	}
	p := principal(r)
	sub := s.core.Events().Subscribe(p.User.ID, p.IsAdmin())
	defer s.core.Events().Unsubscribe(sub)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()

	keep := time.NewTicker(SSEKeepalive)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-keep.C:
			// The principal was fixed at subscribe time: end the stream
			// when the session is gone or the user was demoted/deleted.
			if ai, err := s.authenticate(r); err != nil || ai.p.User.ID != p.User.ID || ai.p.IsAdmin() != p.IsAdmin() {
				return nil
			}
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		case ev := <-sub.C:
			data := strings.ReplaceAll(string(ev.Data), "\n", "")
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			fl.Flush()
		}
	}
}

// ---------------------------------------------------------------- folders

func (s *Server) listFolders(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	f, err := s.core.ListFolders(r.Context(), principal(r), q.Get("owner"), q.Get("all") == "true")
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, f)
}

func (s *Server) createFolder(w http.ResponseWriter, r *http.Request) error {
	var req core.FolderRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	f, err := s.core.CreateFolder(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, f)
}

func (s *Server) getFolder(w http.ResponseWriter, r *http.Request) error {
	f, err := s.core.GetFolder(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, f)
}

func (s *Server) updateFolder(w http.ResponseWriter, r *http.Request) error {
	var req core.FolderRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	f, err := s.core.UpdateFolder(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, f)
}

func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.DeleteFolder(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
