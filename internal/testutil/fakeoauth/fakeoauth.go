//go:build testoauth

package fakeoauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultTestClientID is the canonical test client_id from docs/contracts/fake-oauth.md §1.2.
	DefaultTestClientID = "test_client_id_0000000000000000"
	// DefaultTestClientSecret intentionally ends with '=' to verify %3D form encoding (fake-oauth.md §1.2).
	DefaultTestClientSecret = "test_secret_0000000000000000000000000000000="

	authCodeTTL = 10 * time.Minute
)

// User represents a simulated Nanako account returned by /oauth/userinfo.
type User struct {
	Sub     string `json:"sub"`
	Name    string `json:"name"`
	Picture string `json:"picture"`
}

// Preset simulated accounts matching docs/contracts/fake-oauth.md §1.2 & §3.
var (
	AdminUUIDUser = User{
		Sub:     "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f",
		Name:    "nanako",
		Picture: "https://cdn.nanako.org/avatars/demo.png",
	}
	AdminLegacyNumericUser = User{
		Sub:     "42",
		Name:    "legacy-admin",
		Picture: "",
	}
	UnauthorizedUser = User{
		Sub:     "9999",
		Name:    "outsider",
		Picture: "https://cdn.nanako.org/avatars/outsider.png",
	}
)

// IssuedTokenPair records tokens minted by POST /oauth/token so AC-46 tests can
// verify none of them ever appear in SQLite or server logs.
type IssuedTokenPair struct {
	AccessToken  string
	RefreshToken string
}

// Config configures the fake Nanako OAuth 2.0 provider.
type Config struct {
	ClientID      string
	ClientSecret  string
	RedirectURIs  []string
	AllowedScopes []string
	DefaultUser   User
	ManualMode    bool
	Now           func() time.Time
}

type authCodeRecord struct {
	code                string
	clientID            string
	redirectURI         string
	codeChallenge       string
	codeChallengeMethod string
	user                User
	expiresAt           time.Time
	used                bool
}

type tokenRecord struct {
	user    User
	revoked bool
}

type injectedFailure struct {
	status           int
	errorCode        string
	errorDescription string
	oneShot          bool
}

// Provider implements the four manual Nanako OAuth 2.0 endpoints and enforces all
// real Nanako protocol constraints documented in docs/contracts/fake-oauth.md §2.
type Provider struct {
	clientID      string
	clientSecret  string
	redirectURIs  map[string]struct{}
	allowedScopes map[string]struct{}
	manualMode    bool
	now           func() time.Time

	wellKnownHits atomic.Int64
	revokeCalls   atomic.Int64

	mu            sync.Mutex
	currentUser   User
	denyNext      bool
	tokenFault    *injectedFailure
	userInfoFault *injectedFailure
	codes         map[string]*authCodeRecord
	accessTokens  map[string]*tokenRecord
	refreshTokens map[string]*tokenRecord
	issuedTokens  []IssuedTokenPair
}

// Server wraps a Provider with an in-memory httptest.Server.
type Server struct {
	*Provider
	HTTPServer *httptest.Server
}

