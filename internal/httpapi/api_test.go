package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"camoucat.local/server/internal/httpapi"
	"camoucat.local/server/internal/runnerhub"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("TEST_DATABASE_URL must name a disposable PostgreSQL database")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "it_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	st, err := store.OpenDSN(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func postJSON(t *testing.T, url string, body any, out any) int {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func readEnvelope(t *testing.T, conn *websocket.Conn) runnerhub.Envelope {
	t.Helper()
	var msg runnerhub.Envelope
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func sendEnvelope(t *testing.T, conn *websocket.Conn, msg runnerhub.Envelope) {
	t.Helper()
	if err := conn.WriteJSON(msg); err != nil {
		t.Fatal(err)
	}
}

func TestJobHistoryPrivacy(t *testing.T) {
	st := testStore(t)
	handler := httpapi.New(st, nil, nil)
	id := uuid.New()
	ctx := context.Background()
	_, err := st.DB.Exec(ctx, `INSERT INTO jobs(id,type,state,payload,result,error_code,error_message)
		VALUES($1,'phase1','failed','{"nested":{"value":"secret-payload"}}','{"value":"secret-payload"}','automation_failed','visible failure')`, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.Exec(ctx, `WITH r AS (INSERT INTO runners(id,name) VALUES(gen_random_uuid(),'test') RETURNING id),
		a AS (INSERT INTO job_attempts(id,job_id,runner_id,number,state) SELECT gen_random_uuid(),$1,id,1,'failed' FROM r RETURNING id)
		INSERT INTO job_events(job_id,attempt_id,level,phase,message,data) SELECT $1,id,'warn','phase1','visible failure','{}' FROM a`, id)
	if err != nil {
		t.Fatal(err)
	}
	events := httptest.NewRecorder()
	handler.ServeHTTP(events, httptest.NewRequest("GET", "/api/v1/jobs/"+id.String()+"/events", nil))
	if events.Code != 200 || strings.Contains(events.Body.String(), "secret-payload") || !strings.Contains(events.Body.String(), "visible failure") || !strings.Contains(events.Body.String(), `"phase":"phase1"`) {
		t.Error("event message should be visible while payload data stays private")
	}
	for _, path := range []string{"/api/v1/jobs", "/api/v1/jobs/" + id.String()} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		body := w.Body.String()
		if w.Code != 200 || strings.Contains(body, "secret-payload") || !strings.Contains(body, id.String()) || !strings.Contains(body, `"state":"failed"`) {
			t.Errorf("unexpected disclosure or missing metadata at %s", path)
		}
	}
	job, err := st.GetJob(ctx, id)
	if err != nil || job.Result["value"] != "secret-payload" {
		t.Fatal("original result not preserved")
	}
}

func TestStaleHTTPPatch(t *testing.T) {
	st := testStore(t)
	handler := httpapi.New(st, nil, nil)
	create := httptest.NewRecorder()
	handler.ServeHTTP(create, httptest.NewRequest("POST", "/api/v1/proxies", strings.NewReader(`{"host":"example.test","port":80}`)))
	var record struct{ ID string }
	if create.Code != 201 || json.Unmarshal(create.Body.Bytes(), &record) != nil {
		t.Fatal("create failed")
	}
	path := "/api/v1/proxies/" + record.ID
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest("GET", path, nil))
	tag := get.Header().Get("ETag")
	if tag == "" {
		t.Fatal("missing edit token")
	}
	for _, want := range []int{200, 412} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PATCH", path, strings.NewReader(`{"enabled":false}`))
		r.Header.Set("If-Match", tag)
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d, want %d", w.Code, want)
		}
	}
}

