package sso

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tenantID = "11111111-2222-3333-4444-555555555555"
	adminOID = "aaaaaaaa-0000-0000-0000-000000000001"
)

// fakeMS plays login.microsoftonline.com and graph.microsoft.com.
type fakeMS struct {
	t   *testing.T
	key *rsa.PrivateKey

	mu         sync.Mutex
	calls      []string
	app        map[string]any
	logoTries  int
	logoType   string
	logoSize   int
	spCreated  bool
	grant      map[string]any
	assignment map[string]any
	removed    []string
	idClaims   map[string]any // next ID token
	lastCode   url.Values
}

func newFake(t *testing.T) (*fakeMS, *httptest.Server) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMS{t: t, key: key}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	oldLogin, oldGraph, oldDelay, oldPoll := loginBase, graphBase, retryDelay, minPoll
	loginBase, graphBase, retryDelay, minPoll = srv.URL, srv.URL+"/v1.0", time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { loginBase, graphBase, retryDelay, minPoll = oldLogin, oldGraph, oldDelay, oldPoll })
	return f, srv
}

func (f *fakeMS) json(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	f.calls = append(f.calls, r.Method+" "+path)
	_ = r.ParseForm()
	var body map[string]any
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if strings.HasPrefix(path, "/v1.0/") && r.Header.Get("Authorization") != "Bearer graph-token" {
		f.json(w, 401, map[string]any{"error": map[string]string{"code": "InvalidAuthenticationToken", "message": "no token"}})
		return
	}
	switch {
	case path == "/organizations/oauth2/v2.0/devicecode":
		if r.PostForm.Get("client_id") != setupClientID || !strings.Contains(r.PostForm.Get("scope"), "Application.ReadWrite.All") {
			f.t.Errorf("device code request: %v", r.PostForm)
		}
		f.json(w, 200, map[string]any{"device_code": "dc", "user_code": "ABCD-EFGH", "verification_uri": "https://microsoft.com/devicelogin", "expires_in": 900, "interval": 0})
	case path == "/organizations/oauth2/v2.0/token":
		f.json(w, 200, map[string]any{"access_token": "graph-token", "expires_in": 3600})
	case path == "/v1.0/me":
		f.json(w, 200, map[string]any{"id": adminOID, "userPrincipalName": "admin@contoso.com", "displayName": "Ada Admin"})
	case path == "/v1.0/organization":
		f.json(w, 200, map[string]any{"value": []any{map[string]any{"id": tenantID, "displayName": "Contoso"}}})
	case path == "/v1.0/applications" && r.Method == "GET":
		list := []any{}
		if f.app != nil {
			list = append(list, f.app)
		}
		f.json(w, 200, map[string]any{"value": list})
	case path == "/v1.0/applications" && r.Method == "POST":
		body["id"], body["appId"] = "app-object-1", "client-id-1"
		f.app = body
		f.json(w, 201, body)
	case path == "/v1.0/applications/app-object-1" && r.Method == "GET":
		f.json(w, 200, f.app)
	case path == "/v1.0/applications/app-object-1" && r.Method == "PATCH":
		for k, v := range body {
			f.app[k] = v
		}
		w.WriteHeader(204)
	case path == "/v1.0/applications/app-object-1/logo":
		f.logoTries++
		if f.logoTries == 1 { // not replicated yet
			f.json(w, 404, map[string]any{"error": map[string]string{"code": "Request_ResourceNotFound", "message": "Resource 'app-object-1' does not exist"}})
			return
		}
		data, _ := io.ReadAll(r.Body)
		f.logoType, f.logoSize = r.Header.Get("Content-Type"), len(data)
		w.WriteHeader(204)
	case path == "/v1.0/applications/app-object-1/addPassword":
		f.json(w, 200, map[string]any{"keyId": "key-" + time.Now().Format("150405.000000"), "secretText": "s3cret", "endDateTime": time.Now().AddDate(2, 0, 0)})
	case path == "/v1.0/applications/app-object-1/removePassword":
		f.removed = append(f.removed, body["keyId"].(string))
		w.WriteHeader(204)
	case path == "/v1.0/servicePrincipals" && r.Method == "GET":
		if f.spCreated {
			f.json(w, 200, map[string]any{"value": []any{map[string]any{"id": "sp-1"}}})
		} else {
			f.json(w, 200, map[string]any{"value": []any{}})
		}
	case path == "/v1.0/servicePrincipals" && r.Method == "POST":
		if body["appRoleAssignmentRequired"] != true {
			f.t.Error("enterprise app must require assignment")
		}
		f.spCreated = true
		f.json(w, 201, map[string]any{"id": "sp-1"})
	case path == "/v1.0/servicePrincipals/sp-1" && r.Method == "PATCH":
		w.WriteHeader(204)
	case path == "/v1.0/servicePrincipals(appId='"+graphAppID+"')":
		f.json(w, 200, map[string]any{"id": "graph-sp"})
	case path == "/v1.0/oauth2PermissionGrants" && r.Method == "GET":
		list := []any{}
		if f.grant != nil {
			list = append(list, f.grant)
		}
		f.json(w, 200, map[string]any{"value": list})
	case path == "/v1.0/oauth2PermissionGrants" && r.Method == "POST":
		body["id"] = "grant-1"
		f.grant = body
		f.json(w, 201, body)
	case path == "/v1.0/oauth2PermissionGrants/grant-1" && r.Method == "PATCH":
		f.grant["scope"] = body["scope"]
		w.WriteHeader(204)
	case path == "/v1.0/servicePrincipals/sp-1/appRoleAssignedTo":
		if f.assignment != nil {
			f.json(w, 400, map[string]any{"error": map[string]string{"code": "Request_BadRequest", "message": "Permission being assigned already exists on the object"}})
			return
		}
		f.assignment = body
		f.json(w, 201, body)
	case path == "/"+tenantID+"/discovery/v2.0/keys":
		f.json(w, 200, map[string]any{"keys": []any{map[string]any{
			"kid": "k1", "kty": "RSA", "use": "sig",
			"n": b64.EncodeToString(f.key.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(f.key.E)).Bytes()),
		}}})
	case path == "/"+tenantID+"/oauth2/v2.0/token":
		f.lastCode = r.PostForm
		if r.PostForm.Get("code") != "the-code" || r.PostForm.Get("client_secret") != "s3cret" {
			f.json(w, 400, map[string]any{"error": "invalid_grant", "error_description": "AADSTS70008: bad code"})
			return
		}
		f.json(w, 200, map[string]any{"id_token": f.sign(f.idClaims), "access_token": "x"})
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(404)
	}
}

