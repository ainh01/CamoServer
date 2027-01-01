package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"camoucat.local/server/internal/httpapi"
	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/runnerhub"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

type p3Env struct {
	store    *phase3.Store
	main     *store.Store
	mainURL  string
	phaseURL string
}

func newPhase3(t *testing.T) p3Env {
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
	name := "p3_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close()
	})
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + name
	st, err := store.OpenDSN(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p3, err := phase3.NewStore(st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if err := p3.SetQueuePaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `INSERT INTO phase3.runners(id,name,state,slot_limit,connected) VALUES($1,'capacity-runner','ready',10,true)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	mainHub, phase3Hub := runnerhub.New(), runnerhub.New()
	main := httptest.NewServer(httpapi.New(st, mainHub, runnerhub.NewService(st, mainHub)))
	t.Cleanup(main.Close)
	phase := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v3/") {
			httpapi.Phase3Routes(p3, phase3Hub).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(phase.Close)
	return p3Env{store: p3, main: st, mainURL: main.URL, phaseURL: phase.URL}
}

func p3Request(t *testing.T, method, target string, body any) (int, string) {
	t.Helper()
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, target, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(out)
}

func p3JSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func p3Cookie(uid, uname string) string {
	raw := append([]byte("x uname\x08"+uname+" uid\x07"+uid+" "), bytes.Repeat([]byte("a"), 40)...)
	return "_|WARNING:" + base64.RawStdEncoding.EncodeToString(raw)
}

func p3Create(t *testing.T, env p3Env, text string, maxAttempts int) (int, string) {
	t.Helper()
	return p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{"text": text, "max_attempts": maxAttempts})
}

func p3Job(t *testing.T, env p3Env, id string) map[string]any {
	t.Helper()
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("get job status %d: %s", code, body)
	}
	var job map[string]any
	if err := json.Unmarshal([]byte(body), &job); err != nil {
		t.Fatal(err)
	}
	return job
}

func p3Queued(t *testing.T, env p3Env) []map[string]any {
	t.Helper()
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs?state=queued&limit=1000", nil)
	if code != http.StatusOK {
		t.Fatalf("list queued: %d %s", code, body)
	}
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal(err)
	}
	return listed.Items
}

func p3Dial(t *testing.T, base, path string, name string, slots int) (*websocket.Conn, uuid.UUID) {
	return p3DialCapabilities(t, base, path, name, slots, []string{})
}

func p3DialCapabilities(t *testing.T, base, path string, name string, slots int, capabilities []string) (*websocket.Conn, uuid.UUID) {
	t.Helper()
	runnerID := uuid.New()
	wsURL := "ws" + strings.TrimPrefix(base, "http") + path + "?runner_id=" + runnerID.String()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: p3JSON(map[string]any{"name": name, "os": "windows", "app_version": "dev", "slot_limit": slots, "capabilities": capabilities})})
	if welcome := readEnvelope(t, conn); welcome.Type != "runner.welcome" {
		t.Fatalf("expected runner.welcome, got %#v", welcome)
	}
	return conn, runnerID
}

func p3Ready(t *testing.T, conn *websocket.Conn) runnerhub.Envelope {
	t.Helper()
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.ready", MessageID: uuid.NewString()})
	return readEnvelope(t, conn)
}

func p3Result(t *testing.T, conn *websocket.Conn, msg runnerhub.Envelope, result map[string]any) runnerhub.Envelope {
	t.Helper()
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.result", MessageID: uuid.NewString(), JobID: msg.JobID, AttemptID: msg.AttemptID, Payload: p3JSON(result)})
	return readEnvelope(t, conn)
}

func p3Work(t *testing.T, msg runnerhub.Envelope) (map[string]any, map[string]any, map[string]any) {
	t.Helper()
	if msg.Type != "job.assign" {
		t.Fatalf("expected job.assign, got %#v", msg)
	}
	var payload struct {
		Job  map[string]any `json:"job"`
		Work map[string]any `json:"work"`
	}
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	account, _ := payload.Work["roblox_account"].(map[string]any)
	if account == nil {
		t.Fatalf("assignment has no roblox account: %#v", payload.Work)
	}
	return payload.Job, account, payload.Work
}

func TestPhase3ImportCopyAndExport(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	consistentCookie := p3Cookie("111111111", "consistent")

	for _, row := range []struct {
		username string
		cookie   string
		state    string
		deleted  bool
	}{
		{"", consistentCookie, "persistent", false},
		{"doneuser", "main_cookie_harvested", "harvested", false},
		{"", "main_cookie_archived", "persistent", true},
	} {
		_, err := env.store.DB.Exec(ctx, `INSERT INTO roblox_accounts(id,username,cookie,state,deleted_at) VALUES($1,NULLIF($2,''),$3,$4,CASE WHEN $5 THEN now() END)`, uuid.New(), row.username, row.cookie, row.state, row.deleted)
		if err != nil {
			t.Fatal(err)
		}
	}
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"finish_acc": true})
	if code != http.StatusCreated || !strings.Contains(body, `"copied":1`) {
		t.Fatalf("copy-consistent: %d %s", code, body)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil); code != http.StatusCreated || !strings.Contains(body, `"copied":0`) {
		t.Fatalf("second copy-consistent should copy nothing: %d %s", code, body)
	}
	var state string
	var phase3JobID *uuid.UUID
	var deletedAt *time.Time
	if err := env.store.DB.QueryRow(ctx, `SELECT state,phase3_job_id,deleted_at FROM roblox_accounts WHERE cookie=$1`, consistentCookie).Scan(&state, &phase3JobID, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "persistent" || phase3JobID != nil || deletedAt == nil {
		t.Fatalf("copied account should be archived and hidden from consistent: state=%s phase3_job_id=%v deleted_at=%v", state, phase3JobID, deletedAt)
	}
	if code, body = p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":0`) {
		t.Fatalf("copied account still counted as consistent: %d %s", code, body)
	}

	code, body = p3Create(t, env, "user1:pass1:cookie_active\nuser2:pass2:cookie_two\ndup:pass:cookie_active\ngarbage\na:b\nuser3:pass3:cookie_three\r\n", 2)
	if code != http.StatusCreated {
		t.Fatalf("create jobs: %d %s", code, body)
	}
	var created struct {
		Inserted   int `json:"inserted"`
		Duplicates int `json:"duplicates"`
		Invalid    int `json:"invalid"`
		Errors     []struct {
			Line int `json:"line"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	if created.Inserted != 3 || created.Duplicates != 1 || created.Invalid != 2 || len(created.Errors) != 2 || created.Errors[0].Line != 4 || created.Errors[1].Line != 5 {
		t.Fatalf("unexpected import result: %#v", created)
	}
	if code, _ = p3Create(t, env, "", 0); code != http.StatusBadRequest {
		t.Fatalf("invalid max_attempts should 400: %d", code)
	}
	if code, _ = p3Request(t, "POST", env.phaseURL+"/api/v3/unknown", nil); code != http.StatusNotFound {
		t.Fatalf("unknown v3 route should 404: %d", code)
	}

	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs?q=user1", nil)
	if code != http.StatusOK || !strings.Contains(body, `"roblox_username":"user1"`) || strings.Contains(body, "cookie_active") || strings.Contains(body, "pass1") {
		t.Fatalf("list jobs: %d %s", code, body)
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs?state=failed", nil)
	if code != http.StatusOK || !strings.Contains(body, `"items":[]`) {
		t.Fatalf("state filter: %d %s", code, body)
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/summary", nil)
	if code != http.StatusOK || !strings.Contains(body, `"queued":4`) {
		t.Fatalf("summary: %d %s", code, body)
	}

	conn, _ := p3DialCapabilities(t, env.phaseURL, "/api/v3/ws", "phase3-machine", 2, []string{"phase3", "finish_acc"})
	msg := p3Ready(t, conn)
	job, account, work := p3Work(t, msg)
	if account["cookie"] != consistentCookie || account["username"] != "" || account["password"] != "" || work["finish_acc"] != true {
		t.Fatalf("unexpected work payload: %#v", account)
	}
	if job["roblox_account_id"] == nil || job["attempt_number"].(float64) != 1 || job["state"] != "assigned" {
		t.Fatalf("unexpected assigned job: %#v", job)
	}
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.ack", MessageID: "ack", JobID: msg.JobID, AttemptID: msg.AttemptID})
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.event", MessageID: "event", JobID: msg.JobID, AttemptID: msg.AttemptID, Payload: p3JSON(map[string]any{"level": "info", "phase": "phase3", "message": "account registered"})})
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.heartbeat", MessageID: "hb", AttemptID: msg.AttemptID, Payload: p3JSON(map[string]any{"cpu_percent": 12.5, "memory_percent": 40})})
	if ack := readEnvelope(t, conn); ack.Type != "runner.heartbeat_ack" || ack.AttemptID != msg.AttemptID {
		t.Fatalf("expected heartbeat ack, got %#v", ack)
	}

	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded"}); reply.Type != "error" {
		t.Fatalf("incomplete success should be rejected, got %#v", reply)
	}
	if incomplete := p3Job(t, env, msg.JobID.String()); incomplete["state"] != "running" {
		t.Fatalf("incomplete success finalized the job: %#v", incomplete)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "new_user", "password": "new_pass", "roblox_cookie": "rotated_cookie", "verified_uid": "111111111"}); ack.Type != "job.ack_result" {
		t.Fatalf("expected job.ack_result, got %#v", ack)
	}
	finished := p3Job(t, env, msg.JobID.String())
	if finished["state"] != "succeeded" || finished["roblox_username"] != "new_user" {
		t.Fatalf("job not succeeded with username: %#v", finished)
	}
	var harvestedUser, harvestedPass, harvestedCookie, harvestText string
	if err := env.store.DB.QueryRow(ctx, `SELECT username,password,cookie,harvest_text FROM roblox_accounts WHERE id=$1 AND state='harvested' AND deleted_at IS NULL`, job["roblox_account_id"]).Scan(&harvestedUser, &harvestedPass, &harvestedCookie, &harvestText); err != nil {
		t.Fatalf("successful copied job did not turn the account into harvested: %v", err)
	}
	if harvestedUser != "new_user" || harvestedPass != "new_pass" || harvestedCookie != "rotated_cookie" || harvestText != "new_user:new_pass:rotated_cookie" {
		t.Fatalf("harvested account has wrong data: %q %q %q %q", harvestedUser, harvestedPass, harvestedCookie, harvestText)
	}
	if code, body = p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":0`) || !strings.Contains(body, `"harvested":2`) {
		t.Fatalf("harvested account not counted: %d %s", code, body)
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+msg.JobID.String()+"/events", nil)
	if code != http.StatusOK || !strings.Contains(body, "account registered") || !strings.Contains(body, `"phase":"phase3"`) {
		t.Fatalf("events: %d %s", code, body)
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/export", nil)
	if code != http.StatusOK || body != "new_user:new_pass:rotated_cookie\n" {
		t.Fatalf("export: %d %q", code, body)
	}
	if code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/export", nil); code != http.StatusOK || body != "" {
		t.Fatalf("second export should download nothing: %d %q", code, body)
	}
	var archived bool
	if err := env.store.DB.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM roblox_accounts WHERE id=$1`, job["roblox_account_id"]).Scan(&archived); err != nil || !archived {
		t.Fatalf("downloaded copied account should be archived: archived=%v err=%v", archived, err)
	}
	if code, body = p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"harvested":1`) {
		t.Fatalf("downloaded account should leave harvested summary: %d %s", code, body)
	}

	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "failed", "error_code": "x"}); ack.Type != "job.ack_result" {
		t.Fatalf("duplicate result: %#v", ack)
	}
	if p3Job(t, env, msg.JobID.String())["state"] != "succeeded" {
		t.Fatal("duplicate result changed a finished job")
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/runners", nil)
	if code != http.StatusOK || !strings.Contains(body, `"active_slots":0`) || !strings.Contains(body, `"name":"phase3-machine"`) || !strings.Contains(body, `"connected":true`) || !strings.Contains(body, `"slot_limit":2`) {
		t.Fatalf("runners: %d %s", code, body)
	}

	if code, body = p3Create(t, env, "user1:pass1:cookie_active", 3); code != http.StatusCreated || !strings.Contains(body, `"inserted":0`) || !strings.Contains(body, `"duplicates":1`) {
		t.Fatalf("reimport while active: %d %s", code, body)
	}
	if code, body = p3Create(t, env, "user1:pass1:"+consistentCookie, 3); code != http.StatusCreated || !strings.Contains(body, `"inserted":1`) {
		t.Fatalf("reimport after finish: %d %s", code, body)
	}
	if code, _ = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+msg.JobID.String()+"/retry", nil); code != http.StatusConflict {
		t.Fatalf("retrying a succeeded job should conflict: %d", code)
	}
}

