package auth

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
)

var (
	styleTagRe     = regexp.MustCompile(`(?s)<style>(.*?)</style>`)
	cssVarDeclRe   = regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*([^;]+);`)
	colorLiteralRe = regexp.MustCompile(`(?i)(#[0-9a-f]{3,8}\b|\brgba?\s*\(|\bhsla?\s*\()`)
)

func extractThemeTokens(t *testing.T, css string) (light map[string]string, dark map[string]string) {
	t.Helper()

	rootBlock := extractFirstBlock(t, css, ":root")
	light = parseCSSVars(rootBlock)
	if len(light) == 0 {
		t.Fatal("expected non-empty light :root CSS variables")
	}

	darkMediaIdx := strings.Index(css, "@media (prefers-color-scheme: dark)")
	if darkMediaIdx < 0 {
		t.Fatal("missing @media (prefers-color-scheme: dark) block")
	}
	darkMediaBlock := extractBraceContent(t, css[darkMediaIdx:])
	darkRootBlock := extractFirstBlock(t, darkMediaBlock, ":root")
	dark = parseCSSVars(darkRootBlock)
	if len(dark) == 0 {
		t.Fatal("expected non-empty dark :root CSS variables")
	}
	return light, dark
}

func extractFirstBlock(t *testing.T, css, selector string) string {
	t.Helper()
	idx := strings.Index(css, selector)
	if idx < 0 {
		t.Fatalf("selector %q not found in CSS", selector)
	}
	return extractBraceContent(t, css[idx:])
}

func extractBraceContent(t *testing.T, s string) string {
	t.Helper()
	openIdx := strings.IndexByte(s, '{')
	if openIdx < 0 {
		t.Fatalf("opening '{' not found in %q", s)
	}
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[openIdx+1 : i]
			}
		}
	}
	t.Fatalf("unbalanced braces in %q", s)
	return ""
}

func parseCSSVars(block string) map[string]string {
	vars := make(map[string]string)
	for _, m := range cssVarDeclRe.FindAllStringSubmatch(block, -1) {
		vars[m[1]] = normalizeCSSValue(m[2])
	}
	return vars
}

func normalizeCSSValue(v string) string {
	v = strings.TrimSpace(v)
	v = strings.ReplaceAll(v, "'", `"`)
	return strings.Join(strings.Fields(v), " ")
}

func stripRootVarBlocks(t *testing.T, css string) string {
	t.Helper()
	// Remove every `:root { ... }` block so we can verify component selectors contain no literal colors.
	out := css
	for {
		idx := strings.Index(out, ":root")
		if idx < 0 {
			return out
		}
		openOffset := strings.IndexByte(out[idx:], '{')
		if openOffset < 0 {
			t.Fatalf("malformed :root in CSS")
		}
		start := idx + openOffset
		depth := 0
		end := -1
		for i := start; i < len(out); i++ {
			switch out[i] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = i
					break
				}
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			t.Fatalf("unclosed :root block in CSS")
		}
		out = out[:idx] + out[end+1:]
	}
}

