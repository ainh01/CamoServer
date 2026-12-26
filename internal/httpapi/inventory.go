package httpapi

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"camoucat.local/server/internal/domain"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
)

func editTag(id uuid.UUID, version time.Time) string {
	return fmt.Sprintf(`"%s-%d"`, id, version.UnixMicro())
}

func matchesEdit(w http.ResponseWriter, r *http.Request, id uuid.UUID, version time.Time) bool {
	values := r.Header.Values("If-Match")
	if len(values) == 0 {
		return true
	}
	for _, value := range values {
		for _, tag := range strings.Split(value, ",") {
			if token := strings.TrimSpace(tag); token == "*" || token == editTag(id, version) {
				return true
			}
		}
	}
	writeError(w, http.StatusPreconditionFailed, "stale_record", "record changed; reload before editing")
	return false
}

type proxyInput struct {
	Scheme   *string `json:"scheme"`
	Host     *string `json:"host"`
	Port     *int    `json:"port"`
	Username *string `json:"username"`
	Password *string `json:"password"`
	Enabled  *bool   `json:"enabled"`
}
type googleInput struct {
	Email            *string    `json:"email"`
	Password         *string    `json:"password"`
	LoginURL         *string    `json:"login_url"`
	State            *string    `json:"state"`
	AssignedRunnerID *uuid.UUID `json:"assigned_runner_id"`
}
type robloxInput struct {
	Username *string `json:"username"`
	Password *string `json:"password"`
	Cookie   *string `json:"cookie"`
	State    *string `json:"state"`
}
type importText struct {
	Text          string `json:"text"`
	DefaultScheme string `json:"default_scheme"`
	State         string `json:"state"`
}

func (a *API) inventoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/proxies", a.createProxy)
	mux.HandleFunc("GET /api/v1/proxies", a.listProxies)
	mux.HandleFunc("GET /api/v1/proxies/{id}", a.getProxy)
	mux.HandleFunc("PATCH /api/v1/proxies/{id}", a.updateProxy)
	mux.HandleFunc("DELETE /api/v1/proxies/{id}", a.deleteProxy)
	mux.HandleFunc("POST /api/v1/proxies/{id}/restore", a.restoreProxy)
	mux.HandleFunc("POST /api/v1/proxies/import", a.importProxies)
	mux.HandleFunc("POST /api/v1/proxies/empty", a.emptyProxies)
	mux.HandleFunc("GET /api/v1/proxies/bulk", a.bulkProxyText)
	mux.HandleFunc("POST /api/v1/proxies/bulk", a.bulkProxies)
	mux.HandleFunc("POST /api/v1/google-accounts", a.createGoogle)
	mux.HandleFunc("GET /api/v1/google-accounts", a.listGoogle)
	mux.HandleFunc("GET /api/v1/google-accounts/summary", a.googleSummary)
	mux.HandleFunc("GET /api/v1/google-accounts/{id}", a.getGoogle)
	mux.HandleFunc("PATCH /api/v1/google-accounts/{id}", a.updateGoogle)
	mux.HandleFunc("DELETE /api/v1/google-accounts/{id}", a.deleteGoogle)
	mux.HandleFunc("POST /api/v1/google-accounts/{id}/restore", a.restoreGoogle)
	mux.HandleFunc("POST /api/v1/google-accounts/import", a.importGoogle)
	mux.HandleFunc("POST /api/v1/google-accounts/empty", a.emptyGoogle)
	mux.HandleFunc("GET /api/v1/google-accounts/bulk", a.bulkGoogleText)
	mux.HandleFunc("POST /api/v1/google-accounts/bulk", a.bulkGoogle)
	mux.HandleFunc("POST /api/v1/roblox-accounts", a.createRoblox)
	mux.HandleFunc("GET /api/v1/roblox-accounts", a.listRoblox)
	mux.HandleFunc("GET /api/v1/roblox-accounts/summary", a.robloxSummary)
	mux.HandleFunc("GET /api/v1/roblox-accounts/{id}", a.getRoblox)
	mux.HandleFunc("PATCH /api/v1/roblox-accounts/{id}", a.updateRoblox)
	mux.HandleFunc("DELETE /api/v1/roblox-accounts/{id}", a.deleteRoblox)
	mux.HandleFunc("POST /api/v1/roblox-accounts/{id}/restore", a.restoreRoblox)
	mux.HandleFunc("POST /api/v1/roblox-accounts/import", a.importRoblox)
	mux.HandleFunc("POST /api/v1/roblox-accounts/clean-cookies", a.cleanArchivedRobloxCookies)
	mux.HandleFunc("GET /api/v1/roblox-accounts/bulk", a.bulkRobloxText)
	mux.HandleFunc("POST /api/v1/roblox-accounts/bulk", a.bulkRoblox)
	mux.HandleFunc("GET /api/v1/roblox-accounts/export", a.exportRoblox)
}