func TestPhase3CopyConsistentHealsLegacyAndKeepsFailedArchived(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	legacySucceeded := uuid.New()
	legacyFailed := uuid.New()
	fresh := uuid.New()
	for _, row := range []struct {
		id     uuid.UUID
		cookie string
	}{{legacySucceeded, "legacy_success_cookie"}, {legacyFailed, "legacy_failed_cookie"}, {fresh, "fresh_failure_cookie"}} {
		if _, err := env.store.DB.Exec(ctx, `INSERT INTO roblox_accounts(id,username,cookie,state) VALUES($1,NULL,$2,'persistent')`, row.id, row.cookie); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,roblox_account_id,state,payload,cookie_hash,max_attempts)
		VALUES($1,$2,'succeeded',jsonb_build_object('username','legacy','password','legacypass','cookie','rotated_legacy'),encode(sha256(convert_to('legacy_success_cookie','UTF8')),'hex'),1)`, uuid.New(), legacySucceeded); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,roblox_account_id,state,payload,cookie_hash,max_attempts)
		VALUES($1,$2,'failed',jsonb_build_object('username','','password','','cookie','legacy_failed_cookie'),encode(sha256(convert_to('legacy_failed_cookie','UTF8')),'hex'),1)`, uuid.New(), legacyFailed); err != nil {
		t.Fatal(err)
	}
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"max_attempts": 1})
	if code != http.StatusCreated || !strings.Contains(body, `"copied":1`) {
		t.Fatalf("copy-consistent: %d %s", code, body)
	}
	var state string
	var deletedAt *time.Time
	var harvestText *string
	if err := env.store.DB.QueryRow(ctx, `SELECT state,deleted_at,harvest_text FROM roblox_accounts WHERE id=$1`, legacySucceeded).Scan(&state, &deletedAt, &harvestText); err != nil {
		t.Fatal(err)
	}
	if state != "harvested" || deletedAt != nil || harvestText == nil || *harvestText != "legacy:legacypass:rotated_legacy" {
		t.Fatalf("legacy succeeded copy was not healed: state=%s deleted_at=%v harvest_text=%v", state, deletedAt, harvestText)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT state,deleted_at FROM roblox_accounts WHERE id=$1`, legacyFailed).Scan(&state, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "persistent" || deletedAt == nil {
		t.Fatalf("legacy failed copy should be archived: state=%s deleted_at=%v", state, deletedAt)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT deleted_at FROM roblox_accounts WHERE id=$1`, fresh).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt == nil {
		t.Fatal("new copied account was not archived")
	}
	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "fail-machine", 1)
	msg := p3Ready(t, conn)
	if msg.Type != "job.assign" {
		t.Fatalf("expected fresh job, got %#v", msg)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "failed", "error_code": "bad_cookie", "error_message": "dead"}); ack.Type != "job.ack_result" {
		t.Fatalf("failed result: %#v", ack)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT state,deleted_at FROM roblox_accounts WHERE id=$1`, fresh).Scan(&state, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "persistent" || deletedAt == nil {
		t.Fatalf("failed copied account returned to consistent: state=%s deleted_at=%v", state, deletedAt)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil); code != http.StatusCreated || !strings.Contains(body, `"copied":0`) {
		t.Fatalf("failed account was copied again: %d %s", code, body)
	}
	if code, body = p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":0`) {
		t.Fatalf("failed account still counted as consistent: %d %s", code, body)
	}
}

func TestPhase3CaptchaErrorKeepsRunnerName(t *testing.T) {
	env := newPhase3(t)
	cookie := p3Cookie("444444444", "alice")
	if code, body := p3Create(t, env, "alice:secret:"+cookie, 1); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "MAY 6", 1)
	msg := p3Ready(t, conn)
	p3Work(t, msg)
	message := "[Rb10] CAPTCHA detected at signup: Press-and-hold button shown (proxy IP dirty)"
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.event", MessageID: "captcha-event", JobID: msg.JobID, AttemptID: msg.AttemptID, Payload: p3JSON(map[string]any{"level": "error", "phase": "signup", "message": message})})
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "failed", "error_code": "captcha", "error_message": message}); ack.Type != "job.ack_result" {
		t.Fatalf("failed result: %#v", ack)
	}
	job := p3Job(t, env, msg.JobID.String())
	if job["error_message"] != "MAY 6 "+message {
		t.Fatalf("captcha error without runner name: %#v", job)
	}
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+msg.JobID.String()+"/events", nil)
	if code != http.StatusOK || !strings.Contains(body, "MAY 6 "+message) || strings.Contains(body, "MAY 6 MAY 6") {
		t.Fatalf("captcha event without runner name: %d %s", code, body)
	}
}

func TestPhase3NormalCursorSuccess(t *testing.T) {
	env := newPhase3(t)
	cookie := p3Cookie("444444444", "alice")
	if code, body := p3Create(t, env, "alice:secret:"+cookie, 1); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "fake-machine", 1)
	msg := p3Ready(t, conn)
	p3Work(t, msg)

	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "roblox_cookie": p3Cookie("555555555", "bob")}); reply.Type != "error" {
		t.Fatalf("success with a different cookie was accepted: %#v", reply)
	}
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "alice", "password": "secret"}); reply.Type != "error" {
		t.Fatalf("success without roblox_cookie was accepted: %#v", reply)
	}
	if job := p3Job(t, env, msg.JobID.String()); job["state"] == "succeeded" {
		t.Fatalf("rejected results finalized the job: %#v", job)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "taikhoan", "password": "matkhau", "roblox_cookie": cookie}); ack.Type != "job.ack_result" {
		t.Fatalf("cursor-passage success was rejected: %#v", ack)
	}
	if job := p3Job(t, env, msg.JobID.String()); job["state"] != "succeeded" {
		t.Fatalf("normal job: %#v", job)
	}

	if code, body := p3Create(t, env, "plain:pass:plain_cookie", 1); code != http.StatusCreated {
		t.Fatalf("create plain cookie: %d %s", code, body)
	}
	msg = p3Ready(t, conn)
	p3Work(t, msg)
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "plain", "password": "pass", "roblox_cookie": "plain_cookie"}); ack.Type != "job.ack_result" {
		t.Fatalf("normal success for a plain cookie was rejected: %#v", ack)
	}
}

