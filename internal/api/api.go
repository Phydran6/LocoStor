// Package api exposes the REST API and serves the embedded web UI.
package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Phydran6/LocoStor/internal/auth"
	"github.com/Phydran6/LocoStor/internal/directory"
	"github.com/Phydran6/LocoStor/internal/hostagent"
	"github.com/Phydran6/LocoStor/internal/maintenance"
	"github.com/Phydran6/LocoStor/internal/nfs"
	"github.com/Phydran6/LocoStor/internal/notify"
	"github.com/Phydran6/LocoStor/internal/raid"
	"github.com/Phydran6/LocoStor/internal/smart"
	"github.com/Phydran6/LocoStor/internal/smb"
	"github.com/Phydran6/LocoStor/internal/sso"
	"github.com/Phydran6/LocoStor/internal/sysexec"
	"github.com/Phydran6/LocoStor/internal/sysinfo"
	"github.com/Phydran6/LocoStor/internal/tasks"
	"github.com/Phydran6/LocoStor/internal/update"
	"github.com/Phydran6/LocoStor/internal/valid"
)

// Server bundles all dependencies of the HTTP API.
type Server struct {
	Version string
	Demo    bool
	Repo    string // GitHub owner/name, for links in the UI
	Auth    *auth.Manager
	SMB     *smb.Manager
	Users   *smb.UserManager
	Network *smb.Network
	Tasks   *tasks.Manager
	// Maintenance is the patch automation (system + LocoStor updates).
	Maintenance *maintenance.Manager
	Notify      *notify.Manager
	// SSO is "Sign in with Microsoft" (nil = not available).
	SSO       *sso.Manager
	Directory *directory.Manager
	// Run executes system commands (folder permissions, ...).
	Run     sysexec.Runner
	NFS     *nfs.Manager
	SMART   *smart.Manager
	Updater *update.Updater
	// RAID returns the current md arrays.
	RAID func() ([]raid.Array, error)
	// SysInfo returns the dashboard system info.
	SysInfo func() sysinfo.Info
	// Web is the built frontend (index.html at the root).
	Web fs.FS
	// Host forwards /api/host/* to the agent on the Proxmox host
	// (prefix stripped). Nil means no host connection.
	Host http.Handler
	// HostClient talks to the same agent for the health check.
	HostClient *hostagent.Client
	// TLSCert is the HTTPS certificate file (empty = plain HTTP).
	TLSCert string
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	// Endpoints that work without a session.
	public := http.NewServeMux()
	public.HandleFunc("POST /api/auth/login", s.login)
	public.HandleFunc("POST /api/auth/mfa", s.loginMFA)
	public.HandleFunc("POST /api/auth/logout", s.logout)
	public.HandleFunc("GET /api/auth/me", s.me)
	public.HandleFunc("POST /api/auth/passkey/begin", s.passkeyLoginBegin)
	public.HandleFunc("POST /api/auth/passkey/finish", s.passkeyLoginFinish)
	public.HandleFunc("GET /api/auth/sso/login", s.ssoLogin)
	public.HandleFunc("GET "+sso.CallbackPath, s.ssoCallback)

	api := http.NewServeMux()
	api.HandleFunc("GET /api/auth/account", s.account)
	api.HandleFunc("POST /api/auth/password", s.changePassword)
	api.HandleFunc("POST /api/auth/username", s.changeUsername)
	api.HandleFunc("POST /api/auth/totp/setup", s.totpSetup)
	api.HandleFunc("POST /api/auth/totp/enable", s.totpEnable)
	api.HandleFunc("POST /api/auth/totp/disable", s.totpDisable)
	api.HandleFunc("POST /api/auth/recovery", s.recoveryRegenerate)
	api.HandleFunc("POST /api/auth/passkeys/begin", s.passkeyRegisterBegin)
	api.HandleFunc("POST /api/auth/passkeys/finish", s.passkeyRegisterFinish)
	api.HandleFunc("POST /api/auth/passkeys/delete", s.passkeyDelete)
	api.HandleFunc("GET /api/dashboard", s.dashboard)
	api.HandleFunc("GET /api/health", s.health)
	api.HandleFunc("GET /api/about", s.about)

	s.smbRoutes(api)
	s.systemRoutes(api)
	s.notifyRoutes(api)
	s.ssoRoutes(api)
	s.directoryRoutes(api)
	if s.Tasks != nil {
		api.Handle("/api/tasks", http.StripPrefix("/api", s.Tasks.Handler()))
		api.Handle("/api/tasks/", http.StripPrefix("/api", s.Tasks.Handler()))
	}

	api.HandleFunc("GET /api/nfs/exports", s.nfsExports)
	api.HandleFunc("POST /api/nfs/exports", s.nfsSave)
	api.HandleFunc("PUT /api/nfs/exports/{id}", s.nfsSave)
	api.HandleFunc("DELETE /api/nfs/exports/{id}", s.nfsDelete)
	api.HandleFunc("GET /api/nfs/external", s.nfsExternal)
	api.HandleFunc("POST /api/nfs/external/adopt", s.nfsAdopt)

	api.HandleFunc("GET /api/raid", s.raid)
	api.HandleFunc("GET /api/smart", s.smart)

	api.HandleFunc("GET /api/update", s.updateStatus)
	api.HandleFunc("POST /api/update/check", s.updateCheck)
	api.HandleFunc("POST /api/update/apply", s.updateApply)
	api.HandleFunc("POST /api/update/rollback", s.updateRollback)
	api.HandleFunc("GET /api/update/progress", s.updateProgress)

	if s.Host != nil {
		api.Handle("/api/host/", http.StripPrefix("/api/host", s.Host))
	} else {
		api.HandleFunc("/api/host/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/host/info" {
				writeJSON(w, http.StatusOK, map[string]any{"available": false})
				return
			}
			writeError(w, http.StatusServiceUnavailable, "the Proxmox host is not connected")
		})
	}

	public.Handle("/api/", s.requireAuth(api))

	mux := http.NewServeMux()
	mux.Handle("/api/", apiGuard(public))
	mux.Handle("/", s.static())
	return securityHeaders(mux)
}