// NewProvider creates a fake Nanako OAuth 2.0 HTTP handler.
func NewProvider(cfg Config) *Provider {
	clientID := cfg.ClientID
	if clientID == "" {
		clientID = DefaultTestClientID
	}
	clientSecret := cfg.ClientSecret
	if clientSecret == "" {
		clientSecret = DefaultTestClientSecret
	}
	redirects := make(map[string]struct{}, len(cfg.RedirectURIs))
	for _, u := range cfg.RedirectURIs {
		if u != "" {
			redirects[u] = struct{}{}
		}
	}
	scopes := make(map[string]struct{})
	if len(cfg.AllowedScopes) == 0 {
		scopes["profile"] = struct{}{}
	} else {
		for _, sc := range cfg.AllowedScopes {
			scopes[sc] = struct{}{}
		}
	}
	defaultUser := cfg.DefaultUser
	if defaultUser.Sub == "" {
		defaultUser = AdminUUIDUser
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Provider{
		clientID:      clientID,
		clientSecret:  clientSecret,
		redirectURIs:  redirects,
		allowedScopes: scopes,
		manualMode:    cfg.ManualMode,
		now:           nowFn,
		currentUser:   defaultUser,
		codes:         make(map[string]*authCodeRecord),
		accessTokens:  make(map[string]*tokenRecord),
		refreshTokens: make(map[string]*tokenRecord),
	}
}

// NewServer starts an httptest.NewServer backed by a new Provider.
func NewServer(cfg Config) *Server {
	p := NewProvider(cfg)
	ts := httptest.NewServer(p.Handler())
	return &Server{
		Provider:   p,
		HTTPServer: ts,
	}
}

// URL returns the base URL of the running httptest.Server.
func (s *Server) URL() string {
	return s.HTTPServer.URL
}

// Close shuts down the underlying httptest.Server.
func (s *Server) Close() {
	s.HTTPServer.Close()
}

// AddRedirectURI registers an exact allowed redirect_uri at runtime (helpful in tests
// where the panel's dynamic httptest port is allocated after fakeoauth starts).
func (p *Provider) AddRedirectURI(uri string) {
	p.mu.Lock()
	p.redirectURIs[uri] = struct{}{}
	p.mu.Unlock()
}

// SetCurrentUser sets the simulated account returned on subsequent logins in auto mode.
func (p *Provider) SetCurrentUser(u User) {
	p.mu.Lock()
	p.currentUser = u
	p.denyNext = false
	p.mu.Unlock()
}

// SetDenyNext configures the next /oauth/authorize request in auto mode to redirect
// back with ?error=access_denied&state=...
func (p *Provider) SetDenyNext(deny bool) {
	p.mu.Lock()
	p.denyNext = deny
	p.mu.Unlock()
}

// InjectNextTokenError makes the next POST /oauth/token request fail with the given HTTP status and OAuth error code.
func (p *Provider) InjectNextTokenError(status int, errorCode, description string) {
	p.mu.Lock()
	p.tokenFault = &injectedFailure{
		status:           status,
		errorCode:        errorCode,
		errorDescription: description,
		oneShot:          true,
	}
	p.mu.Unlock()
}

// ClearFaults removes any active fault injection rules.
func (p *Provider) ClearFaults() {
	p.mu.Lock()
	p.tokenFault = nil
	p.userInfoFault = nil
	p.denyNext = false
	p.mu.Unlock()
}

// WellKnownHits returns how many times /.well-known/* was requested (must always remain 0).
func (p *Provider) WellKnownHits() int64 {
	return p.wellKnownHits.Load()
}

// RevokeCalls returns how many valid POST /oauth/revoke requests were processed.
func (p *Provider) RevokeCalls() int64 {
	return p.revokeCalls.Load()
}

// IssuedTokens returns a copy of all token pairs minted by POST /oauth/token.
func (p *Provider) IssuedTokens() []IssuedTokenPair {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]IssuedTokenPair, len(p.issuedTokens))
	copy(out, p.issuedTokens)
	return out
}

// Handler returns the HTTP handler exposing ONLY the four manual Nanako OAuth endpoints.
func (p *Provider) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/authorize", p.handleAuthorize)
	mux.HandleFunc("/oauth/token", p.handleToken)
	mux.HandleFunc("/oauth/userinfo", p.handleUserInfo)
	mux.HandleFunc("/oauth/revoke", p.handleRevoke)
	mux.HandleFunc("/.well-known/", func(w http.ResponseWriter, _ *http.Request) {
		p.wellKnownHits.Add(1)
		writeOAuthJSON(w, http.StatusInternalServerError, map[string]string{
			"error":             "well_known_forbidden",
			"error_description": "Nanako .well-known discovery must never be called",
		})
	})
	return mux
}