func TestPhase3FinishAccRejectsUnverifiedSuccess(t *testing.T) {
	env := newPhase3(t)
	cookie := p3Cookie("444444444", "alice")
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "alice:secret:" + cookie, "max_attempts": 1, "finish_acc": true,
	}); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	conn, _ := p3DialCapabilities(t, env.phaseURL, "/api/v3/ws", "finish-machine", 1, []string{"phase3", "finish_acc"})
	msg := p3Ready(t, conn)
	p3Work(t, msg)

	rotatedOther := p3Cookie("555555555", "bob")
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "alice", "password": "newpass", "roblox_cookie": "rotated_cookie"}); reply.Type != "error" {
		t.Fatalf("finish_acc success without verified_uid was accepted: %#v", reply)
	}
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "alice", "password": "newpass", "roblox_cookie": "rotated_cookie", "verified_uid": "555555555"}); reply.Type != "error" {
		t.Fatalf("finish_acc success with another account's uid was accepted: %#v", reply)
	}
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "alice", "password": "newpass", "roblox_cookie": rotatedOther, "verified_uid": "444444444"}); reply.Type != "error" {
		t.Fatalf("finish_acc success with another account's rotated cookie was accepted: %#v", reply)
	}
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "alice", "password": "newpass", "roblox_cookie": cookie, "verified_uid": "444444444"}); reply.Type != "error" {
		t.Fatalf("finish_acc success with unchanged cookie was accepted: %#v", reply)
	}
	if job := p3Job(t, env, msg.JobID.String()); job["state"] == "succeeded" {
		t.Fatalf("rejected results finalized the job: %#v", job)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "alice", "password": "newpass", "roblox_cookie": "rotated_cookie", "verified_uid": "444444444"}); ack.Type != "job.ack_result" {
		t.Fatalf("verified finish_acc success was rejected: %#v", ack)
	}
	if job := p3Job(t, env, msg.JobID.String()); job["state"] != "succeeded" {
		t.Fatalf("finish_acc job: %#v", job)
	}

	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "plain:pass:plain_cookie", "max_attempts": 1, "finish_acc": true,
	}); code != http.StatusCreated {
		t.Fatalf("create plain finish_acc: %d %s", code, body)
	}
	msg = p3Ready(t, conn)
	p3Work(t, msg)
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "plain", "password": "newpass", "roblox_cookie": "rotated_plain", "verified_uid": "444444444"}); reply.Type != "error" {
		t.Fatalf("finish_acc success for a cookie without an embedded uid was accepted: %#v", reply)
	}
	_ = p3Result(t, conn, msg, map[string]any{"outcome": "failed", "error_code": "unverifiable"})
}

func TestPhase3FinishAccImport(t *testing.T) {
	env := newPhase3(t)
	flagCookie := p3Cookie("222222222", "flaguser")
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "flaguser:flagpass:" + flagCookie, "max_attempts": 1, "finish_acc": true,
	})
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":1`) {
		t.Fatalf("create finish acc job: %d %s", code, body)
	}

	oldConn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "old-machine", 1)
	if msg := p3Ready(t, oldConn); msg.Type != "runner.idle" {
		t.Fatalf("old runner received finish acc job: %#v", msg)
	}
	conn, _ := p3DialCapabilities(t, env.phaseURL, "/api/v3/ws", "flag-machine", 1, []string{"phase3", "finish_acc"})
	msg := p3Ready(t, conn)
	_, account, work := p3Work(t, msg)
	if account["cookie"] != flagCookie || account["username"] != "flaguser" || work["finish_acc"] != true {
		t.Fatalf("finish acc flag not assigned: %#v %#v", account, work)
	}
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "roblox_cookie": flagCookie, "verified_uid": "222222222"}); reply.Type != "error" {
		t.Fatalf("finish acc accepted an unchanged cookie: %#v", reply)
	}
	if job := p3Job(t, env, msg.JobID.String()); job["state"] != "assigned" && job["state"] != "running" {
		t.Fatalf("unchanged-cookie result finalized the job: %#v", job)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "roblox_cookie": "rotated_flag_cookie", "verified_uid": "222222222"}); ack.Type != "job.ack_result" {
		t.Fatalf("rotated finish acc result was rejected: %#v", ack)
	}
	if code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/export", nil); code != http.StatusOK || body != "flaguser:flagpass:rotated_flag_cookie\n" {
		t.Fatalf("finish acc export: %d %q", code, body)
	}
	if code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/export", nil); code != http.StatusOK || body != "" {
		t.Fatalf("second finish acc export should download nothing: %d %q", code, body)
	}
}

func TestPhase3RetryCancelDelete(t *testing.T) {
	env := newPhase3(t)
	if code, body := p3Create(t, env, "u:p:cookie_one", 2); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	queued := p3Queued(t, env)
	if len(queued) != 1 {
		t.Fatalf("expected one queued job: %#v", queued)
	}
	jobID := queued[0]["id"].(string)

	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine", 1)
	msg := p3Ready(t, conn)
	if msg.Type != "job.assign" || msg.JobID.String() != jobID {
		t.Fatalf("expected assignment, got %#v", msg)
	}

	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "failed", "error_code": "automation_failed", "error_message": "first failure"}); ack.Type != "job.ack_result" {
		t.Fatalf("expected ack, got %#v", ack)
	}
	job := p3Job(t, env, jobID)
	if job["state"] != "queued" || job["attempt_number"].(float64) != 1 || job["error_code"] != "automation_failed" {
		t.Fatalf("failed attempt with attempts left should requeue: %#v", job)
	}
	msg = p3Ready(t, conn)
	if msg.Type != "job.assign" || msg.AttemptID == uuid.Nil {
		t.Fatalf("second assignment: %#v", msg)
	}
	if job = p3Job(t, env, jobID); job["state"] != "assigned" || job["attempt_number"].(float64) != 2 {
		t.Fatalf("second attempt: %#v", job)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "failed", "error_code": "automation_failed", "error_message": "second failure"}); ack.Type != "job.ack_result" {
		t.Fatalf("expected ack, got %#v", ack)
	}
	if job = p3Job(t, env, jobID); job["state"] != "failed" || job["error_message"] != "second failure" {
		t.Fatalf("attempts exhausted should fail: %#v", job)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+jobID+"/retry", nil); code != http.StatusNoContent {
		t.Fatalf("retry: %d %s", code, body)
	}
	if job = p3Job(t, env, jobID); job["state"] != "queued" {
		t.Fatalf("retried job: %#v", job)
	}
	if code, _ := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+jobID+"/retry", nil); code != http.StatusConflict {
		t.Fatalf("retrying a queued job should conflict: %d", code)
	}

	msg = p3Ready(t, conn)
	if msg.Type != "job.assign" {
		t.Fatalf("third assignment: %#v", msg)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+jobID+"/cancel", nil); code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if cancelMsg := readEnvelope(t, conn); cancelMsg.Type != "job.cancel" || cancelMsg.JobID.String() != jobID {
		t.Fatalf("expected job.cancel, got %#v", cancelMsg)
	}
	if job = p3Job(t, env, jobID); job["state"] != "assigned" || job["cancel_requested"] != true {
		t.Fatalf("cancel should wait for runner confirmation: %#v", job)
	}
	if ack := p3Result(t, conn, msg, map[string]any{"outcome": "canceled"}); ack.Type != "job.ack_result" {
		t.Fatalf("cancel confirmation: %#v", ack)
	}
	if job = p3Job(t, env, jobID); job["state"] != "canceled" {
		t.Fatalf("canceled job: %#v", job)
	}

	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+jobID+"/retry", nil); code != http.StatusNoContent {
		t.Fatalf("retry canceled: %d %s", code, body)
	}
	if job = p3Job(t, env, jobID); job["state"] != "queued" || job["cancel_requested"] != false {
		t.Fatalf("retried canceled job: %#v", job)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+jobID+"/cancel", nil); code != http.StatusNoContent {
		t.Fatalf("cancel retried queued: %d %s", code, body)
	}

	if code, _ := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+jobID, nil); code != http.StatusNotFound {
		t.Fatalf("queued cancel should delete the job: %d", code)
	}
	if reply := p3Result(t, conn, msg, map[string]any{"outcome": "succeeded", "username": "u", "password": "p"}); reply.Type != "error" {
		t.Fatalf("late result after queued cancel: %#v", reply)
	}

	if code, body := p3Create(t, env, "u:p:cookie_two\nu:p:cookie_three", 3); code != http.StatusCreated {
		t.Fatalf("create second batch: %d %s", code, body)
	}
	queued = p3Queued(t, env)
	if len(queued) != 2 {
		t.Fatalf("expected two queued jobs: %#v", queued)
	}
	second := queued[0]["id"].(string)
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+second+"/cancel", nil); code != http.StatusNoContent {
		t.Fatalf("cancel queued: %d %s", code, body)
	}
	if code, _ := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+second, nil); code != http.StatusNotFound {
		t.Fatalf("canceled queued job should be deleted: %d", code)
	}
	if code, _ := p3Request(t, "DELETE", env.phaseURL+"/api/v3/jobs/"+uuid.NewString(), nil); code != http.StatusNotFound {
		t.Fatalf("delete unknown should 404: %d", code)
	}
	if code, _ := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+uuid.NewString()+"/cancel", nil); code != http.StatusNotFound {
		t.Fatalf("cancel unknown should 404: %d", code)
	}
	if code, _ := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+uuid.NewString()+"/retry", nil); code != http.StatusNotFound {
		t.Fatalf("retry unknown should 404: %d", code)
	}
	msg = p3Ready(t, conn)
	if msg.Type != "job.assign" {
		t.Fatalf("assignment of remaining job: %#v", msg)
	}
	if code, _ := p3Request(t, "DELETE", env.phaseURL+"/api/v3/jobs/"+msg.JobID.String(), nil); code != http.StatusConflict {
		t.Fatalf("deleting a running job should conflict: %d", code)
	}
}

