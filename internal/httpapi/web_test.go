package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"camoucat.local/server/internal/httpapi"
)

func uiLoginCookie(t *testing.T, handler http.Handler) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=nhat&password=1234"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("login: %d %q", w.Code, w.Header().Get("Location"))
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == "camoucat_ui_session" {
			if !cookie.HttpOnly || cookie.Path != "/" || cookie.MaxAge != 24*60*60 {
				t.Fatalf("session cookie = %#v", cookie)
			}
			return cookie
		}
	}
	t.Fatal("login did not set a session cookie")
	return nil
}

func TestWebUILoginGate(t *testing.T) {
	handler := httpapi.New(nil, nil, nil)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Sign in to open the control panel") || strings.Contains(w.Body.String(), "<title>Camoucat Control</title>") {
		t.Fatalf("unauthenticated / should show login, got %d", w.Code)
	}
	for _, path := range []string{"/app.js", "/masterboard.js", "/phase3.js", "/app.css"} {
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "login-card") {
			t.Fatalf("unauthenticated %s should show login, got %d", path, w.Code)
		}
	}

	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login.css", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ".login-card") {
		t.Fatalf("login.css should be public for the login page, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=nhat&password=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?error=1" || len(w.Result().Cookies()) != 0 {
		t.Fatalf("bad login: %d %q cookies=%d", w.Code, w.Header().Get("Location"), len(w.Result().Cookies()))
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthz must stay public: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/missing", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not_found") {
		t.Fatalf("API routes must stay outside the UI gate: %d %s", w.Code, w.Body.String())
	}

	cookie := uiLoginCookie(t, handler)
	for _, asset := range []struct {
		path string
		want string
	}{
		{"/", "<title>Camoucat Control</title>"},
		{"/app.js", "/api/v1/jobs"},
		{"/app.css", ".topbar"},
		{"/phase3.js", "/api/v3"},
		{"/phase3.css", ".p3-stats"},
	} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, asset.path, nil)
		req.AddCookie(cookie)
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("authenticated %s returned %d", asset.path, w.Code)
		}
		if !strings.Contains(w.Body.String(), asset.want) {
			t.Errorf("%s does not contain %q", asset.path, asset.want)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s is missing the no-store cache header", asset.path)
		}
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/logout", nil)
	req.AddCookie(cookie)
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("logout: %d %q", w.Code, w.Header().Get("Location"))
	}
	cleared := false
	for _, c := range w.Result().Cookies() {
		if c.Name == "camoucat_ui_session" && c.Value == "" && c.MaxAge <= 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout should clear the session cookie")
	}
}

func TestWebUIServed(t *testing.T) {
	handler := httpapi.New(nil, nil, nil)
	cookie := uiLoginCookie(t, handler)
	for _, asset := range []struct {
		path string
		want string
	}{
		{"/", "<title>Camoucat Control</title>"},
		{"/app.js", "/api/v1/jobs"},
		{"/app.css", ".topbar"},
		{"/phase3.js", "/api/v3"},
		{"/phase3.css", ".p3-stats"},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, asset.path, nil)
		req.AddCookie(cookie)
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", asset.path, w.Code)
		}
		if !strings.Contains(w.Body.String(), asset.want) {
			t.Errorf("%s does not contain %q", asset.path, asset.want)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s is missing the no-store cache header", asset.path)
		}
	}

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/missing", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not_found") {
		t.Fatalf("unknown API path returned %d: %s", w.Code, w.Body.String())
	}
}