const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; font-src 'self'; object-src 'none'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// apiGuard applies to every /api/ request: responses are never cached and
// state-changing requests must be same-origin JSON. Browsers cannot send a
// custom header or a JSON content type cross-site without a CORS preflight,
// which this server never answers - so this blocks CSRF.
func apiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("X-Requested-With") != "LocoStor" {
				writeError(w, http.StatusForbidden, "missing X-Requested-With header")
				return
			}
			if r.ContentLength != 0 && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, "expected application/json")
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r) {
				writeError(w, http.StatusForbidden, "cross-origin request rejected")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin compares the Origin header with the requested host. Behind a
// reverse proxy the Host header is the public name, so this still matches.
func sameOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host = fh
	}
	return strings.EqualFold(u.Host, host)
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Auth.Valid(auth.Token(r)) {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) static() http.Handler {
	files := http.FileServer(http.FS(s.Web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if fi, err := fs.Stat(s.Web, p); err != nil || fi.IsDir() {
			// Unknown path: serve the SPA shell.
			r = r.Clone(r.Context())
			r.URL.Path = "/"
			p = "index.html"
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case valid.Is(err):
		writeError(w, http.StatusBadRequest, err.Error())
	case valid.IsNotFound(err):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		log.Printf("error: %v", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return valid.Errorf("invalid request body: %v", err)
	}
	return nil
}

func ok(w http.ResponseWriter) { writeJSON(w, http.StatusOK, map[string]bool{"ok": true}) }

// --- dashboard ---

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	arrays, err := s.RAID()
	raidErr := ""
	if err != nil {
		raidErr = err.Error()
	}
	services := map[string]string{}
	for k, v := range s.SMB.Status(ctx) {
		services[k] = v
	}
	for k, v := range s.NFS.Status(ctx) {
		services[k] = v
	}
	shares, _ := s.SMB.Shares()
	exports, _ := s.NFS.Exports()
	smbExt, _ := s.SMB.External(ctx)
	nfsExt, _ := s.NFS.External()
	writeJSON(w, http.StatusOK, map[string]any{
		"system":       s.SysInfo(),
		"services":     services,
		"raid":         arrays,
		"raid_error":   raidErr,
		"smb_shares":   len(shares),
		"nfs_exports":  len(exports),
		"smb_external": len(smbExt.Shares),
		"nfs_external": len(nfsExt.Exports),
		"update":       s.Updater.Status(ctx),
		"version":      s.Version,
	})
}

// --- NFS ---

func (s *Server) nfsExports(w http.ResponseWriter, r *http.Request) {
	exports, err := s.NFS.Exports()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, exports)
}

func (s *Server) nfsSave(w http.ResponseWriter, r *http.Request) {
	id := 0
	if v := r.PathValue("id"); v != "" {
		var err error
		if id, err = strconv.Atoi(v); err != nil || id <= 0 {
			fail(w, &valid.NotFound{What: "export " + v})
			return
		}
	}
	var e nfs.Export
	if err := decode(r, &e); err != nil {
		fail(w, err)
		return
	}
	saved, err := s.NFS.Save(r.Context(), id, e)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) nfsDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		fail(w, &valid.NotFound{What: "export " + r.PathValue("id")})
		return
	}
	if err := s.NFS.Delete(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

// --- existing shares defined outside LocoStor ---

func (s *Server) nfsExternal(w http.ResponseWriter, r *http.Request) {
	list, err := s.NFS.External()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) nfsAdopt(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if err := decode(r, &body); err != nil {
		fail(w, err)
		return
	}
	e, err := s.NFS.Adopt(r.Context(), body.Key)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// --- RAID / SMART ---

func (s *Server) raid(w http.ResponseWriter, r *http.Request) {
	arrays, err := s.RAID()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, arrays)
}

func (s *Server) smart(w http.ResponseWriter, r *http.Request) {
	disks, at, err := s.SMART.Disks(r.Context(), r.URL.Query().Get("refresh") == "1")
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"disks": disks, "updated_at": at})
}

// --- update ---

func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Updater.Status(r.Context()))
}

func (s *Server) updateCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Updater.Check(r.Context()))
}

func (s *Server) updateApply(w http.ResponseWriter, r *http.Request) {
	if err := s.Updater.StartUpdate(); err != nil {
		fail(w, valid.Errorf("%s", err.Error()))
		return
	}
	writeJSON(w, http.StatusAccepted, s.Updater.Progress())
}

func (s *Server) updateRollback(w http.ResponseWriter, r *http.Request) {
	if err := s.Updater.StartRollback(); err != nil {
		fail(w, valid.Errorf("%s", err.Error()))
		return
	}
	writeJSON(w, http.StatusAccepted, s.Updater.Progress())
}

func (s *Server) updateProgress(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Updater.Progress())
}

func (s *Server) about(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"version": s.Version,
		"repo":    "https://github.com/" + s.Repo,
	})
}