func (p *Provider) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")

	p.mu.Lock()
	_, redirectAllowed := p.redirectURIs[redirectURI]
	p.mu.Unlock()

	// 1. client_id & redirect_uri required; redirect_uri must match pre-registered list byte-for-byte.
	if clientID == "" || clientID != p.clientID {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid_client",
		})
		return
	}
	if redirectURI == "" || !redirectAllowed {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid_redirect_uri",
		})
		return
	}

	// 2. response_type must be "code".
	if q.Get("response_type") != "code" {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error": "unsupported_response_type",
		})
		return
	}

	// 3. scope split strictly by single space ' '.
	if !q.Has("scope") {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error":             "invalid_scope",
			"error_description": "scope '' 不被允许",
		})
		return
	}
	rawScope := q.Get("scope")
	scopeParts := strings.Split(rawScope, " ")
	for _, tok := range scopeParts {
		if tok == "" {
			writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
				"error":             "invalid_scope",
				"error_description": "scope '' 不被允许",
			})
			return
		}
		if _, ok := p.allowedScopes[tok]; !ok {
			writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
				"error":             "invalid_scope",
				"error_description": fmt.Sprintf("scope '%s' 不被允许", tok),
			})
			return
		}
	}

	// 4. Case-sensitive PKCE: only exact uppercase "S256" is treated as S256; lowercase "s256" falls back to "plain".
	codeChallenge := q.Get("code_challenge")
	rawMethod := q.Get("code_challenge_method")
	effectiveMethod := "plain"
	if rawMethod == "S256" {
		effectiveMethod = "S256"
	}

	rawState := q.Get("state")

	// 6. Browser manual account picker mode vs CI automatic mode.
	choice := q.Get("_fake_choice")
	if p.manualMode && choice == "" {
		p.renderManualPicker(w, q)
		return
	}

	p.mu.Lock()
	selectedUser := p.currentUser
	deny := p.denyNext
	p.denyNext = false
	p.mu.Unlock()

	switch choice {
	case "admin_uuid":
		selectedUser = AdminUUIDUser
		deny = false
	case "admin_numeric":
		selectedUser = AdminLegacyNumericUser
		deny = false
	case "unauthorized":
		selectedUser = UnauthorizedUser
		deny = false
	case "deny":
		deny = true
	}

	// 5. Splice state verbatim without URL escaping (fake-oauth.md §2.1 item 5).
	if deny {
		loc := redirectURI + "?error=access_denied"
		if q.Has("state") {
			loc += "&state=" + rawState
		}
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusFound)
		return
	}

	code := generate44CharTrailingEqToken("fake_cd_")
	p.mu.Lock()
	p.codes[code] = &authCodeRecord{
		code:                code,
		clientID:            clientID,
		redirectURI:         redirectURI,
		codeChallenge:       codeChallenge,
		codeChallengeMethod: effectiveMethod,
		user:                selectedUser,
		expiresAt:           p.now().Add(authCodeTTL),
	}
	p.mu.Unlock()

	loc := redirectURI + "?code=" + code
	if q.Has("state") {
		loc += "&state=" + rawState
	}
	w.Header().Set("Location", loc)
	w.WriteHeader(http.StatusFound)
}

