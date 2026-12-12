// Package sso implements "Sign in with Microsoft" (Microsoft 365 / Entra ID)
// for the LocoStor admin login.
//
// Setting it up needs no clicking around in the Entra admin center: an
// administrator signs in once with a device code, and the assistant creates
// the app registration (with the LocoStor logo) through Microsoft Graph,
// adds a client secret, creates the enterprise app, grants the sign-in
// permissions for the organization and makes the administrator the first
// user allowed to sign in. Only users with the app role LocoStor.Admin get
// in; more can be assigned in Entra (Enterprise apps -> Users and groups).
package sso

import (
	_ "embed"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/Phydran6/LocoStor/internal/fsutil"
)

//go:embed logo.png
var logoPNG []byte

// AdminRole is the app role value a user needs to sign in.
const AdminRole = "LocoStor.Admin"

// CallbackPath is where Microsoft sends the browser back to.
const CallbackPath = "/api/auth/sso/callback"

// Endpoints (variables so tests can point them at a fake).
var (
	loginBase = "https://login.microsoftonline.com"
	graphBase = "https://graph.microsoft.com/v1.0"
)

// Config is stored in the data directory (mode 0600, holds the secret).
type Config struct {
	Enabled      bool      `json:"enabled"`
	TenantID     string    `json:"tenant_id"`
	TenantName   string    `json:"tenant_name,omitempty"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret"`
	SecretKeyID  string    `json:"secret_key_id,omitempty"`
	SecretExpiry time.Time `json:"secret_expiry"`
	AppObjectID  string    `json:"app_object_id"`
	SPObjectID   string    `json:"sp_object_id"`
	AppName      string    `json:"app_name"`
	RoleID       string    `json:"role_id"`
	RedirectURIs []string  `json:"redirect_uris"`
	SetupBy      string    `json:"setup_by,omitempty"`
	SetupAt      time.Time `json:"setup_at"`
}

// Manager holds the configuration, the running setup and pending logins.
type Manager struct {
	path     string
	hostname string
	client   *http.Client

	mu      sync.Mutex
	cfg     Config
	setup   *setupState
	pending map[string]pendingLogin
	jwks    jwksCache
}

// New loads the configuration from path.
func New(path, hostname string) *Manager {
	m := &Manager{path: path, hostname: hostname, client: &http.Client{Timeout: 30 * time.Second}, pending: map[string]pendingLogin{}}
	_ = fsutil.ReadJSON(path, &m.cfg)
	return m
}

func (m *Manager) config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cfg
	c.RedirectURIs = append([]string(nil), m.cfg.RedirectURIs...)
	return c
}

func (m *Manager) save(c Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := fsutil.WriteJSON(m.path, c, 0o600); err != nil {
		return err
	}
	m.cfg = c
	return nil
}

// Enabled reports whether the login page offers "Sign in with Microsoft".
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}
	c := m.config()
	return c.Enabled && c.ClientID != "" && c.ClientSecret != ""
}

// Public is the configuration without the secret, for the settings page.
type Public struct {
	Enabled      bool      `json:"enabled"`
	TenantID     string    `json:"tenant_id,omitempty"`
	TenantName   string    `json:"tenant_name,omitempty"`
	ClientID     string    `json:"client_id,omitempty"`
	AppName      string    `json:"app_name,omitempty"`
	SecretExpiry time.Time `json:"secret_expiry,omitzero"`
	RedirectURIs []string  `json:"redirect_uris"`
	SetupBy      string    `json:"setup_by,omitempty"`
	SetupAt      time.Time `json:"setup_at,omitzero"`
	// Links into the Entra admin center.
	AppURL   string `json:"app_url,omitempty"`
	UsersURL string `json:"users_url,omitempty"`
}

// Public returns the settings shown in the UI.
func (m *Manager) Public() Public {
	c := m.config()
	p := Public{Enabled: c.Enabled, TenantID: c.TenantID, TenantName: c.TenantName, ClientID: c.ClientID, AppName: c.AppName,
		SecretExpiry: c.SecretExpiry, RedirectURIs: c.RedirectURIs, SetupBy: c.SetupBy, SetupAt: c.SetupAt}
	if p.RedirectURIs == nil {
		p.RedirectURIs = []string{}
	}
	if c.ClientID != "" {
		p.AppURL = "https://entra.microsoft.com/#view/Microsoft_AAD_RegisteredApps/ApplicationMenuBlade/~/Overview/appId/" + c.ClientID
		if c.SPObjectID != "" {
			p.UsersURL = "https://entra.microsoft.com/#view/Microsoft_AAD_IAM/ManagedAppMenuBlade/~/Users/objectId/" + c.SPObjectID + "/appId/" + c.ClientID
		}
	}
	return p
}

// Disable turns Microsoft sign-in off and drops the client secret. The app
// registration stays in Entra ID (it can be deleted there); its IDs are
// kept so that setting up again reuses it instead of creating a second one.
func (m *Manager) Disable() error {
	c := m.config()
	c.Enabled, c.ClientSecret = false, ""
	if err := m.save(c); err != nil {
		return err
	}
	m.mu.Lock()
	m.pending = map[string]pendingLogin{}
	m.mu.Unlock()
	return nil
}

var errNotConfigured = errors.New("sign-in with Microsoft is not set up")
