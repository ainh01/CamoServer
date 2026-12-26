package httpapi

import (
	"net/http"

	"camoucat.local/server/internal/domain"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
)

type loopInput struct {
	JobCount          int        `json:"job_count"`
	IntervalMinutes   int        `json:"interval_minutes"`
	RequestedRunnerID *uuid.UUID `json:"requested_runner_id"`
}

func (a *API) loopRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/loops", a.createLoop)
	mux.HandleFunc("GET /api/v1/loops", a.listLoops)
	mux.HandleFunc("POST /api/v1/loops/{id}/stop", a.stopLoop)
}

func (a *API) createLoop(w http.ResponseWriter, r *http.Request) {
	var in loopInput
	if !decode(w, r, &in) {
		return
	}
	if in.JobCount < 1 || in.JobCount > store.MaxBatchJobs {
		writeError(w, 400, "invalid_job_count", "job_count must be between 1 and 100000")
		return
	}
	if in.IntervalMinutes == 0 {
		in.IntervalMinutes = 30
	}
	if in.IntervalMinutes < 1 || in.IntervalMinutes > store.MaxLoopIntervalMinutes {
		writeError(w, 400, "invalid_interval", "interval_minutes must be between 1 and 10080")
		return
	}
	loop, err := a.store.CreateLoop(r.Context(), domain.Loop{
		JobCount:          in.JobCount,
		IntervalMinutes:   in.IntervalMinutes,
		RequestedRunnerID: in.RequestedRunnerID,
	})
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, loop)
}

func (a *API) listLoops(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListLoops(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (a *API) stopLoop(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.store.StopLoop(r.Context(), id); err != nil {
		storeError(w, err)
		return
	}
	w.WriteHeader(204)
}
