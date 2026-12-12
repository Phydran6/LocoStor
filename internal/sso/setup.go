package sso

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Phydran6/LocoStor/internal/valid"
)

// The setup signs in through "Microsoft Graph Command Line Tools", the
// public client Microsoft provides for scripts and tools (Graph PowerShell
// uses it). Its delegated permissions are requested only for this one
// sign-in; the token is used for the setup and then dropped.
const (
	setupClientID = "14d82eec-204b-4c2f-b7e8-296a70dab67e"
	setupScope    = "https://graph.microsoft.com/Application.ReadWrite.All " +
		"https://graph.microsoft.com/AppRoleAssignment.ReadWrite.All " +
		"https://graph.microsoft.com/DelegatedPermissionGrant.ReadWrite.All " +
		"https://graph.microsoft.com/User.Read"

	graphAppID = "00000003-0000-0000-c000-000000000000"
	// Delegated Microsoft Graph permissions of the LocoStor app.
	loginScope = "openid profile email User.Read"
)

var graphScopeIDs = map[string]string{
	"openid":    "37f7f235-527c-4136-accd-4a02d197296e",
	"profile":   "14dad69e-099b-42c9-810b-d002981feec1",
	"email":     "64a6cdd6-aab1-4aaf-94b8-3cc8405e90d0",
	"User.Read": "e1fe6dd8-ba31-4d61-89e7-88639da4683d",
}

// retryDelay and retryCount bound how long the setup waits for Entra ID to
// replicate a new object (an app is not always visible right away).
var (
	retryDelay = 3 * time.Second
	retryCount = 20
	// minPoll is the shortest interval between device code polls.
	minPoll = 2 * time.Second
)

type setupState struct {
	redirect string
	origin   string
	device   string
	interval time.Duration
	expires  time.Time

	status   string // signin, working, ok, error
	userCode string
	uri      string
	steps    []string
	err      string
}

// SetupStatus is shown in the assistant.
type SetupStatus struct {
	Status          string   `json:"status"` // none, signin, working, ok, error
	UserCode        string   `json:"user_code,omitempty"`
	VerificationURI string   `json:"verification_uri,omitempty"`
	ExpiresIn       int      `json:"expires_in,omitempty"`
	RedirectURI     string   `json:"redirect_uri,omitempty"`
	Steps           []string `json:"steps"`
	Error           string   `json:"error,omitempty"`
}

// RedirectURI returns the address Microsoft sends the browser back to for
// LocoStor opened at origin (scheme://host[:port], as the browser sends it
// in the Origin header). Entra ID accepts plain HTTP only for localhost.
func RedirectURI(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return "", valid.Errorf("the browser sent no usable address (Origin header)")
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1"):
	default:
		return "", valid.Errorf("Microsoft accepts sign-ins only for HTTPS addresses – open LocoStor via HTTPS (see Settings in the installer: Caddy, Nginx Proxy Manager or the built-in certificate) and start the assistant again")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + CallbackPath, nil
}

// StartSetup requests a device code for the administrator's sign-in and
// then sets everything up in the background.
func (m *Manager) StartSetup(ctx context.Context, origin string) (SetupStatus, error) {
	redirect, err := RedirectURI(origin)
	if err != nil {
		return SetupStatus{}, err
	}
	var r struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
	}
	err = m.postForm(ctx, loginBase+"/organizations/oauth2/v2.0/devicecode", url.Values{"client_id": {setupClientID}, "scope": {setupScope}}, &r)
	if err != nil {
		return SetupStatus{}, valid.Errorf("Microsoft refused the sign-in: %v", err)
	}
	p := &setupState{
		redirect: redirect,
		origin:   strings.TrimSuffix(redirect, CallbackPath),
		device:   r.DeviceCode,
		interval: max(time.Duration(r.Interval)*time.Second, minPoll),
		expires:  time.Now().Add(time.Duration(r.ExpiresIn) * time.Second),
		status:   "signin",
		userCode: r.UserCode,
		uri:      r.URI,
	}
	m.mu.Lock()
	m.setup = p
	m.mu.Unlock()
	go m.pollSetup(p)
	return m.SetupStatus(), nil
}

// CancelSetup stops waiting for the sign-in.
func (m *Manager) CancelSetup() {
	m.mu.Lock()
	if m.setup != nil && m.setup.status == "signin" {
		m.setup = nil
	}
	m.mu.Unlock()
}