func TestPhase3CancelAllJobs(t *testing.T) {
	env := newPhase3(t)
	if code, body := p3Create(t, env, "u1:p1:cookie_one\nu2:p2:cookie_two\nu3:p3:cookie_three", 2); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine", 2)
	first := p3Ready(t, conn)
	second := p3Ready(t, conn)
	if first.Type != "job.assign" || second.Type != "job.assign" || first.JobID == second.JobID {
		t.Fatalf("expected two different assignments: %#v %#v", first, second)
	}
	queued := p3Queued(t, env)
	if len(queued) != 1 {
		t.Fatalf("expected one queued job: %#v", queued)
	}
	queuedID := queued[0]["id"].(string)
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/cancel-all", nil)
	if code != http.StatusOK || !strings.Contains(body, `"canceled":3`) {
		t.Fatalf("cancel all: %d %s", code, body)
	}
	notified := map[uuid.UUID]bool{}
	for i := 0; i < 2; i++ {
		cancelMsg := readEnvelope(t, conn)
		if cancelMsg.Type != "job.cancel" {
			t.Fatalf("expected job.cancel, got %#v", cancelMsg)
		}
		notified[cancelMsg.JobID] = true
	}
	if !notified[first.JobID] || !notified[second.JobID] {
		t.Fatalf("missing cancel notifications: %#v", notified)
	}
	for _, msg := range []runnerhub.Envelope{first, second} {
		job := p3Job(t, env, msg.JobID.String())
		if job["cancel_requested"] != true {
			t.Fatalf("job %s did not record cancel request: %#v", msg.JobID, job)
		}
	}
	if code, _ := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+queuedID, nil); code != http.StatusNotFound {
		t.Fatalf("cancel all should delete the queued job: %d", code)
	}
	if queued := p3Queued(t, env); len(queued) != 0 {
		t.Fatalf("cancel all left queued jobs: %#v", queued)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/cancel-all", nil); code != http.StatusOK || !strings.Contains(body, `"canceled":2`) {
		t.Fatalf("second cancel all: %d %s", code, body)
	}
	for i := 0; i < 2; i++ {
		if cancelMsg := readEnvelope(t, conn); cancelMsg.Type != "job.cancel" {
			t.Fatalf("expected repeated job.cancel, got %#v", cancelMsg)
		}
	}
	for _, msg := range []runnerhub.Envelope{first, second} {
		if ack := p3Result(t, conn, msg, map[string]any{"outcome": "canceled"}); ack.Type != "job.ack_result" {
			t.Fatalf("cancel confirmation: %#v", ack)
		}
	}
	code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/cancel-all", nil)
	if code != http.StatusOK || !strings.Contains(body, `"canceled":0`) {
		t.Fatalf("cancel all with no active jobs: %d %s", code, body)
	}
}

func TestPhase3QueuedCancelRestoresConsistent(t *testing.T) {
	env := newPhase3(t)
	cookie := p3Cookie("121212121", "restore")
	accountID := uuid.New()
	if _, err := env.store.DB.Exec(context.Background(), `INSERT INTO roblox_accounts(id,username,cookie,state) VALUES($1,'restore_user',$2,'persistent')`, accountID, cookie); err != nil {
		t.Fatal(err)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"limit": 1}); code != http.StatusCreated || !strings.Contains(body, `"copied":1`) {
		t.Fatalf("copy-consistent: %d %s", code, body)
	}
	queued := p3Queued(t, env)
	if len(queued) != 1 {
		t.Fatalf("expected one copied job: %#v", queued)
	}
	jobID := queued[0]["id"].(string)
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+jobID+"/cancel", nil); code != http.StatusNoContent {
		t.Fatalf("cancel queued copied job: %d %s", code, body)
	}
	if code, _ := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/"+jobID, nil); code != http.StatusNotFound {
		t.Fatalf("canceled queued job should be deleted: %d", code)
	}
	var state string
	var deletedAt *time.Time
	if err := env.store.DB.QueryRow(context.Background(), `SELECT state,deleted_at FROM roblox_accounts WHERE id=$1`, accountID).Scan(&state, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "persistent" || deletedAt != nil {
		t.Fatalf("queued cancel should restore the consistent account: state=%s deleted_at=%v", state, deletedAt)
	}
	if code, body := p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":1`) {
		t.Fatalf("restored account is not consistent: %d %s", code, body)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"limit": 1}); code != http.StatusCreated || !strings.Contains(body, `"copied":1`) {
		t.Fatalf("restored account should be copied again: %d %s", code, body)
	}
	if queued = p3Queued(t, env); len(queued) != 1 || queued[0]["id"].(string) == jobID {
		t.Fatalf("expected a fresh job for the restored account: %#v", queued)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/cancel-all", nil); code != http.StatusOK || !strings.Contains(body, `"canceled":1`) {
		t.Fatalf("cancel all queued copied job: %d %s", code, body)
	}
	if queued = p3Queued(t, env); len(queued) != 0 {
		t.Fatalf("cancel all should delete the queued copied job: %#v", queued)
	}
	if err := env.store.DB.QueryRow(context.Background(), `SELECT state,deleted_at FROM roblox_accounts WHERE id=$1`, accountID).Scan(&state, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "persistent" || deletedAt != nil {
		t.Fatalf("cancel all should restore the consistent account: state=%s deleted_at=%v", state, deletedAt)
	}
}

func TestPhase3AttemptedCancelAndMaxFailuresStayDeleted(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	insert := func(uid, uname string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := env.store.DB.Exec(ctx, `INSERT INTO roblox_accounts(id,username,cookie,state) VALUES($1,$2,$3,'persistent')`, id, uname, p3Cookie(uid, uname)); err != nil {
			t.Fatal(err)
		}
		return id
	}

	firstAccount := insert("131313131", "attempted_cancel")
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"limit": 1, "max_attempts": 2}); code != http.StatusCreated {
		t.Fatalf("copy for attempted cancel: %d %s", code, body)
	}
	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-cancel", 1)
	msg := p3Ready(t, conn)
	_, _, _ = p3Work(t, msg)
	conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		job := p3Job(t, env, msg.JobID.String())
		if job["state"] == "queued" && job["attempt_number"].(float64) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not requeue as attempt 1: %#v", job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+msg.JobID.String()+"/cancel", nil); code != http.StatusNoContent {
		t.Fatalf("cancel requeued attempted job: %d %s", code, body)
	}
	var deletedAt *time.Time
	if err := env.store.DB.QueryRow(ctx, `SELECT deleted_at FROM roblox_accounts WHERE id=$1`, firstAccount).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt == nil {
		t.Fatal("canceling an attempted job must not restore the account to consistent")
	}

	secondAccount := insert("141414141", "max_failed")
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"limit": 1, "max_attempts": 1}); code != http.StatusCreated {
		t.Fatalf("copy for max failure: %d %s", code, body)
	}
	conn2, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-fail", 1)
	msg2 := p3Ready(t, conn2)
	_, _, _ = p3Work(t, msg2)
	if ack := p3Result(t, conn2, msg2, map[string]any{"outcome": "failed", "error_code": "boom", "error_message": "failed"}); ack.Type != "job.ack_result" {
		t.Fatalf("failed result ack: %#v", ack)
	}
	if job := p3Job(t, env, msg2.JobID.String()); job["state"] != "failed" {
		t.Fatalf("job should be failed after max attempts: %#v", job)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT deleted_at FROM roblox_accounts WHERE id=$1`, secondAccount).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt == nil {
		t.Fatal("failed account must stay deleted")
	}
	if code, body := p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":0`) {
		t.Fatalf("attempted accounts leaked back into consistent: %d %s", code, body)
	}
}