func publicGoogle(g domain.GoogleAccount) domain.GoogleAccount { g.Password = ""; return g }
func publicRoblox(a domain.RobloxAccount) domain.RobloxAccount {
	a.Password = nil
	a.Cookie = ""
	a.HarvestText = nil
	return a
}

func (a *API) createProxy(w http.ResponseWriter, r *http.Request) {
	var in proxyInput
	if !decode(w, r, &in) {
		return
	}
	p := domain.Proxy{Scheme: "http", Enabled: true}
	applyProxy(&p, in)
	valid, err := domain.ValidateProxy(p)
	if err != nil {
		writeError(w, 400, "invalid_proxy", err.Error())
		return
	}
	created, err := a.store.CreateProxy(r.Context(), valid)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 201, created)
}
func (a *API) listProxies(w http.ResponseWriter, r *http.Request) {
	limit, offset := paging(r)
	items, err := a.store.ListProxies(r.Context(), archived(r), limit, offset)
	if err != nil {
		storeError(w, err)
		return
	}
	for i := range items {
		items[i].Password = nil
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a *API) getProxy(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := a.store.GetProxy(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", editTag(id, p.UpdatedAt))
	writeJSON(w, 200, p)
}
func (a *API) updateProxy(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := a.store.GetProxy(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	var in proxyInput
	if !matchesEdit(w, r, id, p.UpdatedAt) || !decode(w, r, &in) {
		return
	}
	applyProxy(&p, in)
	valid, err := domain.ValidateProxy(p)
	if err != nil {
		writeError(w, 400, "invalid_proxy", err.Error())
		return
	}
	valid.Enabled = p.Enabled
	updated, err := a.store.UpdateProxy(r.Context(), valid)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", editTag(id, updated.UpdatedAt))
	writeJSON(w, 200, updated)
}
func (a *API) deleteProxy(w http.ResponseWriter, r *http.Request) {
	a.archiveInventory(w, r, "proxy", false)
}
func (a *API) emptyProxies(w http.ResponseWriter, r *http.Request) {
	archived, err := a.store.EmptyProxies(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"archived": archived})
}
func (a *API) restoreProxy(w http.ResponseWriter, r *http.Request) {
	a.archiveInventory(w, r, "proxy", true)
}
func applyProxy(p *domain.Proxy, in proxyInput) {
	if in.Scheme != nil {
		p.Scheme = *in.Scheme
	}
	if in.Host != nil {
		p.Host = *in.Host
	}
	if in.Port != nil {
		p.Port = *in.Port
	}
	if in.Username != nil {
		p.Username = in.Username
	}
	if in.Password != nil {
		p.Password = in.Password
	}
	if in.Enabled != nil {
		p.Enabled = *in.Enabled
	}
}

func (a *API) importProxies(w http.ResponseWriter, r *http.Request) {
	var in importText
	if !decode(w, r, &in) {
		return
	}
	lines, ok := textLines(in.Text, 100000)
	if !ok {
		writeError(w, 413, "import_too_large", "at most 100000 proxy rows per request")
		return
	}
	items := make([]domain.Proxy, 0, len(lines))
	errs := []domain.ImportError{}
	invalid := 0
	for i, row := range lines {
		if strings.TrimSpace(row) == "" {
			continue
		}
		p, err := domain.ParseProxyLine(row, in.DefaultScheme)
		if err != nil {
			invalid++
			if len(errs) < 100 {
				errs = append(errs, domain.ImportError{Line: i + 1, Message: err.Error()})
			}
			continue
		}
		items = append(items, p)
	}
	if len(items) == 0 && invalid == 0 {
		writeError(w, 400, "empty_import", "enter at least one proxy")
		return
	}
	if err := a.store.ImportProxies(r.Context(), items); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"imported": len(items), "invalid": invalid, "errors": errs})
}

