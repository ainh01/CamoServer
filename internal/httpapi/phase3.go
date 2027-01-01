package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/runnerhub"
	"github.com/google/uuid"
)

func Phase3Routes(s *phase3.Store, hub *runnerhub.Hub) http.Handler {
	a := &phase3API{store: s, websocket: runnerhub.NewService(s, hub)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/ws", a.websocket.ServeHTTP)
	mux.HandleFunc("GET /api/v3/summary", a.summary)
	mux.HandleFunc("GET /api/v3/queue", a.queueState)
	mux.HandleFunc("POST /api/v3/queue/pause", a.pauseQueue)
	mux.HandleFunc("POST /api/v3/queue/resume", a.resumeQueue)
	mux.HandleFunc("GET /api/v3/events", a.events)
	mux.HandleFunc("GET /api/v3/runners", a.listRunners)
	mux.HandleFunc("GET /api/v3/runner-proxy-slots", a.listRunnerProxySlots)
	mux.HandleFunc("PUT /api/v3/runner-proxy-slots/{slot}", a.saveRunnerProxySlot)
	mux.HandleFunc("POST /api/v3/runner-proxy-slots/{slot}/load", a.loadRunnerProxySlot)
	mux.HandleFunc("POST /api/v3/runner-proxies/split", a.splitRunnerProxies)
	mux.HandleFunc("GET /api/v3/runners/{id}/snapshot", a.runnerSnapshot)
	mux.HandleFunc("POST /api/v3/runners/{id}/config", a.submitRunnerConfig)
	mux.HandleFunc("PUT /api/v3/runners/{id}", a.updateRunner)
	mux.HandleFunc("GET /api/v3/runners/{id}/proxies", a.runnerProxies)
	mux.HandleFunc("PUT /api/v3/runners/{id}/proxies", a.updateRunnerProxies)
	mux.HandleFunc("GET /api/v3/jobs", a.listJobs)
	mux.HandleFunc("GET /api/v3/jobs/export", a.exportJobs)
	mux.HandleFunc("POST /api/v3/jobs", a.createJobs)
	mux.HandleFunc("POST /api/v3/jobs/copy-consistent", a.copyConsistent)
	mux.HandleFunc("POST /api/v3/jobs/cancel-all", a.cancelAllJobs)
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
		return phase3.DefaultMaxAttempts, true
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

func runnerProxySlotNumber(w http.ResponseWriter, r *http.Request) (int, bool) {
	slot, err := strconv.Atoi(r.PathValue("slot"))
	if err != nil || slot < 1 || slot > phase3.MaxRunnerProxySlots {
		writeError(w, http.StatusBadRequest, "invalid_slot", fmt.Sprintf("slot must be between 1 and %d", phase3.MaxRunnerProxySlots))
		return 0, false
	}
	return slot, true
}

func (a *phase3API) listRunnerProxySlots(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.RunnerProxySlots(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *phase3API) saveRunnerProxySlot(w http.ResponseWriter, r *http.Request) {
	slot, ok := runnerProxySlotNumber(w, r)
	if !ok {
		return
	}
	item, err := a.store.SaveRunnerProxySlot(r.Context(), slot)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

type runnerProxyApplySummary struct {
	applied   int
	unchanged int
	failed    int
	failures  []string
}

func (a *phase3API) applyRunnerProxyTargets(ctx context.Context, targets []phase3.RunnerProxyTarget) runnerProxyApplySummary {
	out := runnerProxyApplySummary{failures: []string{}}
	for _, target := range targets {
		label := target.Name
		if label == "" {
			label = target.RunnerID.String()
		}
		snap, err := a.store.RunnerSnapshot(ctx, target.RunnerID)
		if err != nil {
			out.failed++
			out.failures = append(out.failures, fmt.Sprintf("%s: %s", label, err.Error()))
			continue
		}
		if slices.Equal(snap.Config.Proxies, target.Proxies) {
			out.unchanged++
			continue
		}
		op, _, err := a.store.SubmitRunnerConfig(ctx, target.RunnerID, snap.ConfigRevision, snap.Config.Name, snap.Config.State, snap.Config.WorkerLimit, target.Proxies, "board")
		if errors.Is(err, phase3.ErrConfigSyncUnsupported) {
			if _, updateErr := a.store.UpdateRunnerConfig(ctx, target.RunnerID, snap.Config.Name, snap.Config.State, snap.Config.WorkerLimit, target.Proxies, true); updateErr != nil {
				out.failed++
				out.failures = append(out.failures, fmt.Sprintf("%s: %s", label, updateErr.Error()))
				continue
			}
			out.applied++
			continue
		}
		if err != nil {
			out.failed++
			out.failures = append(out.failures, fmt.Sprintf("%s: %s", label, err.Error()))
			continue
		}
		if !a.websocket.SendConfigApply(op) {
			_, _ = a.store.FailRunnerConfig(ctx, target.RunnerID, op.ID, "runner disconnected before configuration could be applied")
			out.failed++
			out.failures = append(out.failures, fmt.Sprintf("%s: runner disconnected before configuration could be applied", label))
			continue
		}
		out.applied++
	}
	return out
}

func (a *phase3API) loadRunnerProxySlot(w http.ResponseWriter, r *http.Request) {
	slot, ok := runnerProxySlotNumber(w, r)
	if !ok {
		return
	}
	targets, err := a.store.RunnerProxySlotTargets(r.Context(), slot)
	if errors.Is(err, phase3.ErrProxySlotEmpty) {
		writeError(w, http.StatusConflict, "slot_empty", err.Error())
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	summary := a.applyRunnerProxyTargets(r.Context(), targets)
	result := map[string]any{"slot": slot, "applied": summary.applied, "unchanged": summary.unchanged, "failed": summary.failed}
	if len(summary.failures) > 0 {
		result["errors"] = summary.failures
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *phase3API) splitRunnerProxies(w http.ResponseWriter, r *http.Request) {
	var in phase3RunnerProxiesInput
	if !decode(w, r, &in) {
		return
	}
	if in.Text == nil {
		writeError(w, http.StatusBadRequest, "invalid_runner", "text is required")
		return
	}
	proxies, err := phase3.ParseRunnerProxies(*in.Text)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_runner", err.Error())
		return
	}
	if len(proxies) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_runner", "at least one proxy is required")
		return
	}
	targets, err := a.store.ConnectedRunnerProxyTargets(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	if len(targets) == 0 {
		writeError(w, http.StatusConflict, "no_online_runners", "no Phase 3 runner is online")
		return
	}
	parts := phase3.SplitRunnerProxies(proxies, len(targets))
	for i := range targets {
		targets[i].Proxies = parts[i]
	}
	summary := a.applyRunnerProxyTargets(r.Context(), targets)
	result := map[string]any{"runners": len(targets), "proxies": len(proxies), "applied": summary.applied, "unchanged": summary.unchanged, "failed": summary.failed}
	if len(summary.failures) > 0 {
		result["errors"] = summary.failures
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *phase3API) runnerProxies(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	text, err := a.store.RunnerProxies(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"text": text})
}

type phase3RunnerProxiesInput struct {
	Text *string `json:"text"`
}

func (a *phase3API) updateRunnerProxies(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in phase3RunnerProxiesInput
	if !decode(w, r, &in) {
		return
	}
	if in.Text == nil {
		writeError(w, http.StatusBadRequest, "invalid_runner", "text is required")
		return
	}
	proxies, err := phase3.ParseRunnerProxies(*in.Text)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_runner", err.Error())
		return
	}
	runner, err := a.store.UpdateRunnerProxies(r.Context(), id, proxies)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, runner)
}

type phase3RunnerInput struct {
	Name    *string `json:"name"`
	State   *string `json:"state"`
	Workers *int    `json:"workers"`
	Proxies *string `json:"proxies"`
}

func (a *phase3API) updateRunner(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in phase3RunnerInput
	if !decode(w, r, &in) {
		return
	}
	if in.Name == nil || in.State == nil || in.Workers == nil {
		writeError(w, http.StatusBadRequest, "invalid_runner", "name, state and workers are required")
		return
	}
	name := strings.TrimSpace(*in.Name)
	if name == "" || len(name) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_runner", "name must be 1-200 characters")
		return
	}
	state := strings.TrimSpace(*in.State)
	if state != "ready" && state != "maintenance" {
		writeError(w, http.StatusBadRequest, "invalid_runner", "state must be ready or maintenance")
		return
	}
	if *in.Workers < 1 || *in.Workers > 10 {
		writeError(w, http.StatusBadRequest, "invalid_runner", "workers must be between 1 and 10")
		return
	}
	var proxies []string
	var err error
	updateProxies := in.Proxies != nil
	if updateProxies {
		proxies, err = phase3.ParseRunnerProxies(*in.Proxies)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_runner", err.Error())
			return
		}
	}
	runner, err := a.store.UpdateRunnerConfig(r.Context(), id, name, state, *in.Workers, proxies, updateProxies)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, runner)
}

