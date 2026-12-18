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
  <meta name="color-scheme" content="light dark">
  <link rel="icon" href="data:,">
  <title>{{.PageTitle}} - NanakoMonitor</title>
  <style>
    :root {
      --color-bg: #f3f5f8;
      --color-surface: #ffffff;
      --color-border: #dfe4eb;
      --color-text: #16202c;
      --color-text-muted: #566273;
      --color-primary: #2457d6;
      --color-primary-hover: #1c46b0;
      --color-on-primary: #ffffff;
      --shadow-card: 0 1px 2px rgba(22, 32, 44, 0.05);
      --space-1: 4px;
      --space-3: 12px;
      --space-4: 16px;
      --space-6: 24px;
      --radius: 8px;
      --radius-lg: 12px;
      --text-sm: 14px;
      --text-md: 16px;
      --text-lg: 20px;
      --font-sans: system-ui, "PingFang SC", "Microsoft YaHei", sans-serif;
      --card-min: 300px;
      --hit-min: 44px;
      --transition: 0.15s ease-out;
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --color-bg: #0c1219;
        --color-surface: #151d28;
        --color-border: #2a3647;
        --color-text: #e7ecf3;
        --color-text-muted: #9dabbd;
        --color-primary: #7aa7ff;
        --color-primary-hover: #9cbeff;
        --color-on-primary: #0c1219;
        --shadow-card: none;
      }
    }
    @media (min-width: 768px) and (pointer: fine) {
      :root {
        --hit-min: 36px;
      }
    }
    *, *::before, *::after {
      box-sizing: border-box;
    }
    html {
      color-scheme: light dark;
      -webkit-text-size-adjust: 100%;
    }
    body {
      margin: 0;
      min-height: 100vh;
      background: var(--color-bg);
      color: var(--color-text);
      font-family: var(--font-sans);
      font-size: var(--text-sm);
      line-height: 1.5;
    }
    a {
      color: var(--color-primary);
      text-decoration: none;
      -webkit-tap-highlight-color: transparent;
    }
    :focus-visible {
      outline: 2px solid var(--color-primary);
      outline-offset: 2px;
    }
    main {
      display: flex;
      align-items: center;
      justify-content: center;
      min-height: 100vh;
      padding: var(--space-4);
    }
    .card {
      width: 100%;
      max-width: calc(var(--card-min) * 1.5);
      padding: var(--space-6);
      border: 1px solid var(--color-border);
      border-radius: var(--radius-lg);
      background: var(--color-surface);
      box-shadow: var(--shadow-card);
    }
    h1 {
      margin: 0 0 var(--space-3);
      font-size: var(--text-lg);
      line-height: 1.4;
      color: var(--color-text);
      overflow-wrap: anywhere;
    }
    p {
      margin: 0 0 var(--space-6);
      font-size: var(--text-md);
      line-height: 1.5;
      color: var(--color-text-muted);
      overflow-wrap: anywhere;
    }
    .btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: var(--space-1);
      min-width: calc(var(--hit-min) * 2);
      max-width: 100%;
      min-height: var(--hit-min);
      padding: 0 var(--space-4);
      border: 1px solid var(--color-primary);
      border-radius: var(--radius);
      background: var(--color-primary);
      color: var(--color-on-primary);
      font: inherit;
      font-weight: 500;
      text-align: center;
      cursor: pointer;
      transition:
        background var(--transition),
        border-color var(--transition);
    }
    .btn:active {
      transform: translateY(1px);
    }
    @media (hover: hover) {
      a:hover {
        text-decoration: underline;
      }
      .btn:hover {
        border-color: var(--color-primary-hover);
        background: var(--color-primary-hover);
        text-decoration: none;
      }
    }
    @media (prefers-reduced-motion: reduce) {
      *, *::before, *::after {
        animation: none !important;
        transition: none !important;
      }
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