func TestDownloadLinks(t *testing.T) {
	st := testStore(t)
	handler := httpapi.New(st, nil, nil)
	type link struct {
		Slot        string `json:"slot"`
		DownloadURL string `json:"download_url"`
		DocsURL     string `json:"docs_url"`
		UpdatedAt   string `json:"updated_at"`
	}
	type linksResponse struct {
		Items []link `json:"items"`
	}
	links := func() []link {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/download-links", nil))
		var body linksResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("list download links: %d %s", w.Code, w.Body.String())
		}
		return body.Items
	}

	items := links()
	if len(items) != 2 || items[0].Slot != "runner" || items[1].Slot != "bypass" ||
		items[0].DownloadURL != "https://gofile.io/d/44IXD8VD" || items[1].DocsURL != "https://vtask.fun/HZcE03" {
		t.Fatalf("unexpected seeded download links: %#v", items)
	}

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/download-links/runner",
		strings.NewReader(`{"download_url":" https://example.test/runner.zip ","docs_url":"https://example.test/runner-guide"}`)))
	var updated link
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &updated) != nil ||
		updated.DownloadURL != "https://example.test/runner.zip" || updated.UpdatedAt == "" {
		t.Fatalf("update runner link: %d %s", w.Code, w.Body.String())
	}
	items = links()
	if items[0].DownloadURL != "https://example.test/runner.zip" || items[1].DownloadURL != "https://gofile.io/d/VHpGm3ng" {
		t.Fatalf("download links were not persisted: %#v", items)
	}

	for path, body := range map[string]string{
		"/api/v1/download-links/bypass":  `{"download_url":"ftp://example.test/app","docs_url":"https://example.test/guide"}`,
		"/api/v1/download-links/unknown": `{"download_url":"https://example.test/app","docs_url":"https://example.test/guide"}`,
	} {
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("PUT", path, strings.NewReader(body)))
		want := http.StatusBadRequest
		if strings.HasSuffix(path, "unknown") {
			want = http.StatusNotFound
		}
		if w.Code != want {
			t.Fatalf("PUT %s: got %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
}

func TestCleanDoneJobs(t *testing.T) {
	st := testStore(t)
	var attemptIndex bool
	if err := st.DB.QueryRow(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM pg_indexes
		WHERE schemaname=current_schema() AND tablename='job_events' AND indexname='job_events_attempt_idx'
	)`).Scan(&attemptIndex); err != nil {
		t.Fatal(err)
	}
	if !attemptIndex {
		t.Fatal("job_events.attempt_id index is required for job_attempts foreign-key checks during cleanup")
	}
	server := httptest.NewServer(httpapi.New(st, nil, nil))
	defer server.Close()
	ctx := context.Background()
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "clean-runner", "windows", "dev", 1, nil); err != nil {
		t.Fatal(err)
	}
	doneID, activeID, attemptID, robloxID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if _, err := st.DB.Exec(ctx, `INSERT INTO jobs(id,type,state,runner_id,payload,result,started_at,finished_at)
		VALUES($1,'phase1','failed',$2,'{}','{"value":"secret"}',now(),now())`, doneID, runnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO jobs(id,type,state,payload) VALUES($1,'phase1','running','{}')`, activeID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO job_attempts(id,job_id,runner_id,number,state,finished_at)
		VALUES($1,$2,$3,1,'failed',now())`, attemptID, doneID, runnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO job_events(job_id,attempt_id,level,phase,message,data)
		VALUES($1,$2,'warn','phase1','visible failure','{}')`, doneID, attemptID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO artifacts(id,job_id,name,path,size_bytes)
		VALUES(gen_random_uuid(),$1,'sample','/tmp/sample',1)`, doneID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO roblox_accounts(id,username,cookie,state,phase2_job_id,phase3_job_id)
		VALUES($1,'clean-user','clean-cookie','harvested',$2,$2)`, robloxID, doneID); err != nil {
		t.Fatal(err)
	}
	var cleaned struct {
		Cleaned int64 `json:"cleaned"`
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs/clean-done", map[string]any{}, &cleaned); code != http.StatusOK || cleaned.Cleaned != 1 {
		t.Fatalf("clean done jobs: %d %#v", code, cleaned)
	}
	for _, query := range []string{
		`SELECT count(*) FROM jobs WHERE id=$1`,
		`SELECT count(*) FROM job_attempts WHERE job_id=$1`,
		`SELECT count(*) FROM job_events WHERE job_id=$1`,
		`SELECT count(*) FROM artifacts WHERE job_id=$1`,
	} {
		var count int
		if err := st.DB.QueryRow(ctx, query, doneID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("done job data remained (%s): %d %v", query, count, err)
		}
	}
	var activeCount, linked int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE id=$1`, activeID).Scan(&activeCount); err != nil || activeCount != 1 {
		t.Fatalf("active job was removed: %d %v", activeCount, err)
	}
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM roblox_accounts WHERE id=$1 AND phase2_job_id IS NULL AND phase3_job_id IS NULL`, robloxID).Scan(&linked); err != nil || linked != 1 {
		t.Fatalf("removed job links stayed on the Roblox account: %d %v", linked, err)
	}
}

