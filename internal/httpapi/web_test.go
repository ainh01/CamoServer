package httpapi_test

import (
	"net/http"
	"net/http/httptest"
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
		"state=available",
		"state=persistent",
		"state=harvested",
		"0 = tắt",
		"Tạm dừng queue Phase 3 sẽ chặn toàn bộ tự động",
		"gồm đã tải",
		"Trong kho:",
		"không tự retry job lỗi",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing threshold/pause definition %q", want)
		}
	}
	masterboard := read("/masterboard.js")
	if !strings.Contains(masterboard, "roblox.phase2_bin") || strings.Contains(masterboard, "roblox.archived") {
		t.Error("masterboard.js must count archived Phase 2 accounts with roblox.phase2_bin")
	}
	for name, body := range map[string]string{"masterboard.js": masterboard, "phase3.js": read("/phase3.js")} {
		if !strings.Contains(body, "downloaded accounts left the pending bin") {
			t.Errorf("%s download wording must say downloaded accounts left the pending bin", name)
		}
	}
}