func TestPhase3CleanDoneAndListTotal(t *testing.T) {
	env := newPhase3(t)
	if code, body := p3Create(t, env, "a:p:cookie_one\nb:p:cookie_two\nc:p:cookie_three\nd:p:cookie_four", 3); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	if _, err := env.store.DB.Exec(context.Background(), `UPDATE phase3.jobs SET state=CASE payload->>'cookie' WHEN 'cookie_one' THEN 'succeeded' WHEN 'cookie_two' THEN 'failed' WHEN 'cookie_three' THEN 'canceled' ELSE 'queued' END WHERE payload->>'cookie' IN ('cookie_one','cookie_two','cookie_three','cookie_four')`); err != nil {
		t.Fatal(err)
	}
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs?limit=1&offset=1", nil)
	if code != http.StatusOK || !strings.Contains(body, `"total":4`) {
		t.Fatalf("list jobs should report total: %d %s", code, body)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/clean-done", nil); code != http.StatusOK || !strings.Contains(body, `"cleaned":3`) {
		t.Fatalf("clean done jobs: %d %s", code, body)
	}
	queued := p3Queued(t, env)
	if len(queued) != 1 || queued[0]["roblox_username"] != "d" {
		t.Fatalf("clean done jobs should keep queued work: %#v", queued)
	}
}

func TestPhase3LeaseCapacityExpiryAndIsolation(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	cookieA := p3Cookie("333333331", "worker_a")
	cookieB := p3Cookie("333333332", "worker_b")
	cookieC := p3Cookie("333333333", "worker_c")
	if code, body := p3Create(t, env, "u:p:"+cookieA+"\nu:p:"+cookieB+"\nu:p:"+cookieC, 3); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	beforeRunners, err := env.store.ListRunners(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mainConn, _ := p3Dial(t, env.mainURL, "/ws/runner", "main-runner", 1)
	if msg := p3Ready(t, mainConn); msg.Type != "runner.idle" {
		t.Fatalf("main runner received a Phase 3 job: %#v", msg)
	}
	runners, err := env.store.ListRunners(ctx)
	if err != nil || len(runners) != len(beforeRunners) {
		t.Fatalf("main runner registered in phase3: %v %#v", err, runners)
	}

	connA, runnerA := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-a", 2)
	first := p3Ready(t, connA)
	_, _, firstWork := p3Work(t, first)
	if firstWork["finish_acc"] != false {
		t.Fatalf("default finish_acc should be false: %#v", firstWork)
	}
	second := p3Ready(t, connA)
	_, _, _ = p3Work(t, second)
	if second.JobID == first.JobID {
		t.Fatalf("runner leased the same job twice: %#v", second)
	}
	if msg := p3Ready(t, connA); msg.Type != "runner.idle" {
		t.Fatalf("runner must stop at its slot limit: %#v", msg)
	}
	connB, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-b", 2)
	third := p3Ready(t, connB)
	_, _, _ = p3Work(t, third)

	expire := func(jobID uuid.UUID) {
		t.Helper()
		if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.jobs SET lease_expires_at=now()-interval '1 minute' WHERE id=$1`, jobID); err != nil {
			t.Fatal(err)
		}
		if err := env.store.ReapExpired(ctx); err != nil {
			t.Fatal(err)
		}
	}
	expire(first.JobID)
	job := p3Job(t, env, first.JobID.String())
	if job["state"] != "queued" || job["error_code"] != "lease_expired" || job["attempt_number"].(float64) != 1 {
		t.Fatalf("expired attempt should consume attempt 1: %#v", job)
	}
	if ack := p3Result(t, connA, first, map[string]any{"outcome": "failed"}); ack.Type != "job.ack_result" {
		t.Fatalf("expected ack for stale attempt, got %#v", ack)
	}
	if job = p3Job(t, env, first.JobID.String()); job["state"] != "queued" {
		t.Fatalf("stale result changed requeued job: %#v", job)
	}

	if ack := p3Result(t, connB, third, map[string]any{"outcome": "succeeded", "roblox_cookie": cookieC, "verified_uid": "333333333"}); ack.Type != "job.ack_result" {
		t.Fatalf("expected ack, got %#v", ack)
	}
	if job = p3Job(t, env, third.JobID.String()); job["state"] != "succeeded" {
		t.Fatalf("verified success: %#v", job)
	}
	msg := p3Ready(t, connA)
	if msg.Type != "job.assign" || msg.JobID != first.JobID {
		t.Fatalf("requeued job should go to the runner with a free slot: %#v", msg)
	}
	if job = p3Job(t, env, first.JobID.String()); job["attempt_number"].(float64) != 2 {
		t.Fatalf("second attempt: %#v", job)
	}

	expire(first.JobID)
	job = p3Job(t, env, first.JobID.String())
	if job["state"] != "queued" || job["attempt_number"].(float64) != 2 {
		t.Fatalf("second lease expiry should keep attempt 2 counted: %#v", job)
	}

	if err := env.store.CompleteLateResult(ctx, runnerA, first.JobID, msg.AttemptID, map[string]any{"outcome": "succeeded", "username": "u", "password": "p", "roblox_cookie": cookieA}); err != nil {
		t.Fatalf("late success: %v", err)
	}
	job = p3Job(t, env, first.JobID.String())
	if job["state"] != "succeeded" {
		t.Fatalf("late success should finalize the job: %#v", job)
	}

	var active int
	if err := env.store.DB.QueryRow(ctx, `SELECT active_slots FROM phase3.runners WHERE id=$1`, runnerA).Scan(&active); err != nil || active != 1 {
		t.Fatalf("machine-a active_slots=%d err=%v, want 1", active, err)
	}

	pinnedRestartID := uuid.New()
	if _, err := env.store.DB.Exec(ctx, `
		INSERT INTO phase3.jobs (id, state, requested_runner_id, payload, cookie_hash, max_attempts)
		VALUES ($1, 'queued', $2, '{"username":"restart","password":"p","cookie":"restart_pin_cookie"}', $3, 1)`,
		pinnedRestartID, runnerA, "restart-pin-"+pinnedRestartID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := phase3.NewStore(env.store.DB); err != nil {
		t.Fatal(err)
	}
	var restartPin *uuid.UUID
	if err := env.store.DB.QueryRow(ctx, `SELECT requested_runner_id FROM phase3.jobs WHERE id=$1`, pinnedRestartID).Scan(&restartPin); err != nil || restartPin != nil {
		t.Fatalf("restart should release queued runner pin=%v err=%v", restartPin, err)
	}
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/runners", nil)
	if code != http.StatusOK || !strings.Contains(body, `"connected":false`) || strings.Contains(body, `"connected":true`) {
		t.Fatalf("restart should disconnect stored runners: %d %s", code, body)
	}
}

func TestPhase3RequestedRunnerAndImportLimit(t *testing.T) {
	env := newPhase3(t)
	unknown := uuid.NewString()
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "u:p:cookie_unknown_runner", "max_attempts": 1, "runner_id": unknown,
	})
	if code != http.StatusNotFound {
		t.Fatalf("unknown requested runner should 404, got %d: %s", code, body)
	}
	code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": strings.Repeat("garbage\n", 100001), "max_attempts": 1,
	})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized import should 413, got %d: %.200s", code, body)
	}

	connA, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-a", 1)
	connB, runnerB := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-b", 1)
	code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "u:p:cookie_for_b", "max_attempts": 1, "runner_id": runnerB.String(),
	})
	if code != http.StatusCreated {
		t.Fatalf("create targeted job: %d %s", code, body)
	}
	if msg := p3Ready(t, connA); msg.Type != "runner.idle" {
		t.Fatalf("runner A took B's targeted job: %#v", msg)
	}
	msg := p3Ready(t, connB)
	if msg.Type != "job.assign" {
		t.Fatalf("runner B did not receive its targeted job: %#v", msg)
	}
	_, account, work := p3Work(t, msg)
	if account["cookie"] != "cookie_for_b" || work["finish_acc"] != false {
		t.Fatalf("wrong targeted account: %#v %#v", account, work)
	}
}

func TestPhase3HotPathIndexes(t *testing.T) {
	env := newPhase3(t)
	for _, name := range []string{"phase3_jobs_queue_idx", "phase3_jobs_lease_idx", "phase3_jobs_created_idx", "phase3_job_events_job_idx"} {
		var present bool
		if err := env.store.DB.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, "phase3."+name).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if !present {
			t.Errorf("missing hot-path index phase3.%s", name)
			continue
		}
		if name == "phase3_jobs_queue_idx" {
			var definition string
			if err := env.store.DB.QueryRow(context.Background(), `SELECT pg_get_indexdef('phase3.phase3_jobs_queue_idx'::regclass)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(definition, "requested_runner_id") {
				t.Errorf("queue index does not cover requested_runner_id: %s", definition)
			}
		}
	}
}