func TestCleanDoneJobsMultipleBatches(t *testing.T) {
	st := testStore(t)
	server := httptest.NewServer(httpapi.New(st, nil, nil))
	defer server.Close()
	ctx := context.Background()
	activeID := uuid.New()
	if _, err := st.DB.Exec(ctx, `INSERT INTO jobs(id,type,state,payload) VALUES($1,'phase1','running','{}')`, activeID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO jobs(id,type,state,payload)
		SELECT gen_random_uuid(),'phase1','failed','{}' FROM generate_series(1, 1105)`); err != nil {
		t.Fatal(err)
	}
	var cleaned struct {
		Cleaned int64 `json:"cleaned"`
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs/clean-done", map[string]any{}, &cleaned); code != http.StatusOK || cleaned.Cleaned != 1105 {
		t.Fatalf("clean done jobs batches: %d %#v", code, cleaned)
	}
	var doneCount, activeCount int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE state='failed'`).Scan(&doneCount); err != nil || doneCount != 0 {
		t.Fatalf("failed jobs remained after batched cleanup: %d %v", doneCount, err)
	}
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE id=$1`, activeID).Scan(&activeCount); err != nil || activeCount != 1 {
		t.Fatalf("active job was removed by batched cleanup: %d %v", activeCount, err)
	}
}

func TestCancelAllJobs(t *testing.T) {
	st := testStore(t)
	hub := runnerhub.New()
	ws := runnerhub.NewService(st, hub)
	server := httptest.NewServer(httpapi.New(st, hub, ws))
	defer server.Close()
	ctx := context.Background()
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "cancel-runner", "linux", "dev", 4, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `UPDATE runners SET active_slots=2 WHERE id=$1`, runnerID); err != nil {
		t.Fatal(err)
	}
	queuedID, runningID, doneID, attemptID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if _, err := st.DB.Exec(ctx, `INSERT INTO jobs(id,type,state,payload) VALUES
		($1,'phase2','queued','{}'),
		($2,'phase1','running','{}'),
		($3,'phase1','succeeded','{}')`, queuedID, runningID, doneID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `UPDATE jobs SET runner_id=$2,active_attempt_id=$3,attempt_number=1,started_at=now(),lease_expires_at=now()+interval '5 minutes' WHERE id=$1`, runningID, runnerID, attemptID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO job_attempts(id,job_id,runner_id,number,state) VALUES($1,$2,$3,1,'running')`, attemptID, runningID, runnerID); err != nil {
		t.Fatal(err)
	}
	var canceled struct {
		Canceled int `json:"canceled"`
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs/cancel-all", map[string]any{}, &canceled); code != http.StatusOK || canceled.Canceled != 2 {
		t.Fatalf("cancel all jobs: %d %#v", code, canceled)
	}
	var queuedState, runningState, doneState, attemptState string
	var queuedCanceled, queuedFinished bool
	if err := st.DB.QueryRow(ctx, `SELECT state,cancel_requested,finished_at IS NOT NULL FROM jobs WHERE id=$1`, queuedID).Scan(&queuedState, &queuedCanceled, &queuedFinished); err != nil || queuedState != "canceled" || !queuedCanceled || !queuedFinished {
		t.Fatalf("queued job after cancel all: %s %v %v %v", queuedState, queuedCanceled, queuedFinished, err)
	}
	var activeAttempt *uuid.UUID
	if err := st.DB.QueryRow(ctx, `SELECT state,active_attempt_id,finished_at IS NOT NULL FROM jobs WHERE id=$1`, runningID).Scan(&runningState, &activeAttempt, &queuedFinished); err != nil || runningState != "canceled" || activeAttempt != nil || !queuedFinished {
		t.Fatalf("running job after cancel all: %s %v %v %v", runningState, activeAttempt, queuedFinished, err)
	}
	if err := st.DB.QueryRow(ctx, `SELECT state FROM job_attempts WHERE id=$1`, attemptID).Scan(&attemptState); err != nil || attemptState != "canceled" {
		t.Fatalf("attempt after cancel all: %s %v", attemptState, err)
	}
	if err := st.DB.QueryRow(ctx, `SELECT state FROM jobs WHERE id=$1`, doneID).Scan(&doneState); err != nil || doneState != "succeeded" {
		t.Fatalf("done job changed by cancel all: %s %v", doneState, err)
	}
	var activeSlots int
	if err := st.DB.QueryRow(ctx, `SELECT active_slots FROM runners WHERE id=$1`, runnerID).Scan(&activeSlots); err != nil || activeSlots != 1 {
		t.Fatalf("runner active slots after cancel all: %d %v", activeSlots, err)
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs/cancel-all", map[string]any{}, &canceled); code != http.StatusOK || canceled.Canceled != 0 {
		t.Fatalf("second cancel all jobs: %d %#v", code, canceled)
	}
}

