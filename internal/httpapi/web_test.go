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