func parseHexColor(t *testing.T, hexStr string) (r, g, b float64) {
	t.Helper()
	s := strings.TrimPrefix(strings.TrimSpace(hexStr), "#")
	if len(s) != 6 {
		t.Fatalf("expected 6-digit hex color, got %q", hexStr)
	}
	rv, err1 := strconv.ParseUint(s[0:2], 16, 8)
	gv, err2 := strconv.ParseUint(s[2:4], 16, 8)
	bv, err3 := strconv.ParseUint(s[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatalf("invalid hex color %q", hexStr)
	}
	return float64(rv), float64(gv), float64(bv)
}

func relativeLuminance(r, g, b float64) float64 {
	chanLum := func(c float64) float64 {
		s := c / 255.0
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*chanLum(r) + 0.7152*chanLum(g) + 0.0722*chanLum(b)
}

func wcagContrastRatio(t *testing.T, fgHex, bgHex string) float64 {
	t.Helper()
	fr, fg, fb := parseHexColor(t, fgHex)
	br, bg, bb := parseHexColor(t, bgHex)
	l1 := relativeLuminance(fr, fg, fb)
	l2 := relativeLuminance(br, bg, bb)
	lighter := math.Max(l1, l2)
	darker := math.Min(l1, l2)
	return (lighter + 0.05) / (darker + 0.05)
}

func TestAuthResultPagesThemeTokensContrastAndSecurityHeaders(t *testing.T) {
	webStylesBytes, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "styles.css"))
	if err != nil {
		t.Fatalf("read web/src/styles.css: %v", err)
	}
	webLight, webDark := extractThemeTokens(t, string(webStylesBytes))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
	renderAuthResultPage(rec, req, http.StatusBadRequest, authResultPageData{
		PageTitle: "登录失败",
		Heading:   "登录失败",
		Message:   "登录状态校验失败或授权码已失效,请重试。",
		LinkText:  "重新登录",
		LinkHref:  "/auth/login",
	})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	wantHeaders := map[string]string{
		"Content-Type":           "text/html; charset=utf-8",
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	}
	for k, want := range wantHeaders {
		if got := rec.Header().Get(k); got != want {
			t.Fatalf("header %s = %q, want %q", k, got, want)
		}
	}

	html := rec.Body.String()
	for _, mustContain := range []string{
		`<html lang="zh-CN">`,
		`<meta name="viewport" content="width=device-width, initial-scale=1">`,
		`<meta name="color-scheme" content="light dark">`,
		`color-scheme: light dark;`,
		`@media (prefers-color-scheme: dark)`,
		`@media (hover: hover)`,
		`@media (prefers-reduced-motion: reduce)`,
		`@media (min-width: 768px) and (pointer: fine)`,
	} {
		if !strings.Contains(html, mustContain) {
			t.Fatalf("rendered HTML missing %q", mustContain)
		}
	}

	// Ensure zero external resources (fonts, stylesheets, scripts, images).
	for _, forbidden := range []string{"http://", "https://", "@import", "@font-face", "url("} {
		if strings.Contains(strings.ToLower(html), forbidden) {
			t.Fatalf("rendered HTML must not reference external resources (%q)", forbidden)
		}
	}

	styleMatch := styleTagRe.FindStringSubmatch(html)
	if len(styleMatch) != 2 {
		t.Fatal("expected single inline <style> block in auth result page")
	}
	pageCSS := styleMatch[1]
	pageLight, pageDark := extractThemeTokens(t, pageCSS)

	// Every token declared in pages.go must match web/src/styles.css (docs/ui-spec.md §1.1 & §1.3).
	for name, gotVal := range pageLight {
		wantVal, ok := webLight[name]
		if !ok {
			t.Fatalf("light token %s declared in pages.go does not exist in web/src/styles.css", name)
		}
		if gotVal != wantVal {
			t.Fatalf("light token %s = %q, want %q (from web/src/styles.css)", name, gotVal, wantVal)
		}
	}
	for name, gotVal := range pageDark {
		wantVal, ok := webDark[name]
		if !ok {
			t.Fatalf("dark token %s declared in pages.go does not exist in web/src/styles.css", name)
		}
		if gotVal != wantVal {
			t.Fatalf("dark token %s = %q, want %q (from web/src/styles.css)", name, gotVal, wantVal)
		}
	}

	// No hardcoded color literals outside :root declarations.
	nonRootCSS := stripRootVarBlocks(t, pageCSS)
	if loc := colorLiteralRe.FindString(nonRootCSS); loc != "" {
		t.Fatalf("found hardcoded color literal %q outside :root blocks:\n%s", loc, nonRootCSS)
	}

	// Verify WCAG 2.1 contrast >= 4.5:1 across all text/background pairs in both light and dark themes.
	contrastPairs := []struct {
		name string
		fg   string
		bg   string
	}{
		{"heading text / card surface", "--color-text", "--color-surface"},
		{"body text / page bg", "--color-text", "--color-bg"},
		{"muted message / card surface", "--color-text-muted", "--color-surface"},
		{"muted message / page bg", "--color-text-muted", "--color-bg"},
		{"button text / primary button", "--color-on-primary", "--color-primary"},
		{"button text / primary button hover", "--color-on-primary", "--color-primary-hover"},
		{"link / card surface", "--color-primary", "--color-surface"},
		{"link / page bg", "--color-primary", "--color-bg"},
	}

	for _, theme := range []struct {
		label  string
		tokens map[string]string
	}{
		{"light", pageLight},
		{"dark", pageDark},
	} {
		for _, pair := range contrastPairs {
			fg := theme.tokens[pair.fg]
			bg := theme.tokens[pair.bg]
			if fg == "" || bg == "" {
				t.Fatalf("%s theme missing token for %s (%s=%q, %s=%q)", theme.label, pair.name, pair.fg, fg, pair.bg, bg)
			}
			ratio := wcagContrastRatio(t, fg, bg)
			if ratio < 4.5 {
				t.Fatalf("%s theme contrast for %s (%s on %s) = %.2f:1, want >= 4.5:1", theme.label, pair.name, fg, bg, ratio)
			}
		}
	}
}