func (a *phase3API) runnerSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	snap, err := a.store.RunnerSnapshot(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

type phase3RunnerConfigInput struct {
	BaseRevision *int64          `json:"base_revision"`
	Origin       string          `json:"origin"`
	Name         *string         `json:"name"`
	State        *string         `json:"state"`
	WorkerLimit  *int            `json:"worker_limit"`
	Proxies      json.RawMessage `json:"proxies"`
}

func (a *phase3API) configError(w http.ResponseWriter, r *http.Request, id uuid.UUID, err error) {
	var conflict *phase3.RevisionConflictError
	switch {
	case errors.As(err, &conflict):
		payload := map[string]any{"error": map[string]string{"code": "revision_conflict", "message": err.Error()}, "current_revision": conflict.CurrentRevision}
		if snap, snapErr := a.store.RunnerSnapshot(r.Context(), id); snapErr == nil {
			payload["current_snapshot"] = snap
		}
		writeJSON(w, http.StatusConflict, payload)
	case errors.Is(err, phase3.ErrRunnerOffline):
		writeError(w, http.StatusConflict, "runner_offline", err.Error())
	case errors.Is(err, phase3.ErrConfigSyncUnsupported):
		writeError(w, http.StatusConflict, "admin_upgrade_required", err.Error())
	case errors.Is(err, phase3.ErrOperationPending):
		writeError(w, http.StatusConflict, "operation_pending", err.Error())
	default:
		storeError(w, err)
	}
}

func (a *phase3API) submitRunnerConfig(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in phase3RunnerConfigInput
	if !decode(w, r, &in) {
		return
	}
	if in.BaseRevision == nil || in.Name == nil || in.State == nil || in.WorkerLimit == nil || len(in.Proxies) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_runner", "base_revision, name, state, worker_limit and proxies are required")
		return
	}
	var proxies []string
	if err := json.Unmarshal(in.Proxies, &proxies); err != nil {
		var textValue string
		if err := json.Unmarshal(in.Proxies, &textValue); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_runner", "proxies must be an array of lines or a newline-separated string")
			return
		}
		parsed, parseErr := phase3.ParseRunnerProxies(textValue)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, "invalid_runner", parseErr.Error())
			return
		}
		proxies = parsed
	}
	if _, err := phase3.NormalizeRunnerConfig(*in.Name, *in.State, *in.WorkerLimit, proxies); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_runner", err.Error())
		return
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == "" {
		origin = "board"
	}
	op, snap, err := a.store.SubmitRunnerConfig(r.Context(), id, *in.BaseRevision, *in.Name, *in.State, *in.WorkerLimit, proxies, origin)
	if err != nil {
		a.configError(w, r, id, err)
		return
	}
	if !a.websocket.SendConfigApply(op) {
		failedSnap, failErr := a.store.FailRunnerConfig(r.Context(), id, op.ID, "runner disconnected before configuration could be applied")
		if failErr == nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"code": "runner_offline", "message": "runner disconnected before configuration could be applied"}, "snapshot": failedSnap})
			return
		}
		writeError(w, http.StatusConflict, "runner_offline", "runner disconnected before configuration could be applied")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"operation": op, "snapshot": snap})
}

func writeSSE(w http.ResponseWriter, event string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte("event: " + event + "\ndata: " + string(data) + "\n\n"))
	return err
}

func (a *phase3API) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unavailable", "event streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, cancel := a.store.SubscribeEvents()
	defer cancel()
	lastSeq := a.store.CurrentEventSeq()
	snapshots, err := a.store.RunnerSnapshots(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "the server could not complete the request")
		return
	}
	for _, snap := range snapshots {
		if writeSSE(w, "snapshot", map[string]any{"seq": lastSeq, "snapshot": snap}) != nil {
			return
		}
	}
	flusher.Flush()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Seq <= lastSeq {
				continue
			}
			lastSeq = ev.Seq
			snap, err := a.store.RunnerSnapshot(r.Context(), ev.RunnerID)
			if err != nil && !errors.Is(err, phase3.ErrNotFound) {
				return
			}
			if err == nil {
				if writeSSE(w, "snapshot", map[string]any{"seq": ev.Seq, "snapshot": snap}) != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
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

func (a *phase3API) cancelAllJobs(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, 200, map[string]any{"canceled": result.Canceled})
}

func (a *phase3API) exportJobs(w http.ResponseWriter, r *http.Request) {
	lines, err := a.store.DownloadLines(r.Context())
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