func (p *Provider) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	p.mu.Lock()
	if p.tokenFault != nil {
		fault := *p.tokenFault
		if fault.oneShot {
			p.tokenFault = nil
		}
		p.mu.Unlock()
		resp := map[string]string{"error": fault.errorCode}
		if fault.errorDescription != "" {
			resp["error_description"] = fault.errorDescription
		}
		writeOAuthJSON(w, fault.status, resp)
		return
	}
	p.mu.Unlock()

	form, status, errResp := p.parseStrictClientSecretPostForm(r)
	if errResp != nil {
		writeOAuthJSON(w, status, errResp)
		return
	}

	if form.Get("grant_type") != "authorization_code" {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error": "unsupported_grant_type",
		})
		return
	}

	code := form.Get("code")
	redirectURI := form.Get("redirect_uri")
	codeVerifier := form.Get("code_verifier")

	p.mu.Lock()
	rec, exists := p.codes[code]
	if !exists || rec.used {
		p.mu.Unlock()
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error":             "invalid_grant",
			"error_description": "授权码无效或已使用",
		})
		return
	}
	rec.used = true
	now := p.now()
	p.mu.Unlock()

	if now.After(rec.expiresAt) || rec.clientID != p.clientID || rec.redirectURI != redirectURI {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error":             "invalid_grant",
			"error_description": "授权码已过期或回调地址不匹配",
		})
		return
	}

	// PKCE check.
	if rec.codeChallenge == "" || codeVerifier == "" {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error":             "invalid_grant",
			"error_description": "code_verifier 验证失败",
		})
		return
	}
	var pkceValid bool
	if rec.codeChallengeMethod == "S256" {
		sum := sha256.Sum256([]byte(codeVerifier))
		computed := base64.RawURLEncoding.EncodeToString(sum[:])
		pkceValid = computed == rec.codeChallenge
	} else {
		pkceValid = codeVerifier == rec.codeChallenge
	}
	if !pkceValid {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error":             "invalid_grant",
			"error_description": "code_verifier 验证失败",
		})
		return
	}

	accessToken := generate44CharTrailingEqToken("fake_at_")
	refreshToken := generate44CharTrailingEqToken("fake_rt_")

	p.mu.Lock()
	p.accessTokens[accessToken] = &tokenRecord{user: rec.user}
	p.refreshTokens[refreshToken] = &tokenRecord{user: rec.user}
	p.issuedTokens = append(p.issuedTokens, IssuedTokenPair{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	})
	p.mu.Unlock()

	// Note: intentionally omits id_token per real Nanako OAuth 2.0 (fake-oauth.md §2.2 item 5).
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"expires_in":    7200,
		"refresh_token": refreshToken,
		"scope":         "profile",
	})
}

func (p *Provider) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	authHeader := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHeader, "Bearer ") {
		writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "invalid_token",
		})
		return
	}
	rawToken := strings.TrimPrefix(authHeader, "Bearer ")
	if rawToken == "" {
		writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "invalid_token",
		})
		return
	}

	p.mu.Lock()
	rec, ok := p.accessTokens[rawToken]
	valid := ok && !rec.revoked
	var user User
	if valid {
		user = rec.user
	}
	p.mu.Unlock()

	if !valid {
		writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "invalid_token",
		})
		return
	}

	writeOAuthJSON(w, http.StatusOK, user)
}

func (p *Provider) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	form, status, errResp := p.parseStrictClientSecretPostForm(r)
	if errResp != nil {
		writeOAuthJSON(w, status, errResp)
		return
	}

	token := form.Get("token")
	if token == "" {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid_request",
		})
		return
	}

	p.mu.Lock()
	if rec, ok := p.accessTokens[token]; ok {
		rec.revoked = true
	}
	if rec, ok := p.refreshTokens[token]; ok {
		rec.revoked = true
	}
	p.mu.Unlock()

	p.revokeCalls.Add(1)
	writeOAuthJSON(w, http.StatusOK, map[string]any{})
}