func TestGooglePageCursorAndSummary(t *testing.T) {
	st := testStore(t)
	server := httptest.NewServer(httpapi.New(st, nil, nil))
	defer server.Close()
	ctx := context.Background()
	for i, email := range []string{"newest@example.test", "middle@example.test", "oldest@example.test"} {
		if _, err := st.DB.Exec(ctx, `INSERT INTO google_accounts(id,email,password,login_url,state,created_at,updated_at)
			VALUES($1,$2,'pw','https://example.test/login','available', now()-($3 * interval '1 day'), now()-($3 * interval '1 day'))`,
			uuid.New(), email, i); err != nil {
			t.Fatal(err)
		}
	}
	type page struct {
		Items      []map[string]any `json:"items"`
		NextCursor string           `json:"next_cursor"`
	}
	readPage := func(path string) page {
		t.Helper()
		resp, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out page
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
			t.Fatalf("bad page %s: %d", path, resp.StatusCode)
		}
		return out
	}
	first := readPage("/api/v1/google-accounts?limit=2")
	if len(first.Items) != 2 || first.Items[0]["email"] != "newest@example.test" || first.Items[1]["email"] != "middle@example.test" || first.NextCursor == "" {
		t.Fatalf("unexpected first page: %#v", first)
	}
	if _, leaked := first.Items[0]["password"]; leaked {
		t.Fatal("password leaked in Google list")
	}
	second := readPage("/api/v1/google-accounts?limit=2&before=" + url.QueryEscape(first.NextCursor))
	if len(second.Items) != 1 || second.Items[0]["email"] != "oldest@example.test" || second.NextCursor != "" {
		t.Fatalf("unexpected second page: %#v", second)
	}
	resp, err := http.Get(server.URL + "/api/v1/google-accounts/summary")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var summary struct {
		Total       int64 `json:"total"`
		Available   int64 `json:"available"`
		Phase1Ready int64 `json:"phase1_ready"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&summary) != nil ||
		summary.Total != 3 || summary.Available != 3 || summary.Phase1Ready != 0 {
		t.Fatalf("unexpected summary: %#v", summary)
	}
}

func TestLoopAPIBindsReusesAndReleasesAccounts(t *testing.T) {
	st := testStore(t)
	handler := httpapi.New(st, nil, nil)
	server := httptest.NewServer(handler)
	defer server.Close()

	if code := postJSON(t, server.URL+"/api/v1/proxies", map[string]any{"scheme": "http", "host": "loop-api.test", "port": 8080}, nil); code != http.StatusCreated {
		t.Fatalf("create proxy status %d", code)
	}
	for _, email := range []string{"loopapi1@example.test", "loopapi2@example.test"} {
		if code := postJSON(t, server.URL+"/api/v1/google-accounts", map[string]any{"email": email, "password": "pw", "login_url": "https://example.test/login"}, nil); code != http.StatusCreated {
			t.Fatalf("create google status %d", code)
		}
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs", map[string]any{"type": "phase1_phase2", "count": 1}, nil); code != http.StatusBadRequest {
		t.Fatalf("phase1_phase2 should only be created by Looping, got %d", code)
	}
	var loop map[string]any
	if code := postJSON(t, server.URL+"/api/v1/loops", map[string]any{"job_count": 2}, &loop); code != http.StatusCreated {
		t.Fatalf("create loop status %d", code)
	}
	if loop["interval_minutes"].(float64) != 30 || loop["job_count"].(float64) != 2 || loop["stopped_at"] != nil {
		t.Fatalf("unexpected loop: %#v", loop)
	}
	loopID := loop["id"].(string)
	resp, err := http.Get(server.URL + "/api/v1/loops")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(listed.Items) != 1 || listed.Items[0]["id"] != loopID {
		t.Fatalf("unexpected loop list: %#v", listed.Items)
	}
	if code := postJSON(t, server.URL+"/api/v1/loops/"+loopID+"/stop", map[string]any{}, nil); code != http.StatusNoContent {
		t.Fatalf("stop loop status %d", code)
	}
	if code := postJSON(t, server.URL+"/api/v1/loops/"+loopID+"/stop", map[string]any{}, nil); code != http.StatusNoContent {
		t.Fatalf("stopping an already stopped loop should be idempotent, got %d", code)
	}
	var summary map[string]any
	respSummary, err := http.Get(server.URL + "/api/v1/google-accounts/summary")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(respSummary.Body).Decode(&summary); err != nil {
		respSummary.Body.Close()
		t.Fatal(err)
	}
	respSummary.Body.Close()
	if respSummary.StatusCode != 200 || summary["available"].(float64) != 2 {
		t.Fatalf("stopped loop did not release its accounts: %#v", summary)
	}
}

func TestBatchJobAPIAndRobloxImportExport(t *testing.T) {
	st := testStore(t)
	handler := httpapi.New(st, nil, nil)
	server := httptest.NewServer(handler)
	defer server.Close()

	var createdProxy map[string]any
	if code := postJSON(t, server.URL+"/api/v1/proxies", map[string]any{"scheme": "http", "host": "batch.test", "port": 8080}, &createdProxy); code != http.StatusCreated {
		t.Fatalf("create proxy status %d", code)
	}
	for _, email := range []string{"batch1@example.test", "batch2@example.test"} {
		if code := postJSON(t, server.URL+"/api/v1/google-accounts", map[string]any{"email": email, "password": "pw", "login_url": "https://example.test/login"}, nil); code != http.StatusCreated {
			t.Fatalf("create google status %d", code)
		}
	}
	var batch map[string]any
	if code := postJSON(t, server.URL+"/api/v1/jobs", map[string]any{"type": "phase1_phase2_phase3_harvest", "count": 5}, &batch); code != http.StatusCreated {
		t.Fatalf("create batch status %d", code)
	}
	if batch["requested"].(float64) != 5 || batch["created"].(float64) != 2 || len(batch["job_ids"].([]any)) != 2 {
		t.Fatalf("unexpected batch response: %#v", batch)
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs", map[string]any{"type": "phase1_phase2_harvest", "count": 2}, &batch); code != http.StatusCreated {
		t.Fatalf("create empty batch status %d", code)
	}
	if batch["created"].(float64) != 0 {
		t.Fatalf("expected no jobs when inventory is empty: %#v", batch)
	}
	if code := postJSON(t, server.URL+"/api/v1/jobs", map[string]any{"type": "phase1_phase2_harvest", "count": 0}, &batch); code != http.StatusCreated {
		t.Fatalf("count 0 should default to 1, got %d", code)
	}

	persistentImport := map[string]any{"text": "first:matkhau:cookie-one\nsecond:matkhau:cookie-two", "state": "persistent"}
	var imported map[string]any
	if code := postJSON(t, server.URL+"/api/v1/roblox-accounts/import", persistentImport, &imported); code != http.StatusCreated || imported["imported"].(float64) != 2 {
		t.Fatalf("persistent import failed: %d %#v", code, imported)
	}
	harvestedImport := map[string]any{"text": "third:matkhau:cookie-three"}
	if code := postJSON(t, server.URL+"/api/v1/roblox-accounts/import", harvestedImport, &imported); code != http.StatusCreated || imported["imported"].(float64) != 1 {
		t.Fatalf("default harvested import failed: %d %#v", code, imported)
	}
	resp, err := http.Get(server.URL + "/api/v1/roblox-accounts/export?state=persistent")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "first:matkhau:cookie-one") || strings.Contains(string(body), "third:matkhau:cookie-three") {
		t.Fatalf("persistent export wrong: %d %q", resp.StatusCode, string(body))
	}
	resp2, err := http.Get(server.URL + "/api/v1/roblox-accounts/export")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	body2, _ := io.ReadAll(resp2.Body)
	if resp2.StatusCode != 200 || !strings.Contains(string(body2), "third:matkhau:cookie-three") || strings.Contains(string(body2), "cookie-one") {
		t.Fatalf("harvested export wrong: %d %q", resp2.StatusCode, string(body2))
	}
	resp3, err := http.Get(server.URL + "/api/v1/roblox-accounts?state=persistent")
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.NewDecoder(resp3.Body).Decode(&listed); err != nil || len(listed.Items) != 2 {
		t.Fatalf("persistent list wrong: %#v %v", listed, err)
	}
	resp4, err := http.Get(server.URL + "/api/v1/roblox-accounts/summary")
	if err != nil {
		t.Fatal(err)
	}
	defer resp4.Body.Close()
	var robloxSummary struct {
		Total      int64 `json:"total"`
		Persistent int64 `json:"persistent"`
		Harvested  int64 `json:"harvested"`
		Available  int64 `json:"available"`
	}
	if resp4.StatusCode != 200 || json.NewDecoder(resp4.Body).Decode(&robloxSummary) != nil ||
		robloxSummary.Total != 3 || robloxSummary.Persistent != 2 ||
		robloxSummary.Harvested != 1 || robloxSummary.Available != 2 {
		t.Fatalf("unexpected roblox summary: %#v", robloxSummary)
	}
}

func TestEmptyProxiesArchivesActiveOnly(t *testing.T) {
	st := testStore(t)
	server := httptest.NewServer(httpapi.New(st, nil, nil))
	defer server.Close()
	ctx := context.Background()

	for _, host := range []string{"a.example.test", "b.example.test", "c.example.test"} {
		if code := postJSON(t, server.URL+"/api/v1/proxies", map[string]any{"scheme": "http", "host": host, "port": 8080, "enabled": true}, nil); code != http.StatusCreated {
			t.Fatalf("create proxy %s: %d", host, code)
		}
	}
	var archivedID uuid.UUID
	if err := st.DB.QueryRow(ctx, `SELECT id FROM proxies WHERE host='c.example.test'`).Scan(&archivedID); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveProxy(ctx, archivedID, false); err != nil {
		t.Fatal(err)
	}

	var emptied struct {
		Archived int64 `json:"archived"`
	}
	if code := postJSON(t, server.URL+"/api/v1/proxies/empty", map[string]any{}, &emptied); code != http.StatusOK || emptied.Archived != 2 {
		t.Fatalf("empty proxies: %d %#v", code, emptied)
	}
	var active, archived int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE deleted_at IS NULL), count(*) FILTER (WHERE deleted_at IS NOT NULL) FROM proxies`).Scan(&active, &archived); err != nil {
		t.Fatal(err)
	}
	if active != 0 || archived != 3 {
		t.Fatalf("proxy counts after empty: active=%d archived=%d", active, archived)
	}
	if code := postJSON(t, server.URL+"/api/v1/proxies/import", map[string]any{"text": "new.example.test:8080", "default_scheme": "http"}, nil); code != http.StatusCreated {
		t.Fatalf("import after empty: %d", code)
	}
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE deleted_at IS NULL) FROM proxies`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("new proxy was not active after empty: %d", active)
	}
}

func TestEmptyGoogleArchivesActiveOnly(t *testing.T) {
	st := testStore(t)
	server := httptest.NewServer(httpapi.New(st, nil, nil))
	defer server.Close()
	ctx := context.Background()

	for _, email := range []string{"a@example.test", "b@example.test", "c@example.test"} {
		if code := postJSON(t, server.URL+"/api/v1/google-accounts", map[string]any{"email": email, "password": "pw", "login_url": "https://accounts.google.com/"}, nil); code != http.StatusCreated {
			t.Fatalf("create google %s: %d", email, code)
		}
	}
	var archivedID uuid.UUID
	if err := st.DB.QueryRow(ctx, `SELECT id FROM google_accounts WHERE email='c@example.test'`).Scan(&archivedID); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveGoogle(ctx, archivedID, false); err != nil {
		t.Fatal(err)
	}

	var emptied struct {
		Archived int64 `json:"archived"`
	}
	if code := postJSON(t, server.URL+"/api/v1/google-accounts/empty", map[string]any{}, &emptied); code != http.StatusOK || emptied.Archived != 2 {
		t.Fatalf("empty google accounts: %d %#v", code, emptied)
	}
	var active, archived int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE deleted_at IS NULL), count(*) FILTER (WHERE deleted_at IS NOT NULL) FROM google_accounts`).Scan(&active, &archived); err != nil {
		t.Fatal(err)
	}
	if active != 0 || archived != 3 {
		t.Fatalf("google counts after empty: active=%d archived=%d", active, archived)
	}
	if code := postJSON(t, server.URL+"/api/v1/google-accounts/import", map[string]any{"text": "new@example.test|pw|https://accounts.google.com/"}, nil); code != http.StatusCreated {
		t.Fatalf("import after empty: %d", code)
	}
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE deleted_at IS NULL) FROM google_accounts`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("new google account was not active after empty: %d", active)
	}
}

func TestBulkEditingAndClearDisconnectedRunners(t *testing.T) {
	st := testStore(t)
	server := httptest.NewServer(httpapi.New(st, nil, nil))
	defer server.Close()
	ctx := context.Background()

	type bulkResponse struct {
		Applied int `json:"applied"`
		Invalid int `json:"invalid"`
		Errors  []struct {
			Line    int    `json:"line"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	postText := func(path, body string, out any) int {
		t.Helper()
		resp, err := http.Post(server.URL+path, "text/plain", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode
	}
	getText := func(path string) string {
		t.Helper()
		resp, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned %d: %v %s", path, resp.StatusCode, err, body)
		}
		return string(body)
	}

	var google bulkResponse
	code := postText("/api/v1/google-accounts/bulk",
		"bulk-google@example.test|pw-one|https://example.test/login\nfresh-google@example.test|pw-two|https://example.test/login\nnot-an-account", &google)
	if code != http.StatusOK || google.Applied != 2 || google.Invalid != 1 || len(google.Errors) != 1 || google.Errors[0].Line != 3 {
		t.Fatalf("google bulk create wrong: %d %#v", code, google)
	}
	if _, err := st.DB.Exec(ctx, `UPDATE google_accounts SET state='disabled' WHERE normalized_email='bulk-google@example.test'`); err != nil {
		t.Fatal(err)
	}
	google = bulkResponse{}
	if code := postText("/api/v1/google-accounts/bulk", "bulk-google@example.test|pw-new|https://example.test/new", &google); code != http.StatusOK || google.Applied != 1 || google.Invalid != 0 {
		t.Fatalf("google bulk update wrong: %d %#v", code, google)
	}
	var googleState, googlePassword, googleLogin string
	if err := st.DB.QueryRow(ctx, `SELECT state,password,login_url FROM google_accounts WHERE normalized_email='bulk-google@example.test'`).Scan(&googleState, &googlePassword, &googleLogin); err != nil {
		t.Fatal(err)
	}
	if googleState != "disabled" || googlePassword != "pw-new" || googleLogin != "https://example.test/new" {
		t.Fatalf("google bulk update did not preserve state: %s %s %s", googleState, googlePassword, googleLogin)
	}
	googleBody := getText("/api/v1/google-accounts/bulk")
	if !strings.Contains(googleBody, "bulk-google@example.test|pw-new|https://example.test/new") || !strings.Contains(googleBody, "fresh-google@example.test|pw-two|https://example.test/login") {
		t.Fatalf("google bulk export wrong: %q", googleBody)
	}

	if code := postJSON(t, server.URL+"/api/v1/proxies", map[string]any{"scheme": "http", "host": "proxy.example.test", "port": 8080, "username": "alice", "password": "old", "enabled": true}, nil); code != http.StatusCreated {
		t.Fatalf("create proxy status %d", code)
	}
	if _, err := st.DB.Exec(ctx, `UPDATE proxies SET enabled=false WHERE host='proxy.example.test'`); err != nil {
		t.Fatal(err)
	}
	var proxies bulkResponse
	code = postText("/api/v1/proxies/bulk?default_scheme=http&mode=upsert",
		"http://alice:newpass@proxy.example.test:8080\nsocks5://bob:secret@proxy2.example.test:1080", &proxies)
	if code != http.StatusOK || proxies.Applied != 2 || proxies.Invalid != 0 {
		t.Fatalf("proxy bulk wrong: %d %#v", code, proxies)
	}
	var proxyPassword string
	var proxyEnabled bool
	if err := st.DB.QueryRow(ctx, `SELECT password,enabled FROM proxies WHERE host='proxy.example.test'`).Scan(&proxyPassword, &proxyEnabled); err != nil {
		t.Fatal(err)
	}
	if proxyPassword != "newpass" || proxyEnabled {
		t.Fatalf("proxy bulk update did not preserve enabled state: %q %v", proxyPassword, proxyEnabled)
	}
	proxyBody := getText("/api/v1/proxies/bulk")
	if !strings.Contains(proxyBody, "http://alice:newpass@proxy.example.test:8080") || !strings.Contains(proxyBody, "socks5://bob:secret@proxy2.example.test:1080") {
		t.Fatalf("proxy bulk export wrong: %q", proxyBody)
	}
	var duplicates bulkResponse
	code = postText("/api/v1/proxies/bulk",
		"rotate.example.test:8080\nrotate.example.test:8080\nrotate.example.test:8080", &duplicates)
	if code != http.StatusOK || duplicates.Applied != 3 || duplicates.Invalid != 0 {
		t.Fatalf("proxy duplicate add wrong: %d %#v", code, duplicates)
	}
	var rotateCount int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM proxies WHERE host='rotate.example.test'`).Scan(&rotateCount); err != nil || rotateCount != 3 {
		t.Fatalf("proxy duplicate add stored %d rows: %v", rotateCount, err)
	}

	if code := postJSON(t, server.URL+"/api/v1/roblox-accounts/import", map[string]any{"text": "persist-one:matkhau:old-cookie", "state": "persistent"}, nil); code != http.StatusCreated {
		t.Fatalf("create roblox status %d", code)
	}
	var roblox bulkResponse
	code = postText("/api/v1/roblox-accounts/bulk?state=harvested",
		"persist-one:matkhau:new-cookie\nfresh-one:matkhau:harvest-cookie", &roblox)
	if code != http.StatusOK || roblox.Applied != 2 || roblox.Invalid != 0 {
		t.Fatalf("roblox bulk wrong: %d %#v", code, roblox)
	}
	var persistState, persistCookie string
	if err := st.DB.QueryRow(ctx, `SELECT state,cookie FROM roblox_accounts WHERE username='persist-one'`).Scan(&persistState, &persistCookie); err != nil {
		t.Fatal(err)
	}
	if persistState != "persistent" || persistCookie != "new-cookie" {
		t.Fatalf("roblox bulk update did not preserve state: %s %s", persistState, persistCookie)
	}
	var freshState string
	if err := st.DB.QueryRow(ctx, `SELECT state FROM roblox_accounts WHERE username='fresh-one'`).Scan(&freshState); err != nil {
		t.Fatal(err)
	}
	if freshState != "harvested" {
		t.Fatalf("new roblox account has wrong state: %s", freshState)
	}
	robloxBody := getText("/api/v1/roblox-accounts/bulk")
	if !strings.Contains(robloxBody, "persist-one:matkhau:new-cookie") || !strings.Contains(robloxBody, "fresh-one:matkhau:harvest-cookie") {
		t.Fatalf("roblox bulk export wrong: %q", robloxBody)
	}
	harvestedBody := getText("/api/v1/roblox-accounts/bulk?state=harvested")
	if !strings.Contains(harvestedBody, "fresh-one:matkhau:harvest-cookie") || strings.Contains(harvestedBody, "persist-one:matkhau:new-cookie") {
		t.Fatalf("harvested roblox export wrong: %q", harvestedBody)
	}
	consistentBody := getText("/api/v1/roblox-accounts/bulk?state=persistent")
	if !strings.Contains(consistentBody, "persist-one:matkhau:new-cookie") || strings.Contains(consistentBody, "fresh-one:matkhau:harvest-cookie") {
		t.Fatalf("consistent roblox export wrong: %q", consistentBody)
	}
	downloadedBody := getText("/api/v1/roblox-accounts/bulk?state=harvested&archive=true")
	if !strings.Contains(downloadedBody, "fresh-one:matkhau:harvest-cookie") || strings.Contains(downloadedBody, "persist-one:matkhau:new-cookie") {
		t.Fatalf("download roblox export wrong: %q", downloadedBody)
	}
	if active := getText("/api/v1/roblox-accounts/bulk?state=harvested"); strings.TrimSpace(active) != "" {
		t.Fatalf("downloaded roblox row was not archived: %q", active)
	}
	archivedBody := getText("/api/v1/roblox-accounts/bulk?archived=true")
	if !strings.Contains(archivedBody, "fresh-one:matkhau:harvest-cookie") || strings.Contains(archivedBody, "persist-one:matkhau:new-cookie") {
		t.Fatalf("archived roblox export wrong: %q", archivedBody)
	}
	if active := getText("/api/v1/roblox-accounts/bulk?state=persistent"); !strings.Contains(active, "persist-one:matkhau:new-cookie") || strings.Contains(active, "fresh-one:matkhau:harvest-cookie") {
		t.Fatalf("consistent roblox row was archived with harvested: %q", active)
	}
	var cleanedCookies struct {
		Cleaned int64 `json:"cleaned"`
	}
	if code := postJSON(t, server.URL+"/api/v1/roblox-accounts/clean-cookies", map[string]any{}, &cleanedCookies); code != http.StatusOK || cleanedCookies.Cleaned != 1 {
		t.Fatalf("clean archived cookies: %d %#v", code, cleanedCookies)
	}
	archivedBody = getText("/api/v1/roblox-accounts/bulk?archived=true")
	if strings.TrimSpace(archivedBody) != "fresh-one::" {
		t.Fatalf("archived cookie and password were not cleaned: %q", archivedBody)
	}
	if active := getText("/api/v1/roblox-accounts/bulk?state=persistent"); !strings.Contains(active, "persist-one:matkhau:new-cookie") {
		t.Fatalf("active account cookie was cleaned: %q", active)
	}

	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "bulk-runner", "windows", "dev", 1, nil); err != nil {
		t.Fatal(err)
	}
	st.RunnerDisconnected(ctx, runnerID)
	var cleared struct {
		Cleared int64 `json:"cleared"`
	}
	if code := postJSON(t, server.URL+"/api/v1/runners/clear-disconnected", map[string]any{}, &cleared); code != http.StatusOK || cleared.Cleared != 1 {
		t.Fatalf("clear disconnected wrong: %d %#v", code, cleared)
	}
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	resp, err := http.Get(server.URL + "/api/v1/runners")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("list runners after clear wrong: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	if len(listed.Items) != 0 {
		t.Fatalf("disconnected runner still listed: %#v", listed.Items)
	}
	if err := st.RunnerHello(ctx, runnerID, "bulk-runner", "windows", "dev", 1, nil); err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(server.URL + "/api/v1/runners")
	if err != nil {
		t.Fatal(err)
	}
	listed.Items = nil
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("list runners after reconnect wrong: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	if len(listed.Items) != 1 {
		t.Fatalf("reconnected runner not listed: %#v", listed.Items)
	}
}

func TestRunnerHTTPAndWebSocketFlow(t *testing.T) {
	st := testStore(t)
	hub := runnerhub.New()
	ws := runnerhub.NewService(st, hub)
	server := httptest.NewServer(httpapi.New(st, hub, ws))
	defer server.Close()

	runnerID := uuid.New()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/runner?runner_id="+runnerID.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hello, _ := json.Marshal(map[string]any{"name": "integration-runner", "os": "linux", "app_version": "dev", "slot_limit": 1, "capabilities": []string{"virtual_display"}})
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: hello})
	if welcome := readEnvelope(t, conn); welcome.Type != "runner.welcome" {
		t.Fatalf("expected runner.welcome, got %#v", welcome)
	}

	var createdProxy map[string]any
	if code := postJSON(t, server.URL+"/api/v1/proxies", map[string]any{"scheme": "http", "host": "proxy.test", "port": 8080}, &createdProxy); code != http.StatusCreated {
		t.Fatalf("create proxy status %d", code)
	}
	var createdGoogle map[string]any
	if code := postJSON(t, server.URL+"/api/v1/google-accounts", map[string]any{"email": "flow@example.test", "password": "pw", "login_url": "https://example.test/login"}, &createdGoogle); code != http.StatusCreated {
		t.Fatalf("create google status %d", code)
	}
	googleID := createdGoogle["id"].(string)
	var phase1 map[string]any
	if code := postJSON(t, server.URL+"/api/v1/jobs", map[string]any{"type": "phase1", "google_account_id": googleID}, &phase1); code != http.StatusCreated {
		t.Fatalf("create phase1 status %d", code)
	}
	phase1ID := phase1["job_ids"].([]any)[0].(string)
	if phase1["created"].(float64) != 1 {
		t.Fatalf("unexpected phase1 batch response: %#v", phase1)
	}
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.ready", MessageID: "ready1"})
	assignment := readEnvelope(t, conn)
	if assignment.Type != "job.assign" || assignment.JobID.String() != phase1ID {
		t.Fatalf("unexpected phase1 assignment: %#v", assignment)
	}
	var work struct {
		Job  map[string]any `json:"job"`
		Work map[string]any `json:"work"`
	}
	if err := json.Unmarshal(assignment.Payload, &work); err != nil {
		t.Fatal(err)
	}
	if work.Work["google_account"] == nil || work.Work["proxy"] == nil || work.Work["roblox_account"] != nil {
		t.Fatalf("phase1 payload is not job scoped: %#v", work.Work)
	}
	attemptID := assignment.AttemptID
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.ack", MessageID: "ack1", JobID: assignment.JobID, AttemptID: attemptID})
	result1, _ := json.Marshal(map[string]any{"outcome": "succeeded", "workspace_ref": "workspaces/flow"})
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.result", MessageID: "result1", JobID: assignment.JobID, AttemptID: attemptID, Payload: result1})
	ack := readEnvelope(t, conn)
	if ack.Type != "job.ack_result" {
		t.Fatalf("expected job.ack_result, got %#v", ack)
	}

	var phase2 map[string]any
	if code := postJSON(t, server.URL+"/api/v1/jobs", map[string]any{"type": "phase2", "google_account_id": googleID}, &phase2); code != http.StatusCreated {
		t.Fatalf("create phase2 status %d", code)
	}
	phase2ID := phase2["job_ids"].([]any)[0].(string)
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.ready", MessageID: "ready2"})
	assignment2 := readEnvelope(t, conn)
	if assignment2.Type != "job.assign" || assignment2.JobID.String() != phase2ID {
		t.Fatalf("unexpected phase2 assignment: %#v", assignment2)
	}
	var work2 struct {
		Work map[string]any `json:"work"`
	}
	if err := json.Unmarshal(assignment2.Payload, &work2); err != nil {
		t.Fatal(err)
	}
	if work2.Work["workspace_ref"] != "workspaces/flow" || work2.Work["google_account"] != nil || work2.Work["roblox_account"] != nil {
		t.Fatalf("phase2 payload is not job scoped: %#v", work2.Work)
	}
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.ack", MessageID: "ack2", JobID: assignment2.JobID, AttemptID: assignment2.AttemptID})
	result2, _ := json.Marshal(map[string]any{"outcome": "succeeded", "roblox_cookie": "flow-cookie"})
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.result", MessageID: "result2", JobID: assignment2.JobID, AttemptID: assignment2.AttemptID, Payload: result2})
	if ack := readEnvelope(t, conn); ack.Type != "job.ack_result" {
		t.Fatalf("expected phase2 job.ack_result, got %#v", ack)
	}

	resp, err := http.Get(server.URL + "/api/v1/roblox-accounts?state=persistent")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 1 || listed.Items[0]["state"] != "persistent" || listed.Items[0]["cookie"] != nil {
		t.Fatalf("persistent account was not stored through the API: %#v", listed.Items)
	}
}