// SetupStatus reports the state of the running assistant.
func (m *Manager) SetupStatus() SetupStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.setup
	if p == nil {
		return SetupStatus{Status: "none", Steps: []string{}}
	}
	s := SetupStatus{Status: p.status, RedirectURI: p.redirect, Steps: append([]string{}, p.steps...), Error: p.err}
	if p.status == "signin" {
		s.UserCode, s.VerificationURI = p.userCode, p.uri
		s.ExpiresIn = max(int(time.Until(p.expires).Seconds()), 0)
	}
	return s
}

func (m *Manager) current(p *setupState) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.setup == p
}

func (m *Manager) step(p *setupState, format string, args ...any) {
	m.mu.Lock()
	p.steps = append(p.steps, fmt.Sprintf(format, args...))
	m.mu.Unlock()
}

func (m *Manager) finish(p *setupState, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		p.status, p.err = "error", err.Error()
		log.Printf("Microsoft sign-in setup failed: %v", err)
		return
	}
	p.status = "ok"
}

func (m *Manager) pollSetup(p *setupState) {
	for time.Now().Before(p.expires) {
		time.Sleep(p.interval)
		if !m.current(p) {
			return
		}
		var r struct {
			AccessToken string `json:"access_token"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := m.postForm(ctx, loginBase+"/organizations/oauth2/v2.0/token", url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {setupClientID},
			"device_code": {p.device},
		}, &r)
		cancel()
		var oe *oauthError
		if errors.As(err, &oe) && oe.code == "authorization_pending" {
			continue
		}
		if errors.As(err, &oe) && oe.code == "slow_down" {
			p.interval += 5 * time.Second
			continue
		}
		if err != nil {
			m.finish(p, signInError(err))
			return
		}
		m.mu.Lock()
		p.status = "working"
		m.mu.Unlock()
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		err = m.provision(ctx, p, &graph{m: m, token: r.AccessToken})
		cancel()
		m.finish(p, err)
		return
	}
	if m.current(p) {
		m.finish(p, errors.New("the sign-in code expired – start again"))
	}
}

func signInError(err error) error {
	var oe *oauthError
	if errors.As(err, &oe) {
		switch {
		case oe.code == "authorization_declined":
			return errors.New("the sign-in was cancelled")
		case oe.code == "expired_token":
			return errors.New("the sign-in code expired – start again")
		case strings.Contains(oe.desc, "AADSTS65001"), strings.Contains(oe.desc, "AADSTS90094"), strings.Contains(oe.desc, "AADSTS90099"):
			return errors.New("this account may not grant the permissions the setup needs – sign in with a Global Administrator or Cloud Application Administrator")
		case strings.Contains(oe.desc, "AADSTS50199"), strings.Contains(oe.desc, "AADSTS53003"):
			return fmt.Errorf("a Conditional Access policy blocked the sign-in with a code (%v) – allow the device code flow for this administrator or run the setup from an allowed device", oe)
		}
	}
	return fmt.Errorf("sign-in failed: %w", err)
}

// --- Microsoft Graph ------------------------------------------------------

type graph struct {
	m     *Manager
	token string
}

type graphError struct {
	status  int
	code    string
	message string
}

func (e *graphError) Error() string {
	if e.message != "" {
		return e.message
	}
	return fmt.Sprintf("HTTP %d %s", e.status, e.code)
}

// call sends a Graph request. in is JSON-encoded unless it is []byte (sent
// as PNG); out may be nil.
func (g *graph) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	ctype := ""
	switch v := in.(type) {
	case nil:
	case []byte:
		body, ctype = bytes.NewReader(v), "image/png"
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		body, ctype = bytes.NewReader(data), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, graphBase+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := g.m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &graphError{status: resp.StatusCode, code: e.Error.Code, message: e.Error.Message}
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// replicating reports whether err looks like Entra ID has not yet
// replicated an object that was just created.
func replicating(err error) bool {
	var ge *graphError
	if !errors.As(err, &ge) {
		return false
	}
	if ge.status == http.StatusNotFound {
		return true
	}
	msg := strings.ToLower(ge.message)
	return ge.status == http.StatusBadRequest &&
		(strings.Contains(msg, "does not exist") || strings.Contains(msg, "does not reference") || strings.Contains(msg, "not found"))
}

// retry runs fn until it succeeds or fails for another reason than
// replication delay.
func retry(ctx context.Context, fn func() error) error {
	var err error
	for range retryCount {
		if err = fn(); err == nil || !replicating(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryDelay):
		}
	}
	return err
}

// friendly turns permission errors into advice.
func friendly(what string, err error) error {
	var ge *graphError
	if errors.As(err, &ge) && (ge.status == http.StatusForbidden || ge.code == "Authorization_RequestDenied") {
		return fmt.Errorf("%s: permission denied – sign in with a Global Administrator or Cloud Application Administrator (%v)", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type appRole struct {
	ID                 string   `json:"id"`
	AllowedMemberTypes []string `json:"allowedMemberTypes"`
	Description        string   `json:"description"`
	DisplayName        string   `json:"displayName"`
	IsEnabled          bool     `json:"isEnabled"`
	Value              string   `json:"value"`
}

func adminRole() appRole {
	return appRole{
		ID:                 newUUID(),
		AllowedMemberTypes: []string{"User"},
		Description:        "Can sign in to the LocoStor web UI and manage the storage.",
		DisplayName:        "LocoStor administrator",
		IsEnabled:          true,
		Value:              AdminRole,
	}
}

type webSettings struct {
	RedirectURIs          []string        `json:"redirectUris"`
	HomePageURL           string          `json:"homePageUrl,omitempty"`
	LogoutURL             string          `json:"logoutUrl,omitempty"`
	ImplicitGrantSettings json.RawMessage `json:"implicitGrantSettings,omitempty"`
}

type application struct {
	ID          string      `json:"id"`
	AppID       string      `json:"appId"`
	DisplayName string      `json:"displayName"`
	Web         webSettings `json:"web"`
	AppRoles    []appRole   `json:"appRoles"`
}

func (a *application) role() (appRole, bool) {
	for _, r := range a.AppRoles {
		if r.Value == AdminRole {
			return r, true
		}
	}
	return appRole{}, false
}

func (m *Manager) appName() string {
	if m.hostname == "" {
		return "LocoStor"
	}
	return "LocoStor (" + m.hostname + ")"
}

func odataQuote(s string) string { return strings.ReplaceAll(s, "'", "''") }

// provision creates or updates everything in Entra ID and saves the result.
func (m *Manager) provision(ctx context.Context, p *setupState, g *graph) error {
	var me struct {
		ID          string `json:"id"`
		UPN         string `json:"userPrincipalName"`
		DisplayName string `json:"displayName"`
	}
	if err := g.call(ctx, http.MethodGet, "/me?$select=id,userPrincipalName,displayName", nil, &me); err != nil {
		return friendly("read the signed-in user", err)
	}
	var orgs struct {
		Value []struct {
			ID          string `json:"id"`
			DisplayName string `json:"displayName"`
		} `json:"value"`
	}
	if err := g.call(ctx, http.MethodGet, "/organization?$select=id,displayName", nil, &orgs); err != nil || len(orgs.Value) == 0 {
		if err == nil {
			err = errors.New("no organization found – sign in with a work or school account")
		}
		return friendly("read the organization", err)
	}
	org := orgs.Value[0]
	m.step(p, "Signed in as %s (%s)", me.UPN, org.DisplayName)

	old := m.config()
	name := m.appName()

	// 1. App registration: reuse the one from an earlier setup, else create.
	var app application
	found := false
	if old.AppObjectID != "" && old.TenantID == org.ID {
		err := g.call(ctx, http.MethodGet, "/applications/"+url.PathEscape(old.AppObjectID)+"?$select=id,appId,displayName,web,appRoles", nil, &app)
		if err == nil {
			found = true
		} else if !replicating(err) {
			return friendly("read the app registration", err)
		}
	}
	if !found {
		var list struct {
			Value []application `json:"value"`
		}
		q := url.QueryEscape("displayName eq '" + odataQuote(name) + "'")
		if err := g.call(ctx, http.MethodGet, "/applications?$filter="+q+"&$select=id,appId,displayName,web,appRoles", nil, &list); err != nil {
			return friendly("search app registrations", err)
		}
		for _, a := range list.Value {
			if _, ok := a.role(); ok && !found {
				app, found = a, true
			}
		}
	}
	if found {
		web := app.Web
		if !slices.Contains(web.RedirectURIs, p.redirect) {
			web.RedirectURIs = append(web.RedirectURIs, p.redirect)
		}
		if web.HomePageURL == "" {
			web.HomePageURL = p.origin
		}
		patch := map[string]any{"web": web}
		if _, ok := app.role(); !ok {
			app.AppRoles = append(app.AppRoles, adminRole())
			patch["appRoles"] = app.AppRoles
		}
		if err := g.call(ctx, http.MethodPatch, "/applications/"+url.PathEscape(app.ID), patch, nil); err != nil {
			return friendly("update the app registration", err)
		}
		app.Web = web
		m.step(p, "App registration \"%s\" found and updated", app.DisplayName)
	} else {
		access := []map[string]string{}
		for _, s := range strings.Fields(loginScope) {
			access = append(access, map[string]string{"id": graphScopeIDs[s], "type": "Scope"})
		}
		body := map[string]any{
			"displayName":    name,
			"signInAudience": "AzureADMyOrg",
			"notes":          "Created by the LocoStor setup assistant for the web UI at " + p.origin + ". Users and groups assigned to the role \"LocoStor administrator\" can sign in.",
			"web": map[string]any{
				"redirectUris":          []string{p.redirect},
				"homePageUrl":           p.origin,
				"implicitGrantSettings": map[string]bool{"enableIdTokenIssuance": false, "enableAccessTokenIssuance": false},
			},
			"requiredResourceAccess": []map[string]any{{"resourceAppId": graphAppID, "resourceAccess": access}},
			"appRoles":               []appRole{adminRole()},
			"info":                   map[string]string{"marketingUrl": "https://github.com/Phydran6/LocoStor"},
		}
		if err := g.call(ctx, http.MethodPost, "/applications", body, &app); err != nil {
			return friendly("create the app registration", err)
		}
		m.step(p, "App registration \"%s\" created", app.DisplayName)
	}
	role, _ := app.role()

	// 2. Logo.
	if err := retry(ctx, func() error {
		return g.call(ctx, http.MethodPut, "/applications/"+url.PathEscape(app.ID)+"/logo", logoPNG, nil)
	}); err != nil {
		m.step(p, "The logo could not be uploaded (%v) – continuing", err)
	} else {
		m.step(p, "LocoStor logo uploaded")
	}

	// 3. Client secret. Tenants may limit the lifetime, so shorter ones are
	// tried when the long one is refused.
	var secret struct {
		KeyID      string    `json:"keyId"`
		SecretText string    `json:"secretText"`
		End        time.Time `json:"endDateTime"`
	}
	var err error
	for _, life := range []time.Duration{2 * 365 * 24 * time.Hour, 365 * 24 * time.Hour, 180 * 24 * time.Hour, 90 * 24 * time.Hour} {
		body := map[string]any{"passwordCredential": map[string]any{
			"displayName": "LocoStor sign-in (" + time.Now().Format("2006-01-02") + ")",
			"endDateTime": time.Now().Add(life).UTC().Format(time.RFC3339),
		}}
		err = retry(ctx, func() error {
			return g.call(ctx, http.MethodPost, "/applications/"+url.PathEscape(app.ID)+"/addPassword", body, &secret)
		})
		var ge *graphError
		if err == nil || !errors.As(err, &ge) || ge.status != http.StatusBadRequest {
			break
		}
	}
	if err != nil {
		return friendly("create the client secret", err)
	}
	m.step(p, "Client secret created (valid until %s)", secret.End.Local().Format("2006-01-02"))

	// 4. Enterprise app (service principal): only assigned users may sign in.
	var sps struct {
		Value []struct {
			ID string `json:"id"`
		} `json:"value"`
	}
	q := url.QueryEscape("appId eq '" + odataQuote(app.AppID) + "'")
	if err := g.call(ctx, http.MethodGet, "/servicePrincipals?$filter="+q+"&$select=id", nil, &sps); err != nil {
		return friendly("search the enterprise app", err)
	}
	var spID string
	if len(sps.Value) > 0 {
		spID = sps.Value[0].ID
		if err := g.call(ctx, http.MethodPatch, "/servicePrincipals/"+url.PathEscape(spID), map[string]any{"appRoleAssignmentRequired": true}, nil); err != nil {
			return friendly("update the enterprise app", err)
		}
	} else {
		var sp struct {
			ID string `json:"id"`
		}
		body := map[string]any{"appId": app.AppID, "appRoleAssignmentRequired": true, "tags": []string{"WindowsAzureActiveDirectoryIntegratedApp"}}
		if err := retry(ctx, func() error { return g.call(ctx, http.MethodPost, "/servicePrincipals", body, &sp) }); err != nil {
			return friendly("create the enterprise app", err)
		}
		spID = sp.ID
	}
	m.step(p, "Enterprise app ready – only assigned users can sign in")

	// 5. Admin consent for the sign-in permissions.
	var graphSP struct {
		ID string `json:"id"`
	}
	if err := g.call(ctx, http.MethodGet, "/servicePrincipals(appId='"+graphAppID+"')?$select=id", nil, &graphSP); err != nil {
		return friendly("find Microsoft Graph", err)
	}
	var grants struct {
		Value []struct {
			ID          string `json:"id"`
			ResourceID  string `json:"resourceId"`
			ConsentType string `json:"consentType"`
			Scope       string `json:"scope"`
		} `json:"value"`
	}
	q = url.QueryEscape("clientId eq '" + odataQuote(spID) + "'")
	if err := retry(ctx, func() error { return g.call(ctx, http.MethodGet, "/oauth2PermissionGrants?$filter="+q, nil, &grants) }); err != nil {
		return friendly("read the granted permissions", err)
	}
	grantID, scopes := "", strings.Fields(loginScope)
	for _, gr := range grants.Value {
		if gr.ResourceID == graphSP.ID && gr.ConsentType == "AllPrincipals" {
			grantID = gr.ID
			for _, s := range strings.Fields(gr.Scope) {
				if !slices.Contains(scopes, s) {
					scopes = append(scopes, s)
				}
			}
		}
	}
	if grantID != "" {
		err = g.call(ctx, http.MethodPatch, "/oauth2PermissionGrants/"+url.PathEscape(grantID), map[string]string{"scope": strings.Join(scopes, " ")}, nil)
	} else {
		body := map[string]string{"clientId": spID, "consentType": "AllPrincipals", "resourceId": graphSP.ID, "scope": loginScope}
		err = retry(ctx, func() error { return g.call(ctx, http.MethodPost, "/oauth2PermissionGrants", body, nil) })
	}
	if err != nil {
		return friendly("grant the sign-in permissions", err)
	}
	m.step(p, "Permissions granted for %s (%s)", org.DisplayName, loginScope)

	// 6. The administrator who ran the setup may sign in.
	assign := map[string]string{"principalId": me.ID, "resourceId": spID, "appRoleId": role.ID}
	err = retry(ctx, func() error {
		return g.call(ctx, http.MethodPost, "/servicePrincipals/"+url.PathEscape(spID)+"/appRoleAssignedTo", assign, nil)
	})
	var ge *graphError
	if err != nil && !(errors.As(err, &ge) && (ge.status == http.StatusConflict || strings.Contains(strings.ToLower(ge.message), "already exists"))) {
		return friendly("assign "+me.UPN, err)
	}
	m.step(p, "%s assigned as LocoStor administrator", me.DisplayName)

	// 7. Replace the secret of an earlier setup.
	if found && old.SecretKeyID != "" && old.SecretKeyID != secret.KeyID && old.ClientID == app.AppID {
		_ = g.call(ctx, http.MethodPost, "/applications/"+url.PathEscape(app.ID)+"/removePassword", map[string]string{"keyId": old.SecretKeyID}, nil)
	}

	cfg := Config{
		Enabled:      true,
		TenantID:     org.ID,
		TenantName:   org.DisplayName,
		ClientID:     app.AppID,
		ClientSecret: secret.SecretText,
		SecretKeyID:  secret.KeyID,
		SecretExpiry: secret.End,
		AppObjectID:  app.ID,
		SPObjectID:   spID,
		AppName:      app.DisplayName,
		RoleID:       role.ID,
		RedirectURIs: app.Web.RedirectURIs,
		SetupBy:      me.UPN,
		SetupAt:      time.Now(),
	}
	if err := m.save(cfg); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	m.step(p, "Done – \"Sign in with Microsoft\" is now on the login page")
	return nil
}

// --- OAuth form posts -------------------------------------------------------

type oauthError struct{ code, desc string }

func (e *oauthError) Error() string {
	if e.desc != "" {
		d, _, _ := strings.Cut(e.desc, "\r\n")
		return e.code + ": " + d
	}
	return e.code
}

func (m *Manager) postForm(ctx context.Context, u string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) {
			return fmt.Errorf("Microsoft is not reachable from LocoStor: %w", err)
		}
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(data, &e)
	if resp.StatusCode >= 300 || e.Error != "" {
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &oauthError{code: e.Error, desc: e.Description}
	}
	return json.Unmarshal(data, out)
}