func (a *API) createGoogle(w http.ResponseWriter, r *http.Request) {
	var in googleInput
	if !decode(w, r, &in) {
		return
	}
	g := domain.GoogleAccount{State: "available"}
	applyGoogle(&g, in)
	if !manuallySettableGoogleState(g.State) {
		writeError(w, http.StatusConflict, "state_transition_not_allowed", "new Google accounts must be available or disabled")
		return
	}
	if err := validateGoogle(g); err != nil {
		writeError(w, 400, "invalid_google_account", err.Error())
		return
	}
	created, err := a.store.CreateGoogle(r.Context(), g)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 201, created)
}
func googleCursor(account domain.GoogleAccount) string {
	value := fmt.Sprintf("%d:%s", account.CreatedAt.UnixMicro(), account.ID.String())
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func parseGoogleCursor(value string) (time.Time, uuid.UUID, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return time.Time{}, uuid.Nil, errors.New("invalid cursor")
	}
	micros, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	return time.UnixMicro(micros).UTC(), id, nil
}

func (a *API) listGoogle(w http.ResponseWriter, r *http.Request) {
	limit, offset := paging(r)
	cursor := r.URL.Query().Get("before")
	var items []domain.GoogleAccount
	var err error
	if cursor != "" {
		created, id, parseErr := parseGoogleCursor(cursor)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, "invalid_cursor", "before must be a valid page cursor")
			return
		}
		items, err = a.store.ListGoogleBefore(r.Context(), archived(r), limit+1, created, id)
	} else {
		items, err = a.store.ListGoogle(r.Context(), archived(r), limit+1, offset)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	nextCursor := ""
	if len(items) > limit {
		items = items[:limit]
		nextCursor = googleCursor(items[len(items)-1])
	}
	for i := range items {
		items[i] = publicGoogle(items[i])
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": nextCursor})
}

func (a *API) googleSummary(w http.ResponseWriter, r *http.Request) {
	summary, err := a.store.GoogleSummary(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}
func (a *API) robloxSummary(w http.ResponseWriter, r *http.Request) {
	summary, err := a.store.RobloxSummary(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}
func (a *API) getGoogle(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	g, err := a.store.GetGoogle(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", editTag(id, g.UpdatedAt))
	writeJSON(w, 200, g)
}
func (a *API) updateGoogle(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	g, err := a.store.GetGoogle(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	var in googleInput
	if !matchesEdit(w, r, id, g.UpdatedAt) || !decode(w, r, &in) {
		return
	}
	previousState := g.State
	applyGoogle(&g, in)
	if g.State != previousState && !(manuallySettableGoogleState(previousState) && manuallySettableGoogleState(g.State)) {
		writeError(w, http.StatusConflict, "state_transition_not_allowed", "job-managed Google states can only be changed by jobs")
		return
	}
	if err := validateGoogle(g); err != nil {
		writeError(w, 400, "invalid_google_account", err.Error())
		return
	}
	updated, err := a.store.UpdateGoogle(r.Context(), g)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", editTag(id, updated.UpdatedAt))
	writeJSON(w, 200, updated)
}
func (a *API) deleteGoogle(w http.ResponseWriter, r *http.Request) {
	a.archiveInventory(w, r, "google", false)
}
func (a *API) emptyGoogle(w http.ResponseWriter, r *http.Request) {
	archived, err := a.store.EmptyGoogle(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"archived": archived})
}
func (a *API) restoreGoogle(w http.ResponseWriter, r *http.Request) {
	a.archiveInventory(w, r, "google", true)
}
func applyGoogle(g *domain.GoogleAccount, in googleInput) {
	if in.Email != nil {
		g.Email = *in.Email
	}
	if in.Password != nil {
		g.Password = *in.Password
	}
	if in.LoginURL != nil {
		g.LoginURL = *in.LoginURL
	}
	if in.State != nil {
		g.State = *in.State
	}
	if in.AssignedRunnerID != nil {
		g.AssignedRunnerID = in.AssignedRunnerID
	}
}
func validateGoogle(g domain.GoogleAccount) error {
	switch g.State {
	case "available", "reserved", "phase1_ready", "used", "disabled", "looping":
	default:
		return fmt.Errorf("state must be available, reserved, phase1_ready, used, disabled or looping")
	}
	_, err := domain.ParseGoogleLine(g.Email + "|" + g.Password + "|" + g.LoginURL)
	return err
}
func manuallySettableGoogleState(state string) bool {
	return state == "available" || state == "disabled"
}
func (a *API) importGoogle(w http.ResponseWriter, r *http.Request) {
	var in importText
	if !decode(w, r, &in) {
		return
	}
	lines, ok := textLines(in.Text, 10000)
	if !ok {
		writeError(w, 413, "import_too_large", "at most 10000 Google rows per request")
		return
	}
	imported, duplicates, invalid := 0, 0, 0
	errs := []domain.ImportError{}
	for i, row := range lines {
		if strings.TrimSpace(row) == "" {
			continue
		}
		g, err := domain.ParseGoogleLine(row)
		g.State = "available"
		if err == nil {
			_, err = a.store.CreateGoogle(r.Context(), g)
		}
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				duplicates++
			} else {
				invalid++
			}
			if len(errs) < 100 {
				errs = append(errs, domain.ImportError{Line: i + 1, Message: err.Error()})
			}
			continue
		}
		imported++
	}
	writeJSON(w, 201, map[string]any{"imported": imported, "duplicates": duplicates, "invalid": invalid, "errors": errs})
}

func (a *API) createRoblox(w http.ResponseWriter, r *http.Request) {
	var in robloxInput
	if !decode(w, r, &in) {
		return
	}
	item := domain.RobloxAccount{}
	applyRoblox(&item, in)
	if err := validateRoblox(&item); err != nil {
		writeError(w, 400, "invalid_roblox_account", err.Error())
		return
	}
	created, err := a.store.CreateRoblox(r.Context(), item)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 201, created)
}
func (a *API) listRoblox(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state != "" && state != "persistent" && state != "harvested" {
		writeError(w, 400, "invalid_state", "state must be persistent or harvested")
		return
	}
	limit, offset := paging(r)
	items, err := a.store.ListRoblox(r.Context(), state, archived(r), limit, offset)
	if err != nil {
		storeError(w, err)
		return
	}
	for i := range items {
		items[i] = publicRoblox(items[i])
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a *API) getRoblox(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	item, err := a.store.GetRoblox(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", editTag(id, item.UpdatedAt))
	writeJSON(w, 200, item)
}
func (a *API) updateRoblox(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	item, err := a.store.GetRoblox(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	var in robloxInput
	if !matchesEdit(w, r, id, item.UpdatedAt) || !decode(w, r, &in) {
		return
	}
	previousState := item.State
	applyRoblox(&item, in)
	if item.State != previousState {
		writeError(w, http.StatusConflict, "state_transition_not_allowed", "Roblox account state is changed by harvest jobs")
		return
	}
	if err := validateRoblox(&item); err != nil {
		writeError(w, 400, "invalid_roblox_account", err.Error())
		return
	}
	updated, err := a.store.UpdateRoblox(r.Context(), item)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("ETag", editTag(id, updated.UpdatedAt))
	writeJSON(w, 200, updated)
}
func (a *API) deleteRoblox(w http.ResponseWriter, r *http.Request) {
	a.archiveInventory(w, r, "roblox", false)
}
func (a *API) restoreRoblox(w http.ResponseWriter, r *http.Request) {
	a.archiveInventory(w, r, "roblox", true)
}
func applyRoblox(a *domain.RobloxAccount, in robloxInput) {
	if in.Username != nil {
		a.Username = in.Username
	}
	if in.Password != nil {
		a.Password = in.Password
	}
	if in.Cookie != nil {
		a.Cookie = *in.Cookie
	}
	if in.State != nil {
		a.State = *in.State
	}
}
func validateRoblox(a *domain.RobloxAccount) error {
	if a.State != "persistent" && a.State != "harvested" {
		return fmt.Errorf("state must be persistent or harvested")
	}
	if strings.TrimSpace(a.Cookie) == "" {
		return fmt.Errorf("cookie is required")
	}
	if a.State == "harvested" {
		if a.Username == nil || *a.Username == "" {
			return fmt.Errorf("username is required for harvested account")
		}
		password := ""
		if a.Password != nil {
			password = *a.Password
		}
		line := *a.Username + ":" + password + ":" + a.Cookie
		a.HarvestText = &line
	} else {
		a.HarvestText = nil
	}
	return nil
}
func (a *API) importRoblox(w http.ResponseWriter, r *http.Request) {
	var in importText
	if !decode(w, r, &in) {
		return
	}
	lines, ok := textLines(in.Text, 100000)
	if !ok {
		writeError(w, 413, "import_too_large", "at most 100000 Roblox rows per request")
		return
	}
	state := in.State
	if state == "" {
		state = "harvested"
	}
	if state != "persistent" && state != "harvested" {
		writeError(w, 400, "invalid_state", "state must be persistent or harvested")
		return
	}
	imported := 0
	errs := []domain.ImportError{}
	for i, row := range lines {
		if strings.TrimSpace(row) == "" {
			continue
		}
		item, err := domain.ParseHarvestLine(row)
		if err == nil {
			item.State = state
			err = validateRoblox(&item)
		}
		if err == nil {
			_, err = a.store.CreateRoblox(r.Context(), item)
		}
		if err != nil {
			if len(errs) < 100 {
				errs = append(errs, domain.ImportError{Line: i + 1, Message: err.Error()})
			}
			continue
		}
		imported++
	}
	writeJSON(w, 201, map[string]any{"imported": imported, "invalid": len(errs), "errors": errs})
}
func (a *API) cleanArchivedRobloxCookies(w http.ResponseWriter, r *http.Request) {
	cleaned, err := a.store.CleanArchivedRobloxCookies(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleaned": cleaned})
}
func (a *API) exportRoblox(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		state = "harvested"
	}
	if state != "persistent" && state != "harvested" {
		writeError(w, 400, "invalid_state", "state must be persistent or harvested")
		return
	}
	items, err := a.store.ListRoblox(r.Context(), state, false, 1000000, 0)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="accounts.txt"`)
	seen := map[string]bool{}
	for _, item := range items {
		line := ""
		if item.HarvestText != nil {
			line = *item.HarvestText
		} else if item.Username != nil && *item.Username != "" {
			password := ""
			if item.Password != nil {
				password = *item.Password
			}
			line = *item.Username + ":" + password + ":" + item.Cookie
		}
		if line != "" && !seen[line] {
			seen[line] = true
			_, _ = fmt.Fprintln(w, line)
		}
	}
}

func (a *API) archiveInventory(w http.ResponseWriter, r *http.Request, kind string, restore bool) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var err error
	switch kind {
	case "proxy":
		err = a.store.ArchiveProxy(r.Context(), id, restore)
	case "google":
		err = a.store.ArchiveGoogle(r.Context(), id, restore)
	case "roblox":
		err = a.store.ArchiveRoblox(r.Context(), id, restore)
	}
	if err != nil {
		storeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
