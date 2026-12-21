package httpapi

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSingleJSONDocument(t *testing.T) {
	for _, suffix := range []string{"{}", "null", "garbage", " \n"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader("{}"+suffix))
		valid := strings.TrimSpace(suffix) == ""
		if decode(w, r, &struct{}{}) != valid || (!valid && w.Code != 400) {
			t.Errorf("unexpected response for suffix %q: %d", suffix, w.Code)
		}
	}
}

func TestInternalErrorIsPrivate(t *testing.T) {
	w := httptest.NewRecorder()
	storeError(w, errors.New("private database detail"))
	if w.Code != 500 || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), "internal_error") {
		t.Fatal("unexpected internal error response")
	}
}