func TestPhase3DisconnectRequeuesImmediately(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if code, body := p3Create(t, env, "u:p:cookie_d", 3); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	conn, runnerID := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine", 1)
	msg := p3Ready(t, conn)
	_, _, _ = p3Work(t, msg)
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.event", MessageID: "ev", JobID: msg.JobID, AttemptID: msg.AttemptID, Payload: p3JSON(map[string]any{"message": "started"})})
	conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	var connected bool
	var active int
	for {
		if err := env.store.DB.QueryRow(ctx, `SELECT connected,active_slots FROM phase3.runners WHERE id=$1`, runnerID).Scan(&connected, &active); err != nil {
			t.Fatal(err)
		}
		if !connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner stayed connected after closing its socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if active != 0 {
		t.Fatalf("disconnect must free the slot immediately, active_slots=%d", active)
	}
	job := p3Job(t, env, msg.JobID.String())
	if job["state"] != "queued" || job["error_code"] != "runner_disconnected" || job["attempt_number"].(float64) != 1 {
		t.Fatalf("disconnect must requeue with attempt 1 consumed: %#v", job)
	}
	if err := env.store.CompleteLateResult(ctx, runnerID, msg.JobID, msg.AttemptID, map[string]any{"outcome": "succeeded", "username": "u", "password": "p", "roblox_cookie": "cookie_d"}); err != nil {
		t.Fatalf("late success after disconnect: %v", err)
	}
	if job = p3Job(t, env, msg.JobID.String()); job["state"] != "succeeded" {
		t.Fatalf("late success should finish the requeued job: %#v", job)
	}
}

func TestPhase3DisconnectedRunnerReleasesQueuedPins(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	offlineConn, offlineID := p3Dial(t, env.phaseURL, "/api/v3/ws", "offline", 1)
	onlineConn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "online", 2)
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "u:p:cookie_pin_one", "max_attempts": 1, "runner_id": offlineID.String(),
	})
	if code != http.StatusCreated {
		t.Fatalf("create pinned job: %d %s", code, body)
	}
	var firstID uuid.UUID
	if err := env.store.DB.QueryRow(ctx, `SELECT id FROM phase3.jobs WHERE payload->>'cookie'='cookie_pin_one'`).Scan(&firstID); err != nil {
		t.Fatal(err)
	}
	offlineConn.Close()
	waitPhase3RunnerDisconnected(t, env, offlineID)
	var requested *uuid.UUID
	if err := env.store.DB.QueryRow(ctx, `SELECT requested_runner_id FROM phase3.jobs WHERE id=$1`, firstID).Scan(&requested); err != nil {
		t.Fatal(err)
	}
	if requested != nil {
		t.Fatalf("disconnect left queued job pinned to %s", *requested)
	}
	if msg := p3Ready(t, onlineConn); msg.Type != "job.assign" || msg.JobID != firstID {
		t.Fatalf("connected runner did not lease released job: %#v", msg)
	}

	code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "u:p:cookie_pin_two", "max_attempts": 1, "runner_id": offlineID.String(),
	})
	if code != http.StatusCreated {
		t.Fatalf("create stale pinned job: %d %s", code, body)
	}
	var secondID uuid.UUID
	if err := env.store.DB.QueryRow(ctx, `SELECT id FROM phase3.jobs WHERE payload->>'cookie'='cookie_pin_two'`).Scan(&secondID); err != nil {
		t.Fatal(err)
	}
	if msg := p3Ready(t, onlineConn); msg.Type != "runner.idle" {
		t.Fatalf("pinned job leaked before reaper release: %#v", msg)
	}
	if err := env.store.ReapExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT requested_runner_id FROM phase3.jobs WHERE id=$1`, secondID).Scan(&requested); err != nil {
		t.Fatal(err)
	}
	if requested != nil {
		t.Fatalf("reaper left queued job pinned to %s", *requested)
	}
	if msg := p3Ready(t, onlineConn); msg.Type != "job.assign" || msg.JobID != secondID {
		t.Fatalf("connected runner did not lease reaped job: %#v", msg)
	}
}

func TestPhase3DisconnectConsumesAttemptsUntilFailed(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO roblox_accounts(id,username,cookie,state) VALUES($1,NULL,$2,'persistent')`, uuid.New(), "cookie_exhaust"); err != nil {
		t.Fatal(err)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{"max_attempts": 2}); code != http.StatusCreated {
		t.Fatalf("copy: %d %s", code, body)
	}
	waitJob := func(id uuid.UUID, wantState string) map[string]any {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			job := p3Job(t, env, id.String())
			if job["state"] == wantState {
				return job
			}
			if time.Now().After(deadline) {
				t.Fatalf("job stayed %#v, want state %s", job, wantState)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	conn1, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-1", 1)
	msg := p3Ready(t, conn1)
	_, _, _ = p3Work(t, msg)
	conn1.Close()
	job := waitJob(msg.JobID, "queued")
	if job["attempt_number"].(float64) != 1 {
		t.Fatalf("first disconnect should keep attempt 1 counted: %#v", job)
	}
	conn2, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-2", 1)
	msg2 := p3Ready(t, conn2)
	if msg2.Type != "job.assign" || msg2.JobID != msg.JobID {
		t.Fatalf("requeued job should be assigned as attempt 2: %#v", msg2)
	}
	_, _, _ = p3Work(t, msg2)
	if job = p3Job(t, env, msg.JobID.String()); job["attempt_number"].(float64) != 2 {
		t.Fatalf("second assignment should be attempt 2: %#v", job)
	}
	conn2.Close()
	job = waitJob(msg.JobID, "failed")
	if job["attempt_number"].(float64) != 2 || job["error_code"] != "runner_disconnected" {
		t.Fatalf("disconnect past max_attempts should fail the job: %#v", job)
	}
	accountID := job["roblox_account_id"].(string)
	var archived bool
	if err := env.store.DB.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM roblox_accounts WHERE id=$1`, accountID).Scan(&archived); err != nil || !archived {
		t.Fatalf("failed copied account should stay archived: archived=%v err=%v", archived, err)
	}
}

func TestPhase3ReplacedConnectionReleasesSlots(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if code, body := p3Create(t, env, "u:p:cookie_replace", 3); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	runnerID := uuid.New()
	open := func() *websocket.Conn {
		wsURL := "ws" + strings.TrimPrefix(env.phaseURL, "http") + "/api/v3/ws?runner_id=" + runnerID.String()
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	first := open()
	sendEnvelope(t, first, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: p3JSON(map[string]any{"name": "machine", "os": "windows", "app_version": "dev", "slot_limit": 1, "capabilities": []string{}})})
	if welcome := readEnvelope(t, first); welcome.Type != "runner.welcome" {
		t.Fatalf("welcome: %#v", welcome)
	}
	msg := p3Ready(t, first)
	if msg.Type != "job.assign" {
		t.Fatalf("assign: %#v", msg)
	}

	second := open()
	deadline := time.Now().Add(5 * time.Second)
	for {
		job := p3Job(t, env, msg.JobID.String())
		if job["state"] == "queued" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replaced connection did not requeue job: %#v", job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var active int
	if err := env.store.DB.QueryRow(ctx, `SELECT active_slots FROM phase3.runners WHERE id=$1`, runnerID).Scan(&active); err != nil || active != 0 {
		t.Fatalf("replaced connection active_slots=%d err=%v", active, err)
	}
	_ = second
}

func TestPhase3ResumeJobsKeepsAttemptAcrossDisconnect(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if code, body := p3Create(t, env, "u:p:cookie_resume", 1); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	runnerID := uuid.New()
	waitDisconnected := func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			var connected bool
			if err := env.store.DB.QueryRow(ctx, `SELECT connected FROM phase3.runners WHERE id=$1`, runnerID).Scan(&connected); err != nil {
				t.Fatal(err)
			}
			if !connected {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("runner stayed connected after closing socket")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	open := func(active []string) *websocket.Conn {
		wsURL := "ws" + strings.TrimPrefix(env.phaseURL, "http") + "/api/v3/ws?runner_id=" + runnerID.String()
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		payload := map[string]any{"name": "machine", "os": "windows", "app_version": "admin-19", "slot_limit": 1, "capabilities": []string{"phase3", "resume_jobs"}}
		if active != nil {
			payload["active_attempt_ids"] = active
		}
		sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: p3JSON(payload)})
		if welcome := readEnvelope(t, conn); welcome.Type != "runner.welcome" {
			t.Fatalf("welcome: %#v", welcome)
		}
		return conn
	}
	conn := open([]string{})
	msg := p3Ready(t, conn)
	p3Work(t, msg)
	conn.Close()
	waitDisconnected()
	job := p3Job(t, env, msg.JobID.String())
	if job["state"] != "running" && job["state"] != "assigned" {
		t.Fatalf("resume-capable disconnect must not requeue/fail job: %#v", job)
	}

	conn2 := open([]string{msg.AttemptID.String()})
	job = p3Job(t, env, msg.JobID.String())
	if job["attempt_number"].(float64) != 1 || job["state"] == "failed" || job["state"] == "queued" {
		t.Fatalf("attempt must stay owned by runner after resume: %#v", job)
	}

	conn2.Close()
	waitDisconnected()
	conn3 := open([]string{})
	defer conn3.Close()
	job = p3Job(t, env, msg.JobID.String())
	if job["state"] != "failed" {
		t.Fatalf("abandoned attempt must be finalized on reconnect without it: %#v", job)
	}
}

func TestPhase3QueuePause(t *testing.T) {
	env := newPhase3(t)
	if code, body := p3Create(t, env, "u:p:cookie_pause", 1); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/queue/not-a-route", nil); code != http.StatusNotFound {
		t.Fatalf("wrong queue path should 404: %d %s", code, body)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/queue/pause", nil); code != http.StatusOK || !strings.Contains(body, `"paused":true`) {
		t.Fatalf("pause: %d %s", code, body)
	}
	if code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/queue", nil); code != http.StatusOK || !strings.Contains(body, `"paused":true`) {
		t.Fatalf("queue state: %d %s", code, body)
	}
	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "paused-machine", 1)
	if msg := p3Ready(t, conn); msg.Type != "runner.idle" {
		t.Fatalf("paused queue assigned a job: %#v", msg)
	}
	if queued := p3Queued(t, env); len(queued) != 1 {
		t.Fatalf("paused job left queue: %#v", queued)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/queue/resume", nil); code != http.StatusOK || !strings.Contains(body, `"paused":false`) {
		t.Fatalf("resume: %d %s", code, body)
	}
	if msg := p3Ready(t, conn); msg.Type != "job.assign" {
		t.Fatalf("resumed queue did not assign: %#v", msg)
	}
}

func TestPhase3CreateLimit(t *testing.T) {
	env := newPhase3(t)
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "a:b:cookie_a\nc:d:cookie_b\ne:f:cookie_c\n", "max_attempts": 1, "limit": 2,
	})
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":2`) || !strings.Contains(body, `"ignored":1`) {
		t.Fatalf("create with limit: %d %s", code, body)
	}
	if queued := p3Queued(t, env); len(queued) != 2 {
		t.Fatalf("expected 2 jobs under limit, got %#v", queued)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{
		"text": "a:b:cookie_d", "max_attempts": 1, "limit": -1,
	}); code != http.StatusBadRequest || !strings.Contains(body, "invalid_limit") {
		t.Fatalf("negative limit: %d %s", code, body)
	}
}

