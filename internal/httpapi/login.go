package httpapi

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"
)

const (
	uiUsername     = "nhat"
	uiPassword     = "1234"
	uiSessionCookie = "camoucat_ui_session"
	uiSessionMaxAge = 24 * time.Hour
)

const loginPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Camoucat Control — Login</title>
<link rel="stylesheet" href="/login.css">
</head>
<body>
<main class="login-wrap">
<form class="login-card" method="post" action="/login" autocomplete="off">
<h1>Camoucat Control</h1>
<p class="hint">Sign in to open the control panel.</p>
<label>Username
<input name="username" type="text" required autofocus autocomplete="username">
</label>
<label>Password
<input name="password" type="password" required autocomplete="current-password">
</label>
<p class="login-error" id="login-error" role="alert" hidden>Invalid username or password.</p>
<button class="login-btn" type="submit">Login</button>
</form>
</main>
<script>
const params = new URLSearchParams(location.search);
if (params.get("error") === "1") {
  document.getElementById("login-error").hidden = false;
}
</script>
</body>
</html>
`

const loginCSS = `body { background:#0c0e0c; color:#ece6d6; font:14px/1.5 "Cascadia Mono",Consolas,monospace; margin:0; min-height:100vh; display:flex; align-items:center; justify-content:center; }
.login-wrap { width:min(360px, calc(100vw - 32px)); }
.login-card { background:#121512; border:1px solid #343a32; padding:28px; display:grid; gap:16px; }
.login-card h1 { margin:0; font-size:20px; font-family:Georgia,serif; }
.login-card label { display:grid; gap:6px; color:#a6a08f; }
.login-card input { background:#0c0e0c; border:1px solid #343a32; color:#ece6d6; padding:10px 12px; font:inherit; }
.login-card input:focus { outline:2px solid #e3b341; outline-offset:1px; }
.login-btn { background:#e3b341; color:#0c0e0c; border:0; padding:12px; font:inherit; font-weight:700; cursor:pointer; }
.login-btn:hover { background:#f0c45c; }
.login-error { color:#ff8575; margin:0; }
.hint { color:#a6a08f; margin:0; }
`

func uiSessionValue() string {
	return "camoucat-ui-" + uiUsername + "-" + uiPassword
}

func uiAuthenticated(r *http.Request) bool {
	cookie, err := r.Cookie(uiSessionCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(uiSessionValue())) == 1
}

func uiCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     uiSessionCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

func loginHandler(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/login?error=1", http.StatusSeeOther)
		return
	}
	usernameOK := subtle.ConstantTimeCompare([]byte(r.FormValue("username")), []byte(uiUsername)) == 1
	passwordOK := subtle.ConstantTimeCompare([]byte(r.FormValue("password")), []byte(uiPassword)) == 1
	if !usernameOK || !passwordOK {
		http.Redirect(w, r, "/login?error=1", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, uiCookie(uiSessionValue(), int(uiSessionMaxAge/time.Second)))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, uiCookie("", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func loginPageHandler(w http.ResponseWriter, r *http.Request) {
	if uiAuthenticated(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(loginPage))
}

func loginCSSHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write([]byte(loginCSS))
}

func uiWebUI() http.Handler {
	inner := webUI()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not_found", "no such API route")
			return
		}
		if !uiAuthenticated(r) {
			if r.URL.Path == "/login.css" {
				loginCSSHandler(w, r)
				return
			}
			loginPageHandler(w, r)
			return
		}
		inner.ServeHTTP(w, r)
	})
}