func (f *fakeMS) sign(claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	c, _ := json.Marshal(claims)
	in := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return in + "." + b64.EncodeToString(sig)
}

func waitSetup(t *testing.T, m *Manager) SetupStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := m.SetupStatus()
		if st.Status == "ok" || st.Status == "error" {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("setup did not finish")
	return SetupStatus{}
}

func TestRedirectURI(t *testing.T) {
	for origin, want := range map[string]string{
		"https://NAS.example.com":     "https://nas.example.com" + CallbackPath,
		"https://192.168.1.5:8443":    "https://192.168.1.5:8443" + CallbackPath,
		"http://localhost:8080":       "http://localhost:8080" + CallbackPath,
		"http://192.168.1.5:8080":     "",
		"http://nas.example.com":      "",
		"":                            "",
		"https://nas.example.com/x/y": "",
	} {
		got, err := RedirectURI(origin)
		if want == "" && err == nil {
			t.Errorf("%q: expected an error, got %q", origin, got)
		}
		if want != "" && got != want {
			t.Errorf("%q: got %q (%v), want %q", origin, got, err, want)
		}
	}
}

func TestSetupAndLogin(t *testing.T) {
	f, _ := newFake(t)
	path := filepath.Join(t.TempDir(), "sso.json")
	m := New(path, "nas")
	if m.Enabled() {
		t.Fatal("enabled before setup")
	}

	st, err := m.StartSetup(context.Background(), "https://nas.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if st.UserCode != "ABCD-EFGH" || st.VerificationURI == "" {
		t.Fatalf("start: %+v", st)
	}
	if st = waitSetup(t, m); st.Status != "ok" {
		t.Fatalf("setup failed: %+v", st)
	}
	if !m.Enabled() {
		t.Fatal("not enabled after setup")
	}
	c := m.config()
	if c.ClientID != "client-id-1" || c.ClientSecret != "s3cret" || c.TenantID != tenantID || c.SPObjectID != "sp-1" || c.RoleID == "" || c.SetupBy != "admin@contoso.com" {
		t.Errorf("config: %+v", c)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("config file: %v %v", fi, err)
	}
	if f.app["displayName"] != "LocoStor (nas)" || f.app["signInAudience"] != "AzureADMyOrg" {
		t.Errorf("app: %v", f.app)
	}
	if f.logoType != "image/png" || f.logoSize != len(logoPNG) || f.logoSize > 100<<10 {
		t.Errorf("logo: %q %d bytes", f.logoType, f.logoSize)
	}
	if f.grant["consentType"] != "AllPrincipals" || f.grant["resourceId"] != "graph-sp" || f.grant["scope"] != loginScope {
		t.Errorf("grant: %v", f.grant)
	}
	if f.assignment["principalId"] != adminOID || f.assignment["appRoleId"] != c.RoleID {
		t.Errorf("assignment: %v (role %s)", f.assignment, c.RoleID)
	}
	if p := m.Public(); p.ClientID != "client-id-1" || !strings.Contains(p.UsersURL, "sp-1") {
		t.Errorf("public: %+v", p)
	}
	raw, _ := os.ReadFile(path)
	if pub, _ := json.Marshal(m.Public()); strings.Contains(string(pub), "s3cret") || !strings.Contains(string(raw), "s3cret") {
		t.Error("secret must be stored but not shown")
	}

	// --- login ---
	claims := func(nonce string) map[string]any {
		return map[string]any{
			"iss": loginBase + "/" + tenantID + "/v2.0", "aud": "client-id-1", "tid": tenantID, "oid": adminOID,
			"nonce": nonce, "exp": time.Now().Add(time.Hour).Unix(), "nbf": time.Now().Unix(), "iat": time.Now().Unix(),
			"name": "Ada Admin", "preferred_username": "admin@contoso.com", "roles": []string{AdminRole},
		}
	}
	begin := func(host string) (state, nonce string, err error) {
		r := httptest.NewRequest("GET", "https://"+host+"/api/auth/sso/login", nil)
		u, state, err := m.BeginLogin(r)
		if err != nil {
			return "", "", err
		}
		pu, _ := url.Parse(u)
		q := pu.Query()
		if !strings.HasPrefix(u, loginBase+"/"+tenantID+"/oauth2/v2.0/authorize?") || q.Get("redirect_uri") != "https://nas.example.com"+CallbackPath ||
			q.Get("code_challenge_method") != "S256" || q.Get("state") != state {
			t.Errorf("authorize URL: %s", u)
		}
		return state, q.Get("nonce"), nil
	}
	callback := func(state, cookie string) (Identity, error) {
		r := httptest.NewRequest("GET", "https://nas.example.com"+CallbackPath+"?code=the-code&state="+url.QueryEscape(state), nil)
		return m.FinishLogin(context.Background(), r, cookie)
	}

	if _, _, err := begin("other.example.com"); err == nil || !strings.Contains(err.Error(), "nas.example.com") {
		t.Errorf("unregistered address: %v", err)
	}

	state, nonce, err := begin("nas.example.com")
	if err != nil {
		t.Fatal(err)
	}
	f.idClaims = claims(nonce)
	id, err := callback(state, state)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if id.ObjectID != adminOID || id.Username != "admin@contoso.com" {
		t.Errorf("identity: %+v", id)
	}
	if f.lastCode.Get("code_verifier") == "" || f.lastCode.Get("redirect_uri") != "https://nas.example.com"+CallbackPath {
		t.Errorf("token request: %v", f.lastCode)
	}
	if _, err := callback(state, state); err == nil {
		t.Error("state must be usable only once")
	}

	// Started in another browser (cookie missing).
	state, nonce, _ = begin("nas.example.com")
	f.idClaims = claims(nonce)
	if _, err := callback(state, ""); err == nil {
		t.Error("login without the state cookie accepted")
	}

	// Rejected tokens.
	for name, mod := range map[string]func(map[string]any){
		"no role":      func(c map[string]any) { delete(c, "roles") },
		"other tenant": func(c map[string]any) { c["tid"] = "99999999-2222-3333-4444-555555555555" },
		"other app":    func(c map[string]any) { c["aud"] = "someone-else" },
		"bad nonce":    func(c map[string]any) { c["nonce"] = "x" },
		"expired":      func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
		"issuer":       func(c map[string]any) { c["iss"] = "https://evil.example/v2.0" },
	} {
		state, nonce, _ := begin("nas.example.com")
		cl := claims(nonce)
		mod(cl)
		f.idClaims = cl
		if _, err := callback(state, state); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// A token signed by someone else.
	state, nonce, _ = begin("nas.example.com")
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	good := f.key
	f.key = other
	f.idClaims = claims(nonce)
	f.mu.Lock()
	tok := f.sign(f.idClaims)
	f.mu.Unlock()
	f.key = good
	if _, err := m.verifyIDToken(context.Background(), m.config(), tok, nonce); err == nil {
		t.Error("forged signature accepted")
	}
	_ = state

	// Microsoft reports a user that is not assigned.
	r := httptest.NewRequest("GET", "https://nas.example.com"+CallbackPath+"?error=access_denied&error_description="+url.QueryEscape("AADSTS50105: not assigned"), nil)
	if _, err := m.FinishLogin(context.Background(), r, ""); err == nil || !strings.Contains(err.Error(), "Users and groups") {
		t.Errorf("not assigned: %v", err)
	}

	// --- run the assistant again from a second address: reuse the app ---
	oldKey := c.SecretKeyID
	if _, err := m.StartSetup(context.Background(), "https://nas2.example.com:8443"); err != nil {
		t.Fatal(err)
	}
	if st := waitSetup(t, m); st.Status != "ok" {
		t.Fatalf("second setup: %+v", st)
	}
	c = m.config()
	if c.ClientID != "client-id-1" || !slices.Contains(c.RedirectURIs, "https://nas.example.com"+CallbackPath) || !slices.Contains(c.RedirectURIs, "https://nas2.example.com:8443"+CallbackPath) {
		t.Errorf("second setup config: %+v", c)
	}
	if !slices.Contains(f.removed, oldKey) || c.SecretKeyID == oldKey {
		t.Errorf("old secret not replaced: removed %v, now %s", f.removed, c.SecretKeyID)
	}
	if n := countPrefix(f.calls, "POST /v1.0/applications"); n != 1 {
		t.Errorf("apps created: %d", n)
	}

	// Turning it off keeps the IDs for the next setup but drops the secret.
	if err := m.Disable(); err != nil {
		t.Fatal(err)
	}
	if m.Enabled() || m.config().ClientSecret != "" || m.config().AppObjectID == "" {
		t.Errorf("after disable: %+v", m.config())
	}
	if _, _, err := begin("nas.example.com"); err == nil {
		t.Error("login possible after disable")
	}
}

func countPrefix(calls []string, exact string) int {
	n := 0
	for _, c := range calls {
		if c == exact {
			n++
		}
	}
	return n
}

func TestSetupPermissionDenied(t *testing.T) {
	_, srv := newFake(t)
	// Graph refuses to create the app.
	deny := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/v1.0/applications" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":"Authorization_RequestDenied","message":"Insufficient privileges to complete the operation."}}`))
			return
		}
		srv.Config.Handler.(*fakeMS).ServeHTTP(w, r)
	})
	srv2 := httptest.NewServer(deny)
	defer srv2.Close()
	loginBase, graphBase = srv2.URL, srv2.URL+"/v1.0"

	m := New(filepath.Join(t.TempDir(), "sso.json"), "")
	if _, err := m.StartSetup(context.Background(), "https://nas.example.com"); err != nil {
		t.Fatal(err)
	}
	st := waitSetup(t, m)
	if st.Status != "error" || !strings.Contains(st.Error, "Global Administrator") {
		t.Errorf("status: %+v", st)
	}
	if m.Enabled() {
		t.Error("enabled after a failed setup")
	}
}
