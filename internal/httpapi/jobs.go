package httpapi

import (
	"net/http"

	"camoucat.local/server/internal/domain"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
)

type jobInput struct {
	Type              string         `json:"type"`
	Count             int            `json:"count"`
	RequestedRunnerID *uuid.UUID     `json:"requested_runner_id"`
	GoogleAccountID   *uuid.UUID     `json:"google_account_id"`
	RobloxAccountID   *uuid.UUID     `json:"roblox_account_id"`
	Payload           map[string]any `json:"payload"`
}

func (a *API) jobRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/jobs", a.createJob)
	mux.HandleFunc("GET /api/v1/jobs", a.listJobs)
	mux.HandleFunc("POST /api/v1/jobs/clean-done", a.cleanDoneJobs)
	mux.HandleFunc("POST /api/v1/jobs/cancel-all", a.cancelAllJobs)
	mux.HandleFunc("GET /api/v1/jobs/{id}", a.getJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", a.cancelJob)
	mux.HandleFunc("GET /api/v1/jobs/{id}/events", a.jobEvents)
}
func (a *API) createJob(w http.ResponseWriter, r *http.Request) {
	var in jobInput
	if !decode(w, r, &in) {
		return
	}
	if !domain.ValidJobType(in.Type) {
		writeError(w, 400, "invalid_job_type", "unknown job type")
		return
	}
	if in.Type == "phase1_phase2" {
		writeError(w, 400, "invalid_job_type", "phase1_phase2 jobs are created through the Looping tab")
		return
	}
	isBatchType := in.Type == "phase1_phase2_harvest" || in.Type == "phase1_phase2_phase3_harvest" || in.Type == "phase3_harvest"
	if !isBatchType && (in.GoogleAccountID == nil && in.RobloxAccountID == nil) {
		writeError(w, 400, "account_required", "google_account_id or roblox_account_id is required for this job type")
		return
	}
	count := in.Count
	if count == 0 && isBatchType {
		count = 1
	}
	if count == 0 {
		count = 1
	}
	if !isBatchType && count != 1 {
		writeError(w, 400, "invalid_count", "count is only supported for phase1_phase2_harvest, phase1_phase2_phase3_harvest and phase3_harvest")
		return
	}
	if count < 1 || count > store.MaxBatchJobs {
		writeError(w, 400, "invalid_count", "count must be between 1 and 100000")
		return
	}
	if in.Type == "phase3_harvest" && in.GoogleAccountID != nil {
		writeError(w, 400, "invalid_account", "phase3_harvest only accepts roblox_account_id")
		return
	}
	if in.Type != "phase3_harvest" && in.RobloxAccountID != nil {
		writeError(w, 400, "invalid_account", "this job type only accepts google_account_id")
		return
	}
	if count > 1 && (in.GoogleAccountID != nil || in.RobloxAccountID != nil) {
		writeError(w, 400, "invalid_count", "an explicit account can only be used with count 1")
		return
	}
	created, err := a.store.CreateJobs(r.Context(), domain.Job{Type: in.Type, RequestedRunnerID: in.RequestedRunnerID, GoogleAccountID: in.GoogleAccountID, RobloxAccountID: in.RobloxAccountID, Payload: in.Payload}, count)
	if err != nil {
		storeError(w, err)
		return
	}
	ids := make([]uuid.UUID, 0, len(created))
	for _, job := range created {
		ids = append(ids, job.ID)
	}
	writeJSON(w, 201, map[string]any{"requested": count, "created": len(created), "job_ids": ids})
}

func publicJob(job domain.Job) domain.Job {
	job.Payload, job.Result = nil, nil
	return job
}
func (a *API) listJobs(w http.ResponseWriter, r *http.Request) {
	limit, offset := paging(r)
	items, err := a.store.ListJobs(r.Context(), limit, offset)
	if err != nil {
		storeError(w, err)
		return
	}
	for i := range items {
		items[i] = publicJob(items[i])
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a *API) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	job, err := a.store.GetJob(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, publicJob(job))
}
func (a *API) cancelJob(w http.ResponseWriter, r *http.Request) {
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
	w.WriteHeader(204)
}
func (a *API) jobEvents(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	items, err := a.store.JobEvents(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	for i, event := range items {
		if event.Level != "info" && event.Level != "warn" && event.Level != "error" && event.Level != "debug" {
			items[i].Level = "unknown"
		}
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a *API) listRunners(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListRunners(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (a *API) cleanDoneJobs(w http.ResponseWriter, r *http.Request) {
	cleaned, err := a.store.CleanDoneJobs(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleaned": cleaned})
}

func (a *API) cancelAllJobs(w http.ResponseWriter, r *http.Request) {
	result, err := a.store.CancelAllJobs(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	for _, target := range result.Targets {
		if target.RunnerID != nil && target.AttemptID != nil {
			a.websocket.Cancel(target.JobID, *target.RunnerID, *target.AttemptID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"canceled": result.Canceled})
}

func (a *API) clearDisconnectedRunners(w http.ResponseWriter, r *http.Request) {
	cleared, err := a.store.ClearDisconnectedRunners(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"cleared": cleared})
}
