package api

import (
	"net/http"

	"github.com/finn-freitag/tossbox/internal/core"
	"github.com/finn-freitag/tossbox/internal/model"
)

// accountRoutes registers sharing, extend, notification and single sign-on
// endpoints.
func (s *Server) accountRoutes(mux *http.ServeMux) {
	auth := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.Handle(pattern, s.wrap(fn, true, false))
	}
	admin := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.Handle(pattern, s.wrap(fn, true, true))
	}

	auth("POST /api/devices/{id}/extend", s.extendDevice)
	auth("GET /api/devices/{id}/shares", s.listShares)
	auth("POST /api/devices/{id}/shares", s.shareDevice)
	auth("DELETE /api/devices/{id}/shares/{user}", s.unshareDevice)

	auth("GET /api/me/notification-settings", s.getNotificationSettings)
	auth("PUT /api/me/notification-settings", s.putNotificationSettings)
	auth("GET /api/me/notification-channels", s.channels(false, s.listChannels))
	auth("POST /api/me/notification-channels", s.channels(false, s.createChannel))
	auth("PATCH /api/me/notification-channels/{cid}", s.channels(false, s.updateChannel))
	auth("DELETE /api/me/notification-channels/{cid}", s.channels(false, s.deleteChannel))
	auth("POST /api/me/notification-channels/{cid}/test", s.channels(false, s.testChannel))
	admin("GET /api/notification-channels", s.channels(true, s.listChannels))
	admin("POST /api/notification-channels", s.channels(true, s.createChannel))
	admin("PATCH /api/notification-channels/{cid}", s.channels(true, s.updateChannel))
	admin("DELETE /api/notification-channels/{cid}", s.channels(true, s.deleteChannel))
	admin("POST /api/notification-channels/{cid}/test", s.channels(true, s.testChannel))

	// One-click links from notifications (no session: the signed token
	// authorizes exactly one action).
	mux.HandleFunc("GET /action/extend", s.extendPage)
	mux.HandleFunc("POST /action/extend", s.extendAction)

	mux.HandleFunc("GET /api/auth/oidc/login", s.oidcLogin)
	mux.HandleFunc("GET /api/auth/oidc/callback", s.oidcCallback)
}

// ---------------------------------------------------------------- extend, shares

func (s *Server) extendDevice(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Hours int `json:"hours"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	d, err := s.core.ExtendDevice(r.Context(), principal(r), r.PathValue("id"), req.Hours)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, d)
}

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) error {
	l, err := s.core.ListShares(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, l)
}

func (s *Server) shareDevice(w http.ResponseWriter, r *http.Request) error {
	var req core.ShareRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	l, err := s.core.ShareDevice(r.Context(), principal(r), r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, l)
}

func (s *Server) unshareDevice(w http.ResponseWriter, r *http.Request) error {
	if err := s.core.UnshareDevice(r.Context(), principal(r), r.PathValue("id"), r.PathValue("user")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- notifications

func (s *Server) getNotificationSettings(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, http.StatusOK, s.core.NotificationSettingsOf(principal(r)))
}

func (s *Server) putNotificationSettings(w http.ResponseWriter, r *http.Request) error {
	var req core.NotificationSettings
	if err := decode(r, &req); err != nil {
		return err
	}
	v, err := s.core.SetNotificationSettings(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, v)
}

type channelHandler func(w http.ResponseWriter, r *http.Request, global bool) error

func (s *Server) channels(global bool, fn channelHandler) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error { return fn(w, r, global) }
}

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request, global bool) error {
	l, err := s.core.ListChannels(r.Context(), principal(r), global)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, l)
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request, global bool) error {
	var req core.ChannelRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	c, err := s.core.CreateChannel(r.Context(), principal(r), global, req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, c)
}

func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request, global bool) error {
	var req core.ChannelRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	c, err := s.core.UpdateChannel(r.Context(), principal(r), global, r.PathValue("cid"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, c)
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request, global bool) error {
	if err := s.core.DeleteChannel(r.Context(), principal(r), global, r.PathValue("cid")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request, global bool) error {
	c, err := s.core.TestChannel(r.Context(), principal(r), global, r.PathValue("cid"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, c)
}

// forCaller adapts a device returned by an action to the caller's role.
func (s *Server) forCaller(r *http.Request, v *core.DeviceView) *core.DeviceView {
	return s.core.ForCaller(r.Context(), principal(r), v)
}

// passwordLoginDisabled is returned by POST /api/auth/login when only
// single sign-on is allowed.
var passwordLoginDisabled = model.Errf(model.CodeForbidden, "password login is disabled; sign in with single sign-on")