func (p *Provider) parseStrictClientSecretPostForm(r *http.Request) (url.Values, int, map[string]string) {
	// Reject HTTP Basic auth: Nanako strictly accepts client_secret_post only (fake-oauth.md §2.2 item 1).
	if r.Header.Get("Authorization") != "" {
		return nil, http.StatusUnauthorized, map[string]string{
			"error":             "invalid_client",
			"error_description": "仅支持 client_secret_post 认证",
		}
	}

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		return nil, http.StatusBadRequest, map[string]string{
			"error":             "unsupported_grant_type",
			"error_description": "Content-Type 必须为 application/x-www-form-urlencoded",
		}
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return nil, http.StatusBadRequest, map[string]string{
			"error": "invalid_request",
		}
	}

	bodyStr := string(rawBody)
	if bodyStr == "" {
		return nil, http.StatusUnauthorized, map[string]string{
			"error": "invalid_client",
		}
	}
	// Verify every key=value pair properly percent-encodes any '=' inside values as %3D.
	for _, pair := range strings.Split(bodyStr, "&") {
		if strings.Count(pair, "=") != 1 {
			return nil, http.StatusBadRequest, map[string]string{
				"error":             "invalid_request",
				"error_description": "表单参数格式错误(包含未编码的 '=')",
			}
		}
	}

	values, err := url.ParseQuery(bodyStr)
	if err != nil {
		return nil, http.StatusBadRequest, map[string]string{
			"error": "invalid_request",
		}
	}

	if values.Get("client_id") != p.clientID || values.Get("client_secret") != p.clientSecret {
		return nil, http.StatusUnauthorized, map[string]string{
			"error": "invalid_client",
		}
	}
	return values, http.StatusOK, nil
}

// generate44CharTrailingEqToken generates an opaque 44-character token starting with
// an 8-character prefix (e.g. "fake_at_", "fake_rt_", "fake_cd_") and ending with "="
// per docs/contracts/fake-oauth.md §2.2 item 5.
func generate44CharTrailingEqToken(prefix8 string) string {
	var buf [27]byte
	_, _ = rand.Read(buf[:])
	mid := base64.RawURLEncoding.EncodeToString(buf[:]) // 36 chars
	return prefix8 + mid[:35] + "="                     // 8 + 35 + 1 = 44 chars
}

type manualPickerPageData struct {
	AdminUUIDHref    string
	AdminNumericHref string
	UnauthorizedHref string
	DenyHref         string
}

var manualPickerTmpl = template.Must(template.New("fake_picker").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>本地假 Nanako OAuth 授权页</title>
  <style>
    body { font-family: system-ui, sans-serif; background: #f6f7f9; margin: 0; padding: 24px; }
    .card { max-width: 440px; margin: 40px auto; background: #fff; border: 1px solid #e3e6ea; border-radius: 8px; padding: 24px; }
    h1 { font-size: 18px; margin: 0 0 16px; }
    a { display: block; padding: 12px 16px; margin-bottom: 10px; border-radius: 8px; text-decoration: none; background: #2563eb; color: #fff; text-align: center; }
    a.secondary { background: #4b5563; }
    a.danger { background: #dc2626; }
  </style>
</head>
<body>
  <div class="card">
    <h1>本地假 Nanako OAuth 账号选择</h1>
    <a href="{{.AdminUUIDHref}}">以管理员登录（UUID 账号）</a>
    <a href="{{.AdminNumericHref}}">以管理员登录（数字老账号 sub=42）</a>
    <a class="secondary" href="{{.UnauthorizedHref}}">以无权限用户登录（sub=9999）</a>
    <a class="danger" href="{{.DenyHref}}">模拟拒绝授权（access_denied）</a>
  </div>
</body>
</html>`))

func buildManualChoiceHref(q url.Values, choice string) string {
	cloned := make(url.Values, len(q)+1)
	for k, vals := range q {
		cp := make([]string, len(vals))
		copy(cp, vals)
		cloned[k] = cp
	}
	cloned.Set("_fake_choice", choice)
	return (&url.URL{
		Path:     "/oauth/authorize",
		RawQuery: cloned.Encode(),
	}).String()
}

func (p *Provider) renderManualPicker(w http.ResponseWriter, q url.Values) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_ = manualPickerTmpl.Execute(w, manualPickerPageData{
		AdminUUIDHref:    buildManualChoiceHref(q, "admin_uuid"),
		AdminNumericHref: buildManualChoiceHref(q, "admin_numeric"),
		UnauthorizedHref: buildManualChoiceHref(q, "unauthorized"),
		DenyHref:         buildManualChoiceHref(q, "deny"),
	})
}

func writeOAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
