//go:build testoauth

package fakeoauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestFakeOAuthEnforcesNanakoProtocolConstraints(t *testing.T) {
	const redirectURI = "http://localhost:8080/auth/callback"
	srv := NewServer(Config{
		ClientID:     DefaultTestClientID,
		ClientSecret: DefaultTestClientSecret,
		RedirectURIs: []string{redirectURI},
	})
	defer srv.Close()

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. /.well-known/openid-configuration must fail with 500 and increment hit counter.
	resp, err := noRedirectClient.Get(srv.URL() + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatalf("GET well-known: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || srv.WellKnownHits() != 1 {
		t.Fatalf("well-known status=%d hits=%d, want 500 and 1", resp.StatusCode, srv.WellKnownHits())
	}

	// 2. redirect_uri mismatch returns 400 invalid_redirect_uri without redirecting.
	resp, err = noRedirectClient.Get(srv.URL() + "/oauth/authorize?client_id=" + DefaultTestClientID + "&redirect_uri=http://localhost:8080/auth/callback/&response_type=code&scope=profile")
	if err != nil {
		t.Fatalf("GET authorize bad redirect_uri: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_redirect_uri") {
		t.Fatalf("bad redirect_uri = %d %s", resp.StatusCode, string(body))
	}

	// 3. scope validation: openid profile, trailing space, double space must all return 400 invalid_scope.
	for _, badScope := range []string{"openid%20profile", "profile%20", "%20profile", "profile%20%20profile", ""} {
		u := srv.URL() + "/oauth/authorize?client_id=" + DefaultTestClientID +
			"&redirect_uri=" + url.QueryEscape(redirectURI) +
			"&response_type=code&scope=" + badScope
		resp, err = noRedirectClient.Get(u)
		if err != nil {
			t.Fatalf("GET authorize scope %q: %v", badScope, err)
		}
		body, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_scope") {
			t.Fatalf("scope %q = %d %s, want 400 invalid_scope", badScope, resp.StatusCode, string(body))
		}
	}

	// 4. Lowercase code_challenge_method=s256 must be recorded as plain and fail S256 verifier exchange.
	verifier := "test_verifier_0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authURL := srv.URL() + "/oauth/authorize?client_id=" + DefaultTestClientID +
		"&redirect_uri=" + url.QueryEscape(redirectURI) +
		"&response_type=code&scope=profile&code_challenge=" + challenge +
		"&code_challenge_method=s256&state=safeState123"
	resp, err = noRedirectClient.Get(authURL)
	if err != nil {
		t.Fatalf("GET authorize lowercase s256: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	lowerCode := loc.Query().Get("code")
	if len(lowerCode) != 44 || !strings.HasSuffix(lowerCode, "=") {
		t.Fatalf("code = %q (len=%d), want 44 chars ending with '='", lowerCode, len(lowerCode))
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {lowerCode},
		"redirect_uri":  {redirectURI},
		"client_id":     {DefaultTestClientID},
		"client_secret": {DefaultTestClientSecret},
		"code_verifier": {verifier},
	}
	resp, err = noRedirectClient.PostForm(srv.URL()+"/oauth/token", form)
	if err != nil {
		t.Fatalf("POST token lowercase s256: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "code_verifier 验证失败") {
		t.Fatalf("expected lowercase s256 to fail PKCE verification, got %d %s", resp.StatusCode, string(body))
	}

	// 5. Reject JSON Content-Type, Authorization: Basic, and unencoded '=' in form body.
	jsonReq, _ := http.NewRequest(http.MethodPost, srv.URL()+"/oauth/token", strings.NewReader(`{"grant_type":"authorization_code"}`))
	jsonReq.Header.Set("Content-Type", "application/json")
	resp, err = noRedirectClient.Do(jsonReq)
	if err != nil {
		t.Fatalf("POST token json: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("JSON Content-Type status = %d, want 400", resp.StatusCode)
	}

	basicReq, _ := http.NewRequest(http.MethodPost, srv.URL()+"/oauth/token", strings.NewReader(form.Encode()))
	basicReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	basicReq.SetBasicAuth(DefaultTestClientID, DefaultTestClientSecret)
	resp, err = noRedirectClient.Do(basicReq)
	if err != nil {
		t.Fatalf("POST token basic auth: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Basic auth status = %d, want 401", resp.StatusCode)
	}

	unencodedReq, _ := http.NewRequest(http.MethodPost, srv.URL()+"/oauth/token",
		strings.NewReader("grant_type=authorization_code&client_id="+DefaultTestClientID+"&client_secret="+DefaultTestClientSecret))
	unencodedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = noRedirectClient.Do(unencodedReq)
	if err != nil {
		t.Fatalf("POST token unencoded '=': %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unencoded '=' status = %d, want 400", resp.StatusCode)
	}

	// 6. Valid uppercase S256 flow -> 44-char tokens without id_token -> userinfo -> revoke -> userinfo 401.
	validAuthURL := strings.Replace(authURL, "code_challenge_method=s256", "code_challenge_method=S256", 1)
	resp, err = noRedirectClient.Get(validAuthURL)
	if err != nil {
		t.Fatalf("GET authorize S256: %v", err)
	}
	_ = resp.Body.Close()
	loc, _ = url.Parse(resp.Header.Get("Location"))
	validCode := loc.Query().Get("code")

	form.Set("code", validCode)
	resp, err = noRedirectClient.PostForm(srv.URL()+"/oauth/token", form)
	if err != nil {
		t.Fatalf("POST token valid: %v", err)
	}
	tokenBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid token status = %d %s", resp.StatusCode, string(tokenBytes))
	}
	var tokenMap map[string]any
	if err := json.Unmarshal(tokenBytes, &tokenMap); err != nil {
		t.Fatalf("unmarshal token json: %v", err)
	}
	if _, hasIDToken := tokenMap["id_token"]; hasIDToken {
		t.Fatal("token response must not include id_token")
	}
	at, _ := tokenMap["access_token"].(string)
	rt, _ := tokenMap["refresh_token"].(string)
	if len(at) != 44 || !strings.HasSuffix(at, "=") || len(rt) != 44 || !strings.HasSuffix(rt, "=") {
		t.Fatalf("unexpected token format: at=%q rt=%q", at, rt)
	}

	// Lowercase "bearer " prefix must be rejected (case-sensitive Bearer).
	lowerBearerReq, _ := http.NewRequest(http.MethodGet, srv.URL()+"/oauth/userinfo", nil)
	lowerBearerReq.Header.Set("Authorization", "bearer "+at)
	resp, err = noRedirectClient.Do(lowerBearerReq)
	if err != nil {
		t.Fatalf("GET userinfo lowercase bearer: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("lowercase bearer status = %d, want 401", resp.StatusCode)
	}

	// Revoke access_token and verify subsequent userinfo returns 401.
	revokeForm := url.Values{
		"client_id":     {DefaultTestClientID},
		"client_secret": {DefaultTestClientSecret},
		"token":         {at},
	}
	resp, err = noRedirectClient.PostForm(srv.URL()+"/oauth/revoke", revokeForm)
	if err != nil {
		t.Fatalf("POST revoke: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke status = %d, want 200", resp.StatusCode)
	}

	validBearerReq, _ := http.NewRequest(http.MethodGet, srv.URL()+"/oauth/userinfo", nil)
	validBearerReq.Header.Set("Authorization", "Bearer "+at)
	resp, err = noRedirectClient.Do(validBearerReq)
	if err != nil {
		t.Fatalf("GET userinfo after revoke: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token userinfo status = %d, want 401", resp.StatusCode)
	}
}

func TestFakeOAuthManualModePicker(t *testing.T) {
	const redirectURI = "http://localhost:8080/auth/callback"
	srv := NewServer(Config{
		RedirectURIs: []string{redirectURI},
		ManualMode:   true,
	})
	defer srv.Close()

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	u := srv.URL() + "/oauth/authorize?client_id=" + DefaultTestClientID +
		"&redirect_uri=" + url.QueryEscape(redirectURI) +
		"&response_type=code&scope=profile&code_challenge=abc&code_challenge_method=S256&state=st1"
	resp, err := noRedirect.Get(u)
	if err != nil {
		t.Fatalf("GET manual picker: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "_fake_choice=admin_uuid") {
		t.Fatalf("manual picker = %d %s", resp.StatusCode, string(body))
	}

	resp, err = noRedirect.Get(u + "&_fake_choice=deny")
	if err != nil {
		t.Fatalf("GET manual deny choice: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Location"), "error=access_denied&state=st1") {
		t.Fatalf("manual deny redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
