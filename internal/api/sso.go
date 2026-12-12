package api

import (
	"context"
	"errors"
	"html"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Phydran6/LocoStor/internal/auth"
	"github.com/Phydran6/LocoStor/internal/sso"
)

// ssoCookie binds Microsoft's answer to the browser that started the login.
// SameSite=Lax: it has to come along on the redirect back from Microsoft.
const ssoCookie = "locostor_sso"

// ssoErrorCookie carries a failed sign-in's message to the login page.
const ssoErrorCookie = "locostor_sso_error"

func (s *Server) ssoRoutes(api *http.ServeMux) {
	if s.SSO == nil {
		return
	}
	api.HandleFunc("GET /api/auth/sso", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"config": s.SSO.Public(), "setup": s.SSO.SetupStatus()})
	})
	api.HandleFunc("POST /api/auth/sso/setup", func(w http.ResponseWriter, r *http.Request) {
		if s.denyInDemo(w) {
			return
		}
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = sso.RequestOrigin(r)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		st, err := s.SSO.StartSetup(ctx, origin)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	})
	api.HandleFunc("GET /api/auth/sso/setup", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.SSO.SetupStatus())
	})
	api.HandleFunc("DELETE /api/auth/sso/setup", func(w http.ResponseWriter, r *http.Request) {
		s.SSO.CancelSetup()
		ok(w)
	})
	api.HandleFunc("DELETE /api/auth/sso", func(w http.ResponseWriter, r *http.Request) {
		if s.denyInDemo(w) {
			return
		}
		respond(w, s.SSO.Disable())
	})
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func setSSOCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     ssoCookie,
		Value:    value,
		Path:     "/api/auth/sso/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// ssoLogin sends the browser to Microsoft.
func (s *Server) ssoLogin(w http.ResponseWriter, r *http.Request) {
	if !s.SSO.Enabled() {
		ssoPage(w, r, errors.New("sign-in with Microsoft is not set up"))
		return
	}
	target, state, err := s.SSO.BeginLogin(r)
	if err != nil {
		ssoPage(w, r, err)
		return
	}
	setSSOCookie(w, r, state, 600)
	http.Redirect(w, r, target, http.StatusFound)
}

// ssoCallback is where Microsoft sends the browser back to.
func (s *Server) ssoCallback(w http.ResponseWriter, r *http.Request) {
	state := ""
	if c, err := r.Cookie(ssoCookie); err == nil {
		state = c.Value
	}
	setSSOCookie(w, r, "", -1)
	if !s.SSO.Enabled() {
		ssoPage(w, r, errors.New("sign-in with Microsoft is not set up"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id, err := s.SSO.FinishLogin(ctx, r, state)
	if err != nil {
		log.Printf("sign-in with Microsoft from %s failed: %v", auth.ClientIP(r), err)
		ssoPage(w, r, err)
		return
	}
	log.Printf("sign-in with Microsoft: %s (%s) from %s", id.Username, id.ObjectID, auth.ClientIP(r))
	auth.SetCookie(w, r, s.Auth.NewSession(auth.ClientIP(r)))
	ssoPage(w, r, nil)
}

// ssoPage moves the browser on to the web UI. A page of our own (instead of
// a redirect) makes the next navigation same-site, so the SameSite=Strict
// session cookie is sent. An error is handed over in a short-lived cookie
// rather than in the address, so a link cannot put arbitrary text on the
// login page.
func ssoPage(w http.ResponseWriter, r *http.Request, err error) {
	target := "/"
	if err != nil {
		msg := err.Error()
		if len(msg) > 1000 {
			msg = msg[:1000]
		}
		http.SetCookie(w, &http.Cookie{Name: ssoErrorCookie, Value: url.QueryEscape(msg), Path: "/", MaxAge: 120, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode})
		target = "/?sso_error=1"
	}
	t := html.EscapeString(target)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=` + t +
		`"><title>LocoStor</title></head><body style="background:#05060c;color:#ccc;font-family:sans-serif"><p><a style="color:#f2bd55" href="` + t + `">Continue to LocoStor</a></p></body></html>`))
}