func TestPhase3DefaultMaxAttempts(t *testing.T) {
	env := newPhase3(t)
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{"text": "u:p:cookie_default_attempts"})
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":1`) {
		t.Fatalf("create with default attempts: %d %s", code, body)
	}
	insertRoblox(t, env, "default_copy", "default_copy_cookie", "persistent", false)
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil); code != http.StatusCreated || !strings.Contains(body, `"copied":1`) {
		t.Fatalf("copy with default attempts: %d %s", code, body)
	}
	queued := p3Queued(t, env)
	if len(queued) != 2 {
		t.Fatalf("expected 2 queued jobs, got %d", len(queued))
	}
	for _, job := range queued {
		if job["max_attempts"].(float64) != 200 {
			t.Fatalf("default max_attempts=%v, want 200: %#v", job["max_attempts"], job)
		}
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs", map[string]any{"text": "u:p:cookie_max_200", "max_attempts": 200}); code != http.StatusCreated {
		t.Fatalf("max_attempts 200 should be accepted: %d %s", code, body)
	}
	if code, _ = p3Create(t, env, "u:p:cookie_max_201", 201); code != http.StatusBadRequest {
		t.Fatalf("max_attempts 201 should 400: %d", code)
	}
}

func TestPhase3QueueCapacityCap(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET slot_limit=2,state='ready',connected=true WHERE name='capacity-runner'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		insertRoblox(t, env, fmt.Sprintf("consistent_%d", i), fmt.Sprintf("consistent_cookie_%d", i), "persistent", false)
	}
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil)
	if code != http.StatusCreated || !strings.Contains(body, `"copied":6`) {
		t.Fatalf("copy-consistent should stop at capacity 6: %d %s", code, body)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil); code != http.StatusCreated || !strings.Contains(body, `"copied":0`) {
		t.Fatalf("copy-consistent beyond capacity: %d %s", code, body)
	}
	code, body = p3Create(t, env, "manual1:pass:cookie_m1\nmanual2:pass:cookie_m2", 1)
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":0`) || !strings.Contains(body, `"ignored":2`) {
		t.Fatalf("manual import beyond capacity: %d %s", code, body)
	}
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET slot_limit=3 WHERE name='capacity-runner'`); err != nil {
		t.Fatal(err)
	}
	code, body = p3Create(t, env, "manual1:pass:cookie_m1\nmanual2:pass:cookie_m2\nmanual3:pass:cookie_m3\nmanual4:pass:cookie_m4\nmanual5:pass:cookie_m5", 1)
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":3`) || !strings.Contains(body, `"ignored":2`) {
		t.Fatalf("manual import should fill remaining capacity: %d %s", code, body)
	}
	runner2 := uuid.New()
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.runners(id,name,state,slot_limit,connected) VALUES($1,'capacity-runner-2','ready',6,true)`, runner2); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		insertRoblox(t, env, fmt.Sprintf("consistent_extra_%d", i), fmt.Sprintf("consistent_extra_cookie_%d", i), "persistent", false)
	}
	code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil)
	if code != http.StatusCreated || !strings.Contains(body, `"copied":18`) {
		t.Fatalf("copy-consistent should use all active runners: %d %s", code, body)
	}
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET state='maintenance' WHERE id=$1`, runner2); err != nil {
		t.Fatal(err)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil); code != http.StatusCreated || !strings.Contains(body, `"copied":0`) {
		t.Fatalf("maintenance runner should not add capacity: %d %s", code, body)
	}
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET state='ready',connected=false WHERE id=$1`, runner2); err != nil {
		t.Fatal(err)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", nil); code != http.StatusCreated || !strings.Contains(body, `"copied":0`) {
		t.Fatalf("disconnected runner should not add capacity: %d %s", code, body)
	}
	failedID := uuid.New()
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,state,payload,cookie_hash,max_attempts) VALUES($1,'failed','{"username":"failed","password":"p","cookie":"failed_cookie"}','failed-cookie-hash',1)`, failedID); err != nil {
		t.Fatal(err)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+failedID.String()+"/retry", nil); code != http.StatusConflict || !strings.Contains(body, "queue capacity reached") {
		t.Fatalf("retry beyond capacity: %d %s", code, body)
	}
	queued := p3Queued(t, env)
	if len(queued) != 27 {
		t.Fatalf("active jobs=%d, want 27", len(queued))
	}
	cancelID := queued[0]["id"].(string)
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+cancelID+"/cancel", nil); code != http.StatusOK {
		t.Fatalf("cancel queued job: %d %s", code, body)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/"+failedID.String()+"/retry", nil); code != http.StatusNoContent {
		t.Fatalf("retry with room: %d %s", code, body)
	}
}

func TestPhase3QueueCapacityAutomation(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET slot_limit=2,state='ready',connected=true WHERE name='capacity-runner'`); err != nil {
		t.Fatal(err)
	}
	setMasterboardSettings(t, env, 0, 0, 100)
	for i := 0; i < 20; i++ {
		insertRoblox(t, env, fmt.Sprintf("auto_%d", i), fmt.Sprintf("auto_cookie_%d", i), "persistent", false)
	}
	copied, err := env.store.EnsureHarvestedTarget(ctx)
	if err != nil || copied != 6 {
		t.Fatalf("EnsureHarvestedTarget copied=%d err=%v, want 6", copied, err)
	}
	if queued := p3Queued(t, env); len(queued) != 6 {
		t.Fatalf("active jobs=%d, want 6", len(queued))
	}
	if code, body := p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":14`) {
		t.Fatalf("capacity-limited copy should leave 14 consistent accounts: %d %s", code, body)
	}
	if copied, err = env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 0 {
		t.Fatalf("EnsureHarvestedTarget second copied=%d err=%v, want 0", copied, err)
	}
}

func TestPhase3CopyConsistentLimitAndRunner(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	for i, cookie := range []string{"consistent_a", "consistent_b", "consistent_c"} {
		if _, err := env.store.DB.Exec(ctx, `INSERT INTO roblox_accounts(id,username,cookie,state) VALUES($1,NULL,$2,'persistent')`, uuid.New(), cookie); err != nil {
			t.Fatal(err)
		}
		_ = i
	}
	connA, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-a", 2)
	connB, runnerB := p3Dial(t, env.phaseURL, "/api/v3/ws", "machine-b", 2)
	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{
		"max_attempts": 2, "limit": 2, "runner_id": runnerB.String(),
	})
	if code != http.StatusCreated || !strings.Contains(body, `"copied":2`) {
		t.Fatalf("limited copy-consistent: %d %s", code, body)
	}
	if code, body = p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil); code != http.StatusOK || !strings.Contains(body, `"persistent":1`) {
		t.Fatalf("limit copied wrong number of consistent accounts: %d %s", code, body)
	}
	if msg := p3Ready(t, connA); msg.Type != "runner.idle" {
		t.Fatalf("runner A took runner B's copied jobs: %#v", msg)
	}
	for i := 0; i < 2; i++ {
		msg := p3Ready(t, connB)
		job, _, _ := p3Work(t, msg)
		if job["requested_runner_id"] != runnerB.String() {
			t.Fatalf("copied job not targeted at runner B: %#v", job)
		}
	}
	if msg := p3Ready(t, connB); msg.Type != "runner.idle" {
		t.Fatalf("more than limit copied: %#v", msg)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/jobs/copy-consistent", map[string]any{
		"runner_id": uuid.NewString(),
	}); code != http.StatusNotFound {
		t.Fatalf("unknown copy runner should 404: %d %s", code, body)
	}
}

