package httpapi

import (
	"net/http"

	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/runnerhub"
	"github.com/google/uuid"
)

// Phase3Routes is the API and WebSocket of Runner Phase 3. They share the
// server with the main app and nothing else: their own store, their own
// runner hub, so a Phase 3 runner can never receive a main-app message.
func Phase3Routes(s *phase3.Store, hub *runnerhub.Hub) http.Handler {
	a := &phase3API{store: s, websocket: runnerhub.NewService(s, hub)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/ws", a.websocket.ServeHTTP)
	mux.HandleFunc("GET /api/v3/summary", a.summary)
	mux.HandleFunc("GET /api/v3/queue", a.queueState)
	mux.HandleFunc("POST /api/v3/queue/pause", a.pauseQueue)
	mux.HandleFunc("POST /api/v3/queue/resume", a.resumeQueue)
	mux.HandleFunc("GET /api/v3/runners", a.listRunners)
	mux.HandleFunc("GET /api/v3/jobs", a.listJobs)
	mux.HandleFunc("GET /api/v3/jobs/export", a.exportJobs)
	mux.HandleFunc("POST /api/v3/jobs", a.createJobs)
	mux.HandleFunc("POST /api/v3/jobs/copy-consistent", a.copyConsistent)
	mux.HandleFunc("POST /api/v3/jobs/clean-done", a.cleanDoneJobs)
	mux.HandleFunc("GET /api/v3/jobs/{id}", a.getJob)
	mux.HandleFunc("GET /api/v3/jobs/{id}/events", a.jobEvents)
	mux.HandleFunc("POST /api/v3/jobs/{id}/cancel", a.cancelJob)
	mux.HandleFunc("POST /api/v3/jobs/{id}/retry", a.retryJob)
	mux.HandleFunc("DELETE /api/v3/jobs/{id}", a.deleteJob)
	mux.HandleFunc("/api/v3/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unknown Phase 3 route")
	})
	return mux
}

type phase3API struct {
	store     *phase3.Store
	websocket *runnerhub.Service
}

type phase3JobInput struct {
	Text        string     `json:"text"`
	MaxAttempts *int       `json:"max_attempts"`
	RunnerID    *uuid.UUID `json:"runner_id"`
	FinishAcc   bool       `json:"finish_acc"`
	Limit       *int       `json:"limit"`
}

func (a *phase3API) maxAttempts(in phase3JobInput) (int, bool) {
	if in.MaxAttempts == nil {
		return 1, true
	}
	if *in.MaxAttempts < 1 || *in.MaxAttempts > 100 {
		return 0, false
	}
	return *in.MaxAttempts, true
}

func (a *phase3API) importLimit(in phase3JobInput) (int, bool) {
	if in.Limit == nil {
		return 0, true
	}
	if *in.Limit < 0 || *in.Limit > phase3.MaxImportAccounts {
		return 0, false
	}
	return *in.Limit, true
}

func (a *phase3API) queueState(w http.ResponseWriter, r *http.Request) {
	paused, err := a.store.QueuePaused(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"paused": paused})
}

func (a *phase3API) setQueuePaused(w http.ResponseWriter, r *http.Request, paused bool) {
	if err := a.store.SetQueuePaused(r.Context(), paused); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"paused": paused})
}

func (a *phase3API) pauseQueue(w http.ResponseWriter, r *http.Request) {
	a.setQueuePaused(w, r, true)
}

func (a *phase3API) resumeQueue(w http.ResponseWriter, r *http.Request) {
	a.setQueuePaused(w, r, false)
}

func (a *phase3API) summary(w http.ResponseWriter, r *http.Request) {
	counts, err := a.store.Summary(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, counts)
}

func (a *phase3API) listRunners(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListRunners(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (a *phase3API) listJobs(w http.ResponseWriter, r *http.Request) {
	limit, offset := paging(r)
	state, query := r.URL.Query().Get("state"), r.URL.Query().Get("q")
	items, err := a.store.ListJobs(r.Context(), state, query, limit, offset)
	if err != nil {
		storeError(w, err)
		return
	}
	total, err := a.store.CountJobs(r.Context(), state, query)
	if err != nil {
		storeError(w, err)
		return
	}
	for i := range items {
		items[i] = publicPhase3Job(items[i])
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total})
}

// publicPhase3Job hides the secrets of the account, as the main app does.
func publicPhase3Job(job phase3.Job) phase3.Job {
	job.Payload, job.Result = nil, nil
	return job
}

func (a *phase3API) createJobs(w http.ResponseWriter, r *http.Request) {
	var in phase3JobInput
	if !decode(w, r, &in) {
		return
	}
	maxAttempts, ok := a.maxAttempts(in)
	if !ok {
		writeError(w, 400, "invalid_max_attempts", "max_attempts must be between 1 and 100")
		return
	}
	limit, ok := a.importLimit(in)
	if !ok {
		writeError(w, 400, "invalid_limit", "limit must be between 0 and 100000")
		return
	}
	if _, ok := textLines(in.Text, phase3.MaxImportAccounts); !ok {
		writeError(w, http.StatusRequestEntityTooLarge, "import_too_large", "at most 100000 account rows per request")
		return
	}
	result, err := a.store.InsertAccounts(r.Context(), in.Text, maxAttempts, in.RunnerID, in.FinishAcc, limit)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"inserted": result.Inserted, "duplicates": result.Duplicates, "invalid": result.Invalid, "ignored": result.Ignored, "errors": result.Errors})
}

func (a *phase3API) copyConsistent(w http.ResponseWriter, r *http.Request) {
	var in phase3JobInput
	if r.ContentLength != 0 {
		if !decode(w, r, &in) {
			return
		}
	}
	maxAttempts, ok := a.maxAttempts(in)
	if !ok {
		writeError(w, 400, "invalid_max_attempts", "max_attempts must be between 1 and 100")
		return
	}
	limit, ok := a.importLimit(in)
	if !ok {
		writeError(w, 400, "invalid_limit", "limit must be between 0 and 100000")
		return
	}
	copied, err := a.store.CopyConsistent(r.Context(), maxAttempts, in.RunnerID, in.FinishAcc, limit)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"copied": copied})
}

func (a *phase3API) cleanDoneJobs(w http.ResponseWriter, r *http.Request) {
	cleaned, err := a.store.CleanDoneJobs(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"cleaned": cleaned})
}

func (a *phase3API) exportJobs(w http.ResponseWriter, r *http.Request) {
	lines, err := a.store.ExportLines(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="phase3-succeeded.txt"`)
	_, _ = w.Write([]byte(lines))
}

func (a *phase3API) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	job, err := a.store.GetJob(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, publicPhase3Job(job))
}

func (a *phase3API) jobEvents(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	items, err := a.store.JobEvents(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (a *phase3API) cancelJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	target, err := a.store.CancelJob(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	if target.RunnerID != nil && target.AttemptID != nil {
		a.websocket.Cancel(id, *target.RunnerID, *target.AttemptID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *phase3API) retryJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.RetryJob(r.Context(), id); err != nil {
		storeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *phase3API) deleteJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteJob(r.Context(), id); err != nil {
		storeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