func TestAuthResultPagesAllThreeRoutesHEADAndEscaping(t *testing.T) {
	store, err := db.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	// Upstream fake OAuth server returning a non-whitelisted user so HandleCallback renders the 403 "无权限" page.
	oauthMux := http.NewServeMux()
	oauthMux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "temp_access_token",
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	})
	oauthMux.HandleFunc("GET /oauth/userinfo", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":  "non-admin-sub",
			"name": "Guest",
		})
	})
	oauthMux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	oauthSrv := httptest.NewServer(oauthMux)
	defer oauthSrv.Close()

	svcEnabled, err := NewService(Config{
		PublicURL:    "https://monitor.example.com",
		OAuthBaseURL: oauthSrv.URL,
		ClientID:     "client_id_123",
		ClientSecret: "client_secret_123",
		AdminSubs:    []string{"admin-sub-1"},
	}, store, nil)
	if err != nil {
		t.Fatalf("NewService enabled: %v", err)
	}

	svcDisabled, err := NewService(Config{
		PublicURL:    "https://monitor.example.com",
		OAuthBaseURL: oauthSrv.URL,
		AdminSubs:    nil,
	}, store, nil)
	if err != nil {
		t.Fatalf("NewService disabled: %v", err)
	}

	// 1. 登录失败 (400 on /auth/callback with invalid state).
	rec1 := httptest.NewRecorder()
	svcEnabled.HandleCallback(rec1, httptest.NewRequest(http.MethodGet, "/auth/callback?code=bad&state=bad", nil))
	if rec1.Code != http.StatusBadRequest || !strings.Contains(rec1.Body.String(), "登录失败") || !strings.Contains(rec1.Body.String(), "@media (prefers-color-scheme: dark)") {
		t.Fatalf("login failed page unexpected response: code=%d", rec1.Code)
	}

	// 2. 无权限 (403 on /auth/callback for non-whitelisted account).
	loginRec := httptest.NewRecorder()
	svcEnabled.HandleLogin(loginRec, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	var stateCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == OAuthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("missing nanako_oauth state cookie on HandleLogin")
	}
	locURL := loginRec.Header().Get("Location")
	stateParam := strings.Split(strings.Split(locURL, "state=")[1], "&")[0]
	cbReq := httptest.NewRequest(http.MethodGet, "/auth/callback?code=ok_code&state="+stateParam, nil)
	cbReq.AddCookie(stateCookie)
	rec2 := httptest.NewRecorder()
	svcEnabled.HandleCallback(rec2, cbReq)
	if rec2.Code != http.StatusForbidden || !strings.Contains(rec2.Body.String(), "无权限") || !strings.Contains(rec2.Body.String(), "@media (prefers-color-scheme: dark)") {
		t.Fatalf("forbidden page unexpected response: code=%d", rec2.Code)
	}

	// 3. 后台未启用 (403 on /auth/login when ADMIN_SUBS is empty).
	rec3 := httptest.NewRecorder()
	svcDisabled.HandleLogin(rec3, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if rec3.Code != http.StatusForbidden || !strings.Contains(rec3.Body.String(), "后台登录未启用") || !strings.Contains(rec3.Body.String(), "@media (prefers-color-scheme: dark)") {
		t.Fatalf("admin login disabled page unexpected response: code=%d", rec3.Code)
	}

	// 4. HEAD method returns headers and status with empty body.
	headRec := httptest.NewRecorder()
	renderAuthResultPage(headRec, httptest.NewRequest(http.MethodHead, "/auth/login", nil), http.StatusForbidden, authResultPageData{
		PageTitle: "后台登录未启用",
		Heading:   "后台登录未启用",
		Message:   "管理员白名单为空。",
		LinkText:  "返回公开首页",
		LinkHref:  "/",
	})
	if headRec.Code != http.StatusForbidden || headRec.Body.Len() != 0 || headRec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("HEAD response unexpected: code=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}

	// 5. HTML template auto-escapes untrusted text fields.
	xssRec := httptest.NewRecorder()
	renderAuthResultPage(xssRec, httptest.NewRequest(http.MethodGet, "/auth/callback", nil), http.StatusBadRequest, authResultPageData{
		PageTitle: `<script>alert(1)</script>`,
		Heading:   `<img src=x onerror=alert(1)>`,
		Message:   `<b>untrusted</b>`,
		LinkText:  `<span>retry</span>`,
		LinkHref:  "/auth/login",
	})
	if strings.Contains(xssRec.Body.String(), "<script>alert(1)</script>") || strings.Contains(xssRec.Body.String(), "<img src=x") {
		t.Fatalf("expected html/template escaping, got:\n%s", xssRec.Body.String())
	}
}
