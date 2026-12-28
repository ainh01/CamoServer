package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"camoucat.local/server/internal/httpapi"
)

func TestWebUIServed(t *testing.T) {
	handler := httpapi.New(nil, nil, nil)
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
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, asset.path, nil))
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
	read := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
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
		"state=available",
		"state=persistent",
		"Download lưu trữ acc harvested",
		"0 = tắt",
		"Tạm dừng queue Phase 3 sẽ chặn toàn bộ tự động",
		"<h2>Google mail</h2>",
		"<h2>Acc Phase 2</h2>",
		"<h2 title=\"Số tài khoản Phase 3",
		"không tự retry job lỗi",
		"không còn tính vào mục tiêu Phase 3",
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
	if dialogAt, mainEnd := strings.Index(html, `id="mb-runner-dialog"`), strings.Index(html, "</main>"); dialogAt < 0 || mainEnd < 0 || dialogAt < mainEnd {
		t.Error("runner editor dialog must live outside the hidden page sections so Phase 3 can open it")
	}
	masterboard := read("/masterboard.js")
	for _, want := range []string{"money: 10000, google: 5000, bins: 2000", "refreshMoney", "refreshGoogle", "refreshRobloxBins"} {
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
	if !strings.Contains(string(phase3Store), "SELECT count(*) FROM roblox_accounts WHERE state='harvested' AND deleted_at IS NULL") || strings.Contains(string(phase3Store), "WHERE `+pendingDownloadPredicate") {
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
}
