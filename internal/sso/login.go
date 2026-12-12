package sso

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Phydran6/LocoStor/internal/valid"
)

const (
	loginTTL   = 10 * time.Minute
	maxPending = 200
	clockSkew  = 5 * time.Minute
)

type pendingLogin struct {
	nonce    string
	verifier string
	redirect string
	expires  time.Time
}

// Identity is the Microsoft account that signed in.
type Identity struct {
	ObjectID string
	Username string // preferred_username, usually the UPN
	Name     string
}

var b64 = base64.RawURLEncoding

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b64.EncodeToString(b)
}

// RequestOrigin returns scheme://host as the browser sees LocoStor (also
// behind a TLS-terminating reverse proxy).
func RequestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host, _, _ = strings.Cut(fh, ",")
	}
	return scheme + "://" + strings.ToLower(strings.TrimSpace(host))
}

// BeginLogin returns the Microsoft sign-in address and the state value the
// caller stores in a cookie (it binds the answer to this browser).
func (m *Manager) BeginLogin(r *http.Request) (authURL, state string, err error) {
	c := m.config()
	if !m.Enabled() {
		return "", "", errNotConfigured
	}
	redirect := RequestOrigin(r) + CallbackPath
	if !slices.Contains(c.RedirectURIs, redirect) {
		addrs := make([]string, len(c.RedirectURIs))
		for i, u := range c.RedirectURIs {
			addrs[i] = strings.TrimSuffix(u, CallbackPath)
		}
		return "", "", valid.Errorf("Sign-in with Microsoft is set up for %s. Open LocoStor there, or run the assistant again from this address.", strings.Join(addrs, ", "))
	}
	state, nonce, verifier := randomString(24), randomString(24), randomString(32)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {c.ClientID},
		"response_type":         {"code"},
		"response_mode":         {"query"},
		"redirect_uri":          {redirect},
		"scope":                 {"openid profile email"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {b64.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"prompt":                {"select_account"},
	}
	m.mu.Lock()
	now := time.Now()
	for k, p := range m.pending {
		if now.After(p.expires) {
			delete(m.pending, k)
		}
	}
	// Anyone can start a login, so the oldest makes room instead of
	// refusing new ones.
	for len(m.pending) >= maxPending {
		var oldest string
		for k, p := range m.pending {
			if oldest == "" || p.expires.Before(m.pending[oldest].expires) {
				oldest = k
			}
		}
		delete(m.pending, oldest)
	}
	m.pending[state] = pendingLogin{nonce: nonce, verifier: verifier, redirect: redirect, expires: now.Add(loginTTL)}
	m.mu.Unlock()
	return loginBase + "/" + url.PathEscape(c.TenantID) + "/oauth2/v2.0/authorize?" + q.Encode(), state, nil
}

// FinishLogin handles Microsoft's answer (the callback request) and returns
// the signed-in account if it may use LocoStor. cookieState is the state
// value stored in the browser by BeginLogin.
func (m *Manager) FinishLogin(ctx context.Context, r *http.Request, cookieState string) (Identity, error) {
	c := m.config()
	if !m.Enabled() {
		return Identity{}, errNotConfigured
	}
	q := r.URL.Query()
	state := q.Get("state")
	m.mu.Lock()
	p, ok := m.pending[state]
	delete(m.pending, state)
	m.mu.Unlock()
	if e := q.Get("error"); e != "" {
		return Identity{}, msError(e, q.Get("error_description"), c)
	}
	if !ok || state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(cookieState)) != 1 || time.Now().After(p.expires) {
		return Identity{}, errors.New("the sign-in expired or was started in another browser – please try again")
	}
	code := q.Get("code")
	if code == "" {
		return Identity{}, errors.New("Microsoft sent no authorization code")
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	err := m.postForm(ctx, loginBase+"/"+url.PathEscape(c.TenantID)+"/oauth2/v2.0/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
		"code":          {code},
		"redirect_uri":  {p.redirect},
		"code_verifier": {p.verifier},
		"scope":         {"openid profile email"},
	}, &tok)
	if err != nil {
		var oe *oauthError
		if errors.As(err, &oe) && strings.Contains(oe.desc, "AADSTS7000222") {
			return Identity{}, errors.New("the client secret of the LocoStor app has expired – log in with your password and run the Microsoft sign-in assistant again (Settings)")
		}
		return Identity{}, fmt.Errorf("Microsoft refused the sign-in: %w", err)
	}
	return m.verifyIDToken(ctx, c, tok.IDToken, p.nonce)
}

