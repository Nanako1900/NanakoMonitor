package auth

import (
	"html/template"
	"net/http"
)

type authResultPageData struct {
	PageTitle string
	Heading   string
	Message   string
	LinkText  string
	LinkHref  string
}

// authResultPageTmpl implements the server-rendered HTML result pages specified in
// docs/ui-spec.md §1 & §10 and docs/contracts/openapi.yaml (/admin, /auth/login, /auth/callback).
var authResultPageTmpl = template.Must(template.New("auth_result").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.PageTitle}} - NanakoMonitor</title>
  <style>
    :root {
      --color-bg: #f6f7f9;
      --color-surface: #ffffff;
      --color-border: #e3e6ea;
      --color-text: #1f2328;
      --color-text-muted: #656d76;
      --color-primary: #2563eb;
      --space-4: 16px;
      --space-6: 24px;
      --radius: 8px;
      --text-md: 16px;
      --text-lg: 20px;
      --font-sans: system-ui, "PingFang SC", "Microsoft YaHei", sans-serif;
      --card-min: 300px;
      --hit-min: 44px;
    }
    *, *::before, *::after {
      box-sizing: border-box;
    }
    html, body {
      margin: 0;
      padding: 0;
      min-height: 100vh;
      background: var(--color-bg);
      color: var(--color-text);
      font-family: var(--font-sans);
    }
    main {
      min-height: 100vh;
      display: flex;
      align-items: center;
      justify-content: center;
      padding: var(--space-4);
    }
    .card {
      width: 100%;
      max-width: calc(var(--card-min) * 1.5);
      background: var(--color-surface);
      border: 1px solid var(--color-border);
      border-radius: var(--radius);
      padding: var(--space-6);
    }
    h1 {
      margin: 0 0 12px;
      font-size: var(--text-lg);
      line-height: 1.4;
      color: var(--color-text);
      overflow-wrap: break-word;
    }
    p {
      margin: 0 0 var(--space-6);
      font-size: var(--text-md);
      line-height: 1.6;
      color: var(--color-text-muted);
      overflow-wrap: break-word;
    }
    .btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-height: var(--hit-min);
      padding: 0 var(--space-4);
      background: var(--color-primary);
      color: #ffffff;
      font-size: var(--text-md);
      font-weight: 500;
      text-decoration: none;
      border-radius: var(--radius);
    }
    .btn:focus-visible {
      outline: 2px solid var(--color-primary);
      outline-offset: 2px;
    }
  </style>
</head>
<body>
  <main>
    <section class="card" role="region" aria-labelledby="result-heading">
      <h1 id="result-heading">{{.Heading}}</h1>
      <p>{{.Message}}</p>
      <a class="btn" href="{{.LinkHref}}">{{.LinkText}}</a>
    </section>
  </main>
</body>
</html>
`))

func renderAuthResultPage(w http.ResponseWriter, r *http.Request, status int, data authResultPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if r != nil && r.Method == http.MethodHead {
		return
	}
	_ = authResultPageTmpl.Execute(w, data)
}
