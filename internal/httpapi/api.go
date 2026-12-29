package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"camoucat.local/server/internal/runnerhub"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
)

type API struct {
	store     *store.Store
	runners   *runnerhub.Hub
	websocket *runnerhub.Service
}

func New(s *store.Store, hub *runnerhub.Hub, ws *runnerhub.Service) http.Handler {
	a := &API{store: s, runners: hub, websocket: ws}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", a.ready)
	mux.HandleFunc("GET /login", loginPageHandler)
	mux.HandleFunc("POST /login", loginHandler)
	mux.HandleFunc("GET /login.css", loginCSSHandler)
	mux.HandleFunc("GET /logout", logoutHandler)
	mux.HandleFunc("GET /api/v1/masterboard/money", a.masterboard("money"))
	mux.HandleFunc("GET /api/v1/masterboard/settings", a.masterboardSettings)
	mux.HandleFunc("PUT /api/v1/masterboard/settings", a.updateMasterboardSettings)
	mux.Handle("GET /ws/runner", ws)
	mux.Handle("GET /api/v1/ws/runner", ws)
	mux.HandleFunc("GET /api/v1/runners", a.listRunners)
	mux.HandleFunc("POST /api/v1/runners/clear-disconnected", a.clearDisconnectedRunners)
	a.inventoryRoutes(mux)
	a.downloadRoutes(mux)
	a.jobRoutes(mux)
	a.loopRoutes(mux)
	mux.Handle("GET /", uiWebUI())
	return mux
}

func (a *API) ready(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DB.Ping(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database_unavailable", "database is unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "expected one JSON document")
		return false
	}
	return true
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "record not found")
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "the server could not complete the request")
	}
}
func pathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid UUID")
		return id, false
	}
	return id, true
}
func paging(r *http.Request) (int, int) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
func archived(r *http.Request) bool { return r.URL.Query().Get("include_archived") == "true" }

func textLines(text string, max int) ([]string, bool) {
	lines := strings.Split(text, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > max {
		return nil, false
	}
	return lines, true
}