// msError explains errors Microsoft reports in the callback.
func msError(code, desc string, c Config) error {
	switch {
	case strings.Contains(desc, "AADSTS50105"):
		return fmt.Errorf("your Microsoft account is not allowed to use LocoStor. An administrator can add it in the Entra admin center: Enterprise apps → %s → Users and groups (role \"LocoStor administrator\")", c.AppName)
	case code == "access_denied":
		return errors.New("the sign-in was cancelled")
	}
	d, _, _ := strings.Cut(desc, "\r\n")
	if d == "" {
		d = code
	}
	return fmt.Errorf("Microsoft reported: %s", d)
}

type idClaims struct {
	Iss               string   `json:"iss"`
	Aud               string   `json:"aud"`
	Tid               string   `json:"tid"`
	Oid               string   `json:"oid"`
	Nonce             string   `json:"nonce"`
	Exp               int64    `json:"exp"`
	Nbf               int64    `json:"nbf"`
	Iat               int64    `json:"iat"`
	Name              string   `json:"name"`
	PreferredUsername string   `json:"preferred_username"`
	Roles             []string `json:"roles"`
}

// verifyIDToken checks signature and claims of the ID token and that the
// user holds the LocoStor administrator role.
func (m *Manager) verifyIDToken(ctx context.Context, c Config, raw, nonce string) (Identity, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Identity{}, errors.New("Microsoft sent no valid ID token")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &hdr) != nil || hdr.Alg != "RS256" || hdr.Kid == "" {
		return Identity{}, errors.New("ID token: unsupported header")
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return Identity{}, errors.New("ID token: bad signature encoding")
	}
	key, err := m.signingKey(ctx, c.TenantID, hdr.Kid)
	if err != nil {
		return Identity{}, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return Identity{}, errors.New("ID token: invalid signature")
	}
	pb, err := b64.DecodeString(parts[1])
	var cl idClaims
	if err != nil || json.Unmarshal(pb, &cl) != nil {
		return Identity{}, errors.New("ID token: unreadable claims")
	}
	now := time.Now()
	switch {
	case cl.Iss != loginBase+"/"+c.TenantID+"/v2.0":
		return Identity{}, fmt.Errorf("ID token from the wrong issuer %q", cl.Iss)
	case cl.Aud != c.ClientID:
		return Identity{}, errors.New("ID token for another app")
	case !strings.EqualFold(cl.Tid, c.TenantID):
		return Identity{}, errors.New("this account belongs to another organization")
	case subtle.ConstantTimeCompare([]byte(cl.Nonce), []byte(nonce)) != 1:
		return Identity{}, errors.New("ID token: nonce does not match")
	case now.After(time.Unix(cl.Exp, 0).Add(clockSkew)):
		return Identity{}, errors.New("ID token expired – check the clock of the LocoStor container")
	case cl.Nbf != 0 && now.Add(clockSkew).Before(time.Unix(cl.Nbf, 0)):
		return Identity{}, errors.New("ID token not yet valid – check the clock of the LocoStor container")
	case cl.Oid == "":
		return Identity{}, errors.New("ID token without user")
	}
	id := Identity{ObjectID: cl.Oid, Username: cl.PreferredUsername, Name: cl.Name}
	if !slices.Contains(cl.Roles, AdminRole) {
		who := id.Username
		if who == "" {
			who = id.Name
		}
		return Identity{}, fmt.Errorf("%s does not have the role \"LocoStor administrator\". An administrator can assign it in the Entra admin center: Enterprise apps → %s → Users and groups", who, c.AppName)
	}
	return id, nil
}

// --- signing keys -------------------------------------------------------------

type jwksCache struct {
	tenant  string
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

// signingKey returns the tenant's key kid, fetching the key set when it is
// unknown (Microsoft rotates keys) - at most once a minute.
func (m *Manager) signingKey(ctx context.Context, tenant, kid string) (*rsa.PublicKey, error) {
	m.mu.Lock()
	cache := m.jwks
	m.mu.Unlock()
	if cache.tenant == tenant {
		if k, ok := cache.keys[kid]; ok && time.Since(cache.fetched) < 24*time.Hour {
			return k, nil
		}
		if time.Since(cache.fetched) < time.Minute {
			return nil, errors.New("ID token signed with an unknown key")
		}
	}
	keys, err := m.fetchKeys(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("load Microsoft's signing keys: %w", err)
	}
	m.mu.Lock()
	m.jwks = jwksCache{tenant: tenant, keys: keys, fetched: time.Now()}
	m.mu.Unlock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, errors.New("ID token signed with an unknown key")
}

func (m *Manager) fetchKeys(ctx context.Context, tenant string) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loginBase+"/"+url.PathEscape(tenant)+"/discovery/v2.0/keys", nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err := json.Unmarshal(data, &set); err != nil {
		return nil, err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		n, err1 := b64.DecodeString(k.N)
		e, err2 := b64.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return nil, errors.New("no keys")
	}
	return keys, nil
}