func TestWebUIMasterboardDefinitions(t *testing.T) {
	handler := httpapi.New(nil, nil, nil)
	cookie := uiLoginCookie(t, handler)
	read := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		return w.Body.String()
	}
	html := read("/")
	for _, want := range []string{
		"Google mail",
		"Acc Phase 2",
		"Acc phase 3",
		"state=harvested và chưa lưu trữ",
		"Tự mua ở ngưỡng:",
		"Tự reg ở ngưỡng:",
		"Tự reg ở ngưỡng:",
		"Chế độ tối ưu chi phí:",
		"id=\"mb-cost-optimized\"",
		"state=available",
		"state=persistent",
		"Download lưu trữ acc harvested",
		"0 = tắt",
		"Tạm dừng queue Phase 3 sẽ chặn toàn bộ tự động",
		"<h2>Google mail</h2>",
		"<h2>Acc Phase 2</h2>",
		"<h2 title=\"Số tài khoản Roblox state=harvested",
		"job lỗi sau 200 lần không tự retry nữa",
		"không còn tính vào mục tiêu Phase 3",
		"id=\"mb-proxy-backup\"",
		"id=\"mb-proxy-load\"",
		"id=\"mb-proxy-split\"",
		"id=\"mb-proxy-slot-dialog\"",
		"id=\"mb-proxy-split-dialog\"",
		"id=\"confirm-dialog\"",
		"id=\"cancel-all-jobs\"",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing threshold/pause definition %q", want)
		}
	}
	for _, forbidden := range []string{"Lưu trữ:", "gồm đã tải", "Mục tiêu Phase 3 tổng", "Trong kho:", "Tự copy ở ngưỡng", "mb-stat-unit"} {
		if strings.Contains(html, forbidden) {
			t.Errorf("index.html still contains stale archive/target wording %q", forbidden)
		}
	}
	dialogAt, mainEnd := strings.Index(html, `id="mb-runner-dialog"`), strings.Index(html, "</main>")
	if dialogAt < 0 || mainEnd < 0 || dialogAt < mainEnd {
		t.Error("runner editor dialog must live outside the hidden page sections so Phase 3 can open it")
	}
	if slotDialogAt := strings.Index(html, `id="mb-proxy-slot-dialog"`); slotDialogAt < 0 || mainEnd < 0 || slotDialogAt < mainEnd {
		t.Error("proxy backup slot dialog must live outside the hidden page sections")
	}
	masterboard := read("/masterboard.js")
	for _, want := range []string{"money: 10000, google: 5000, bins: 2000", "refreshMoney", "refreshGoogle", "refreshRobloxBins", "/api/v3/runner-proxy-slots", "/api/v3/runner-proxies/split", "[1, 2, 3, 4, 5]"} {
		if !strings.Contains(masterboard, want) {
			t.Errorf("masterboard.js is missing live counter refresh logic %q", want)
		}
	}
	if !strings.Contains(masterboard, "roblox.persistent") || !strings.Contains(masterboard, "roblox.harvested ||") || strings.Contains(masterboard, "roblox.harvested_total") || strings.Contains(masterboard, "roblox.phase2_bin") {
		t.Error("masterboard.js must show live non-archived persistent as Acc Phase 2 and live non-archived harvested as Acc phase 3")
	}
	phase3Store, err := os.ReadFile("../phase3/store.go")
	if err != nil {
		t.Fatal(err)
	}
	ensureBody := string(phase3Store)
	if start := strings.Index(ensureBody, "func (s *Store) EnsureHarvestedTarget"); start >= 0 {
		ensureBody = ensureBody[start:]
		if end := strings.Index(ensureBody[len("func (s *Store) EnsureHarvestedTarget"):], "\nfunc "); end >= 0 {
			ensureBody = ensureBody[:len("func (s *Store) EnsureHarvestedTarget")+end]
		}
	}
	if !strings.Contains(ensureBody, "count(*) FROM roblox_accounts WHERE state='harvested' AND deleted_at IS NULL") || strings.Contains(ensureBody, "pendingDownloadPredicate") {
		t.Error("EnsureHarvestedTarget must count live non-archived harvested accounts, not pending downloads")
	}
	for name, body := range map[string]string{"masterboard.js": masterboard, "phase3.js": read("/phase3.js")} {
		if !strings.Contains(body, "downloaded accounts left the harvested bin") || !strings.Contains(body, "no longer count toward the Phase 3 target") {
			t.Errorf("%s download wording must explain that downloaded accounts leave the pending target", name)
		}
	}
	if !strings.Contains(read("/app.js"), "sortPhase3Runners") {
		t.Error("app.js is missing the shared Phase 3 runner sort helper")
	}
	if !strings.Contains(read("/app.js"), "/api/v1/jobs/cancel-all") {
		t.Error("app.js is missing the cancel all jobs action")
	}
}
