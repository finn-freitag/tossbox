package api

import (
	"html/template"
	"net/http"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
)

// The extend link in notifications points to /action/extend?t=TOKEN. GET
// shows a confirmation page (no side effects, so link scanners and
// previews can't extend); its button POSTs the token. ntfy's "Extend 1h"
// button POSTs directly. The token is the only authorization: it is signed,
// names one device, one user and one action and stops working after one use
// (it is bound to the device's current expiry) or when the device expires.

var actionPage = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer"><meta name="robots" content="noindex">
<title>{{.Title}} · TossBox</title>
<style>
body{font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:#f4f5f7;color:#1d2330;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{background:#fff;border-radius:12px;box-shadow:0 2px 12px rgba(0,0,0,.08);padding:28px 32px;max-width:420px;width:calc(100% - 32px)}
h1{font-size:1.25rem;margin:0 0 12px}p{line-height:1.5;margin:0 0 12px}.muted{color:#667085;font-size:.9rem}
button{background:#2563eb;color:#fff;border:0;border-radius:8px;padding:10px 18px;font-size:1rem;cursor:pointer}
a{color:#2563eb}.err{color:#b42318}
@media (prefers-color-scheme:dark){body{background:#0f1115;color:#e6e8ee}main{background:#1a1d24}.muted{color:#98a2b3}}
</style></head><body><main>
<h1>{{.Title}}</h1>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
{{if .Message}}<p>{{.Message}}</p>{{end}}
{{if .Token}}<form method="post" action="/action/extend"><input type="hidden" name="t" value="{{.Token}}">
<button type="submit">Extend by {{.Hours}} hour{{if ne .Hours 1}}s{{end}}</button></form>{{end}}
<p class="muted"><a href="/">Open TossBox</a></p>
</main></body></html>`))

type actionPageData struct {
	Title, Message, Error, Token string
	Hours                        int
}

func renderAction(w http.ResponseWriter, status int, d actionPageData) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	actionPage.Execute(w, d)
}

func (s *Server) actionError(w http.ResponseWriter, err error) {
	e := model.AsError(err)
	msg := e.Msg
	if e.Code == model.CodeInternal {
		s.log.Error("action link failed", "err", err)
		msg = "Something went wrong, please try again in the dashboard."
	}
	renderAction(w, e.Status(), actionPageData{Title: "Can't extend the device", Error: msg})
}

func fmtTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 MST") }

func (s *Server) extendPage(w http.ResponseWriter, r *http.Request) {
	tok := r.URL.Query().Get("t")
	l, _, _, err := s.core.CheckExtendLink(r.Context(), tok)
	if err != nil {
		s.actionError(w, err)
		return
	}
	renderAction(w, http.StatusOK, actionPageData{
		Title:   "Extend " + l.Device.Name + "?",
		Message: "The device " + l.Device.Hostname + " expires at " + fmtTime(l.ExpiresAt) + ".",
		Token:   tok, Hours: l.Hours,
	})
}

func (s *Server) extendAction(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	tok := r.URL.Query().Get("t")
	if tok == "" {
		tok = r.PostFormValue("t")
	}
	v, err := s.core.ExtendByLink(r.Context(), tok)
	if err != nil {
		s.actionError(w, err)
		return
	}
	msg := "The device " + v.Hostname + " was extended."
	if v.ExpiresAt != nil {
		msg = "The device " + v.Hostname + " now expires at " + fmtTime(*v.ExpiresAt) + "."
	}
	renderAction(w, http.StatusOK, actionPageData{Title: v.Name + " extended", Message: msg})
}