func TestPhase3RunnerProxySlotBackupAndLoad(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET connected=false,active_slots=0`); err != nil {
		t.Fatal(err)
	}
	syncID := uuid.New()
	syncConn, welcome := dialPhase3Sync(t, env.phaseURL, syncID, "online-sync", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	ackPhase3Snapshot(t, syncConn, initial)
	syncProxies := []string{"http://user:pass@sync1.test:8080", "http://user:pass@sync2.test:8080"}
	submitted := submitPhase3ConfigOK(t, env, syncID, initial.ConfigRevision, "online-sync", "ready", 2, syncProxies)
	readPhase3Apply(t, syncConn, submitted.Operation)
	confirmed := confirmPhase3Apply(t, syncConn, submitted.Operation)

	legacyID := uuid.New()
	dialPhase3Sync(t, env.phaseURL, legacyID, "online-legacy", 1, []string{"phase3"})
	legacyProxies := []string{"http://user:pass@legacy.test:8080"}
	if _, err := env.store.UpdateRunnerProxies(ctx, legacyID, legacyProxies); err != nil {
		t.Fatal(err)
	}

	offlineID := uuid.New()
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.runners(id,name,state,slot_limit,connected) VALUES($1,'offline-runner','ready',1,false)`, offlineID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.runner_proxies(runner_id,line_no,proxy) VALUES($1,1,$2)`, offlineID, "http://user:pass@offline.test:8080"); err != nil {
		t.Fatal(err)
	}

	code, body := p3Request(t, "PUT", env.phaseURL+"/api/v3/runner-proxy-slots/1", nil)
	if code != http.StatusOK {
		t.Fatalf("save proxy slot status %d: %s", code, body)
	}
	var saved phase3.RunnerProxySlot
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Slot != 1 || saved.SavedAt == nil || saved.RunnerCount != 2 || saved.ProxyCount != 3 {
		t.Fatalf("backup should capture only online runners: %#v", saved)
	}

	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/runner-proxy-slots", nil)
	if code != http.StatusOK {
		t.Fatalf("list proxy slots status %d: %s", code, body)
	}
	var listed struct {
		Items []phase3.RunnerProxySlot `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 5 || listed.Items[0].SavedAt == nil || listed.Items[1].SavedAt != nil {
		t.Fatalf("expected exactly five fixed slots: %#v", listed.Items)
	}
	if code, body = p3Request(t, "PUT", env.phaseURL+"/api/v3/runner-proxy-slots/6", nil); code != http.StatusBadRequest {
		t.Fatalf("out-of-range slot should be rejected: %d %s", code, body)
	}
	if code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/runner-proxy-slots/2/load", nil); code != http.StatusConflict || !strings.Contains(body, "slot_empty") {
		t.Fatalf("empty slot load should conflict: %d %s", code, body)
	}

	newSyncProxies := []string{"http://user:pass@newsync.test:8080"}
	submittedNew := submitPhase3ConfigOK(t, env, syncID, confirmed.ConfigRevision, "online-sync", "ready", 2, newSyncProxies)
	readPhase3Apply(t, syncConn, submittedNew.Operation)
	confirmPhase3Apply(t, syncConn, submittedNew.Operation)
	if _, err := env.store.UpdateRunnerProxies(ctx, legacyID, []string{"http://user:pass@newlegacy.test:8080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runner_proxies SET proxy=$2 WHERE runner_id=$1`, offlineID, "http://user:pass@newoffline.test:8080"); err != nil {
		t.Fatal(err)
	}

	code, body = p3Request(t, "POST", env.phaseURL+"/api/v3/runner-proxy-slots/1/load", nil)
	if code != http.StatusOK {
		t.Fatalf("load proxy slot status %d: %s", code, body)
	}
	var loaded struct {
		Applied   int      `json:"applied"`
		Unchanged int      `json:"unchanged"`
		Failed    int      `json:"failed"`
		Errors    []string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.Applied != 2 || loaded.Unchanged != 0 || loaded.Failed != 0 {
		t.Fatalf("unexpected load result: %#v", loaded)
	}

	msg := readEnvelopeWithin(t, syncConn, 5*time.Second)
	if msg.Type != "runner.config.apply" {
		t.Fatalf("expected runner.config.apply for online sync runner, got %#v payload=%s", msg, msg.Payload)
	}
	var apply phase3ApplyPayload
	if err := json.Unmarshal(msg.Payload, &apply); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(apply.Config.Proxies, syncProxies) || apply.Config.Name != "online-sync" || apply.Config.WorkerLimit != 2 {
		t.Fatalf("loaded config = %#v, want proxies %#v", apply.Config, syncProxies)
	}
	confirmPhase3Apply(t, syncConn, phase3.RunnerConfigOperation{ID: apply.OperationID, BaseRevision: apply.BaseRevision, Config: apply.Config})

	legacySnap := phase3Snapshot(t, env, legacyID)
	if !slices.Equal(legacySnap.Config.Proxies, legacyProxies) {
		t.Fatalf("legacy online runner proxies = %#v, want %#v", legacySnap.Config.Proxies, legacyProxies)
	}
	legacyText, err := env.store.RunnerProxies(ctx, legacyID)
	if err != nil || legacyText != legacyProxies[0]+"\n" {
		t.Fatalf("legacy proxy rows = %q err=%v", legacyText, err)
	}
	offlineText, err := env.store.RunnerProxies(ctx, offlineID)
	if err != nil || offlineText != "http://user:pass@newoffline.test:8080\n" {
		t.Fatalf("offline runner should not be restored: %q err=%v", offlineText, err)
	}
}

func TestPhase3SplitRunnerProxies(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	if _, err := env.store.DB.Exec(ctx, `UPDATE phase3.runners SET connected=false,active_slots=0`); err != nil {
		t.Fatal(err)
	}
	proxies := []string{
		"http://user:pass@split1.test:8080",
		"http://user:pass@split2.test:8080",
		"http://user:pass@split3.test:8080",
		"http://user:pass@split4.test:8080",
		"http://user:pass@split5.test:8080",
	}
	text := strings.Join(proxies, "\n")
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/runner-proxies/split", map[string]string{"text": " \n "}); code != http.StatusBadRequest || !strings.Contains(body, "invalid_runner") {
		t.Fatalf("empty split should be rejected: %d %s", code, body)
	}
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/runner-proxies/split", map[string]string{"text": text}); code != http.StatusConflict || !strings.Contains(body, "no_online_runners") {
		t.Fatalf("split without online runners should conflict: %d %s", code, body)
	}

	syncID := uuid.New()
	syncConn, welcome := dialPhase3Sync(t, env.phaseURL, syncID, "online-sync", 2, []string{"phase3", "config_sync"})
	ackPhase3Snapshot(t, syncConn, welcomePhase3Snapshot(t, welcome))

	legacyID := uuid.New()
	dialPhase3Sync(t, env.phaseURL, legacyID, "online-legacy", 1, []string{"phase3"})
	if _, err := env.store.UpdateRunnerProxies(ctx, legacyID, []string{"http://user:pass@legacy-old.test:8080"}); err != nil {
		t.Fatal(err)
	}

	offlineID := uuid.New()
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.runners(id,name,state,slot_limit,connected) VALUES($1,'offline-runner','ready',1,false)`, offlineID); err != nil {
		t.Fatal(err)
	}
	offlineProxy := "http://user:pass@split-offline.test:8080"
	if _, err := env.store.DB.Exec(ctx, `INSERT INTO phase3.runner_proxies(runner_id,line_no,proxy) VALUES($1,1,$2)`, offlineID, offlineProxy); err != nil {
		t.Fatal(err)
	}

	code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/runner-proxies/split", map[string]string{"text": text})
	if code != http.StatusOK {
		t.Fatalf("split proxy status %d: %s", code, body)
	}
	var split struct {
		Runners   int      `json:"runners"`
		Proxies   int      `json:"proxies"`
		Applied   int      `json:"applied"`
		Unchanged int      `json:"unchanged"`
		Failed    int      `json:"failed"`
		Errors    []string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &split); err != nil {
		t.Fatal(err)
	}
	if split.Runners != 2 || split.Proxies != 5 || split.Applied != 2 || split.Unchanged != 0 || split.Failed != 0 {
		t.Fatalf("unexpected split result: %#v", split)
	}

	msg := readEnvelopeWithin(t, syncConn, 5*time.Second)
	if msg.Type != "runner.config.apply" {
		t.Fatalf("expected runner.config.apply for online sync runner, got %#v payload=%s", msg, msg.Payload)
	}
	var apply phase3ApplyPayload
	if err := json.Unmarshal(msg.Payload, &apply); err != nil {
		t.Fatal(err)
	}
	confirmPhase3Apply(t, syncConn, phase3.RunnerConfigOperation{ID: apply.OperationID, BaseRevision: apply.BaseRevision, Config: apply.Config})

	legacySnap := phase3Snapshot(t, env, legacyID)
	syncLen, legacyLen := len(apply.Config.Proxies), len(legacySnap.Config.Proxies)
	if syncLen+legacyLen != len(proxies) || syncLen-legacyLen > 1 || legacyLen-syncLen > 1 {
		t.Fatalf("split should divide proxies evenly: sync=%d legacy=%d", syncLen, legacyLen)
	}
	got := append(append([]string{}, apply.Config.Proxies...), legacySnap.Config.Proxies...)
	slices.Sort(got)
	want := append([]string{}, proxies...)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("split proxies = %v, want %v", got, want)
	}
	if slices.Contains(legacySnap.Config.Proxies, "http://user:pass@legacy-old.test:8080") {
		t.Fatalf("split should overwrite old proxies: %v", legacySnap.Config.Proxies)
	}
	offlineText, err := env.store.RunnerProxies(ctx, offlineID)
	if err != nil || offlineText != offlineProxy+"\n" {
		t.Fatalf("offline runner should not be touched by split: %q err=%v", offlineText, err)
	}
}
