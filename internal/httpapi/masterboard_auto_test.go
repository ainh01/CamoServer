package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"camoucat.local/server/internal/mailedu"
	"camoucat.local/server/internal/masterboardautomation"
	"camoucat.local/server/internal/runnerhub"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type fakeMaileduState struct {
	mu             sync.Mutex
	balance        float64
	entries        []string
	profileCalls   int
	buyCalls       int
	amounts        []int
	profileEntered chan<- struct{}
	profileRelease <-chan struct{}
}

func (f *fakeMaileduState) blockProfile(entered chan<- struct{}, release <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profileEntered = entered
	f.profileRelease = release
}

func newFakeMailedu(t *testing.T, balance float64, entries []string) (*mailedu.Client, *fakeMaileduState) {
	t.Helper()
	state := &fakeMaileduState{balance: balance, entries: entries}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/profile":
			state.profileCalls++
			if state.profileEntered != nil || state.profileRelease != nil {
				entered, release := state.profileEntered, state.profileRelease
				state.mu.Unlock()
				if entered != nil {
					entered <- struct{}{}
				}
				if release != nil {
					<-release
				}
				state.mu.Lock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"username": "tester", "money": state.balance},
			})
		case "/buy":
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse buy form: %v", err)
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			state.buyCalls++
			amount, _ := strconv.Atoi(r.FormValue("amount"))
			state.amounts = append(state.amounts, amount)
			if r.FormValue("id") != mailedu.ProductID {
				t.Errorf("unexpected product id %q", r.FormValue("id"))
			}
			state.balance -= float64(amount) * mailedu.UnitPriceVND
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": state.entries})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := &mailedu.Client{
		HTTP:       server.Client(),
		ProfileURL: server.URL + "/profile",
		BuyURL:     server.URL + "/buy",
		APIKey:     "test-key",
		Product:    mailedu.ProductID,
		Price:      mailedu.UnitPriceVND,
	}
	return client, state
}

func (f *fakeMaileduState) snapshot() (profileCalls, buyCalls int, amounts []int, balance float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.profileCalls, f.buyCalls, append([]int(nil), f.amounts...), f.balance
}

func setMasterboardSettings(t *testing.T, env p3Env, buy, reg, target int) {
	t.Helper()
	setMasterboardSettingsMode(t, env, buy, reg, target, false)
}

func setMasterboardSettingsMode(t *testing.T, env p3Env, buy, reg, target int, costOptimized bool) {
	t.Helper()
	if _, err := env.main.DB.Exec(context.Background(), `UPDATE masterboard_settings SET auto_buy_below=$1, auto_reg_below=$2, phase3_target=$3, cost_optimized=$4, updated_at=now() WHERE id=true`, buy, reg, target, costOptimized); err != nil {
		t.Fatal(err)
	}
}

func insertGoogleAvailable(t *testing.T, env p3Env, email string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := env.main.DB.Exec(context.Background(), `INSERT INTO google_accounts(id,email,password,login_url,state) VALUES($1,$2,'pw','https://accounts.google.com','available')`, id, email); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertProxy(t *testing.T, env p3Env) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := env.main.DB.Exec(context.Background(), `INSERT INTO proxies(id,scheme,host,port,enabled) VALUES($1,'http','127.0.0.1',8080,true)`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertRoblox(t *testing.T, env p3Env, username, cookie, state string, archived bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if archived {
		if _, err := env.main.DB.Exec(context.Background(), `INSERT INTO roblox_accounts(id,username,cookie,state,deleted_at) VALUES($1,$2,$3,$4,now())`, id, username, cookie, state); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if _, err := env.main.DB.Exec(context.Background(), `INSERT INTO roblox_accounts(id,username,cookie,state) VALUES($1,$2,$3,$4)`, id, username, cookie, state); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMasterboardAutoBuyShortfallAndSingleFlight(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 3, 0, 0)
	insertGoogleAvailable(t, env, "existing@example.com")
	client, fake := newFakeMailedu(t, 5000, []string{
		"a@example.com|pw-a|https://mail.google.com",
		"A@Example.com|pw-dup|https://mail.google.com",
		"b@example.com|pw-b|https://mail.google.com",
		"c@example.com|pw-c|https://mail.google.com",
	})

	const callers = 8
	results := make([]int, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = env.main.AutoBuyGoogle(ctx, client)
		}(i)
	}
	wg.Wait()
	total := 0
	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		total += results[i]
	}
	if total != 2 {
		t.Fatalf("expected shortfall 2 bought once, got %d", total)
	}
	profileCalls, buyCalls, amounts, balance := fake.snapshot()
	if profileCalls != 1 || buyCalls != 1 {
		t.Fatalf("expected one profile and one buy call, got profile=%d buy=%d", profileCalls, buyCalls)
	}
	if len(amounts) != 1 || amounts[0] != 2 {
		t.Fatalf("expected one buy of amount 2, got %v", amounts)
	}
	if balance != 5000-2*mailedu.UnitPriceVND {
		t.Fatalf("unexpected fake balance %v", balance)
	}

	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("repeated tick should do nothing, got n=%d err=%v", n, err)
	}
	if profileCalls, buyCalls, _, _ := fake.snapshot(); profileCalls != 1 || buyCalls != 1 {
		t.Fatalf("repeated tick called Mailedu again: profile=%d buy=%d", profileCalls, buyCalls)
	}
	rows, err := env.main.DB.Query(ctx, `SELECT normalized_email FROM google_accounts WHERE state='available' AND deleted_at IS NULL ORDER BY normalized_email`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var emails []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			t.Fatal(err)
		}
		emails = append(emails, email)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(emails, ",") != "a@example.com,b@example.com,existing@example.com" {
		t.Fatalf("unexpected available accounts %v", emails)
	}
}

func TestMasterboardAutoBuyBalanceCap(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 5, 0, 0)
	client, fake := newFakeMailedu(t, 252, []string{
		"one@example.com|pw1|https://mail.google.com",
		"two@example.com|pw2|https://mail.google.com",
	})
	n, err := env.main.AutoBuyGoogle(ctx, client)
	if err != nil || n != 2 {
		t.Fatalf("expected balance-capped purchase of 2, got n=%d err=%v", n, err)
	}
	_, buyCalls, amounts, balance := fake.snapshot()
	if buyCalls != 1 || len(amounts) != 1 || amounts[0] != 2 || balance != 0 {
		t.Fatalf("unexpected buy calls=%d amounts=%v balance=%v", buyCalls, amounts, balance)
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("empty balance tick should do nothing, got n=%d err=%v", n, err)
	}
	profileCalls, buyCalls, _, _ := fake.snapshot()
	if profileCalls != 2 || buyCalls != 1 {
		t.Fatalf("empty balance should only refresh profile: profile=%d buy=%d", profileCalls, buyCalls)
	}
	var available int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM google_accounts WHERE state='available' AND deleted_at IS NULL`).Scan(&available); err != nil {
		t.Fatal(err)
	}
	if available != 2 {
		t.Fatalf("expected 2 available accounts, got %d", available)
	}
}

func TestMasterboardAutoRegisterShortfallAndSingleFlight(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 3, 0)
	insertRoblox(t, env, "existing_persistent", "cookie_existing", "persistent", false)
	for i := 0; i < 4; i++ {
		insertGoogleAvailable(t, env, fmt.Sprintf("reg%d@example.com", i))
	}
	insertProxy(t, env)

	const callers = 8
	results := make([]int, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = env.main.AutoRegisterPersistent(ctx)
		}(i)
	}
	wg.Wait()
	total := 0
	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		total += results[i]
	}
	if total != 2 {
		t.Fatalf("expected shortfall 2 created once, got %d", total)
	}
	var jobs int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE type='phase1_phase2_harvest' AND state='queued'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 2 {
		t.Fatalf("expected 2 queued phase 2 jobs, got %d", jobs)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("repeated tick should do nothing, got n=%d err=%v", n, err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE type='phase1_phase2_harvest'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 2 {
		t.Fatalf("repeated tick created duplicates: %d jobs", jobs)
	}
	var persistent int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL`).Scan(&persistent); err != nil {
		t.Fatal(err)
	}
	if persistent != 1 {
		t.Fatalf("expected existing persistent account untouched, got %d", persistent)
	}
}

func TestMasterboardAutoRegisterReleasesStalePinnedJob(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 20, 0)
	for i := 1; i <= 19; i++ {
		insertRoblox(t, env, fmt.Sprintf("persistent_%02d", i), fmt.Sprintf("cookie_persistent_%02d", i), "persistent", false)
	}
	googleID := insertGoogleAvailable(t, env, "pinned@example.com")
	insertGoogleAvailable(t, env, "spare@example.com")
	insertProxy(t, env)
	staleRunner, readyRunner := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{staleRunner, readyRunner} {
		if err := env.main.RunnerHello(ctx, id, "runner-"+id.String()[:8], "windows", "dev", 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	code, body := p3Request(t, "POST", env.mainURL+"/api/v1/jobs", map[string]any{
		"type": "phase1_phase2_harvest", "google_account_id": googleID.String(), "requested_runner_id": staleRunner.String(),
	})
	if code != http.StatusCreated {
		t.Fatalf("create pinned job: %d %s", code, body)
	}
	var created struct {
		JobIDs []string `json:"job_ids"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.JobIDs) != 1 {
		t.Fatalf("expected 1 created job: %s", body)
	}
	jobID, err := uuid.Parse(created.JobIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if assignment, err := env.main.Lease(ctx, staleRunner); err != nil || assignment.Job.ID != jobID {
		t.Fatalf("stale runner did not lease pinned job: %#v %v", assignment, err)
	}
	env.main.RunnerDisconnected(ctx, staleRunner)
	if _, err := env.main.DB.Exec(ctx, `UPDATE jobs SET lease_expires_at=now()-interval '1 minute' WHERE id=$1`, jobID); err != nil {
		t.Fatal(err)
	}
	if err := env.main.ReapExpired(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var requested *uuid.UUID
	if err := env.main.DB.QueryRow(ctx, `SELECT state,requested_runner_id FROM jobs WHERE id=$1`, jobID).Scan(&state, &requested); err != nil {
		t.Fatal(err)
	}
	if state != "queued" || requested != nil {
		t.Fatalf("reaper left state=%s requested_runner_id=%v", state, requested)
	}
	if copied, err := env.main.AutoRegisterPersistent(ctx); err != nil || copied != 0 {
		t.Fatalf("19 persistent + 1 queued job at threshold 20 must not create reg work, got copied=%d err=%v", copied, err)
	}
	if assignment, err := env.main.Lease(ctx, readyRunner); err != nil || assignment.Job.ID != jobID {
		t.Fatalf("connected runner did not lease released job: %#v %v", assignment, err)
	}
	if copied, err := env.main.AutoRegisterPersistent(ctx); err != nil || copied != 0 {
		t.Fatalf("19 persistent + 1 active job at threshold 20 must not create duplicate reg work, got copied=%d err=%v", copied, err)
	}
	if _, err := env.main.DB.Exec(ctx, `UPDATE jobs SET state='failed',active_attempt_id=NULL,lease_expires_at=NULL,finished_at=now(),error_code='test_failed' WHERE id=$1`, jobID); err != nil {
		t.Fatal(err)
	}
	insertRoblox(t, env, "persistent_20", "cookie_persistent_20", "persistent", false)
	if copied, err := env.main.AutoRegisterPersistent(ctx); err != nil || copied != 0 {
		t.Fatalf("20 persistent at threshold 20 must not create reg work, got copied=%d err=%v", copied, err)
	}
	var total, queued int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state='queued') FROM jobs`).Scan(&total, &queued); err != nil {
		t.Fatal(err)
	}
	if total != 1 || queued != 0 {
		t.Fatalf("unexpected main jobs total=%d queued=%d", total, queued)
	}
}

func TestMasterboardPhase3TargetDownloadAndNoRetry(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 0, 3)
	oldAccount := insertRoblox(t, env, "olduser", "oldcookie", "harvested", true)
	if _, err := env.main.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,roblox_account_id,payload,cookie_hash,state,max_attempts,downloaded_at,finished_at) VALUES($1,$2,'{}'::jsonb,$3,'succeeded',1,now(),now())`, uuid.New(), oldAccount, "old-"+uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	consistent := make([]uuid.UUID, 0, 5)
	for i := 1; i <= 5; i++ {
		consistent = append(consistent, insertRoblox(t, env, fmt.Sprintf("consistent%d", i), fmt.Sprintf("cookie_%d", i), "persistent", false))
		if _, err := env.main.DB.Exec(ctx, `UPDATE roblox_accounts SET created_at=$2 WHERE id=$1`, consistent[i-1], time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}

	copied, err := env.store.EnsureHarvestedTarget(ctx)
	if err != nil || copied != 3 {
		t.Fatalf("expected copy of 3 accounts, got copied=%d err=%v", copied, err)
	}
	rows, err := env.main.DB.Query(ctx, `SELECT id::text, max_attempts FROM phase3.jobs WHERE state IN ('queued','assigned','running') ORDER BY created_at,id`)
	if err != nil {
		t.Fatal(err)
	}
	active := map[string]int{}
	for rows.Next() {
		var id string
		var maxAttempts int
		if err := rows.Scan(&id, &maxAttempts); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		active[id] = maxAttempts
	}
	rows.Close()
	if len(active) != 3 {
		t.Fatalf("expected 3 active Phase 3 jobs, got %d", len(active))
	}
	for id, maxAttempts := range active {
		if maxAttempts != 200 {
			t.Fatalf("job %s has max_attempts=%d, want 200", id, maxAttempts)
		}
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 0 {
		t.Fatalf("repeated tick should do nothing, got copied=%d err=%v", copied, err)
	}

	conn, _ := p3Dial(t, env.phaseURL, "/api/v3/ws", "target-runner", 1)
	first := p3Ready(t, conn)
	job1, account1, _ := p3Work(t, first)
	job1ID := first.JobID.String()
	account1ID := job1["roblox_account_id"].(string)
	cookie1 := account1["cookie"].(string)
	if reply := p3Result(t, conn, first, map[string]any{"outcome": "succeeded", "username": "harvested_one", "password": "pw_one", "roblox_cookie": cookie1}); reply.Type != "job.ack_result" {
		t.Fatalf("success not acknowledged: %#v", reply)
	}
	if job := p3Job(t, env, job1ID); job["state"] != "succeeded" || job["max_attempts"].(float64) != 200 {
		t.Fatalf("unexpected completed job: %#v", job)
	}
	var state string
	var deletedAt *time.Time
	if err := env.main.DB.QueryRow(ctx, `SELECT state, deleted_at FROM roblox_accounts WHERE id=$1`, account1ID).Scan(&state, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "harvested" || deletedAt != nil {
		t.Fatalf("successful account should be harvested before download: state=%s deleted=%v", state, deletedAt)
	}

	code, exported := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/export", nil)
	if code != http.StatusOK || !strings.Contains(exported, "harvested_one:pw_one:"+cookie1) {
		t.Fatalf("unexpected export status=%d body=%q", code, exported)
	}
	if code, exported := p3Request(t, "GET", env.phaseURL+"/api/v3/jobs/export", nil); code != http.StatusOK || exported != "" {
		t.Fatalf("second export should be empty: status=%d body=%q", code, exported)
	}
	var downloadedAt *time.Time
	if err := env.main.DB.QueryRow(ctx, `SELECT downloaded_at FROM phase3.jobs WHERE id=$1`, job1ID).Scan(&downloadedAt); err != nil {
		t.Fatal(err)
	}
	if downloadedAt == nil {
		t.Fatal("export did not mark the job downloaded")
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT state, deleted_at FROM roblox_accounts WHERE id=$1`, account1ID).Scan(&state, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if state != "harvested" || deletedAt == nil {
		t.Fatalf("download should archive the harvested account: state=%s deleted=%v", state, deletedAt)
	}

	type robloxSummary struct {
		Persistent     int `json:"persistent"`
		Harvested      int `json:"harvested"`
		HarvestedTotal int `json:"harvested_total"`
	}
	readSummary := func() robloxSummary {
		t.Helper()
		code, body := p3Request(t, "GET", env.mainURL+"/api/v1/roblox-accounts/summary", nil)
		if code != http.StatusOK {
			t.Fatalf("summary status %d: %s", code, body)
		}
		var summary robloxSummary
		if err := json.Unmarshal([]byte(body), &summary); err != nil {
			t.Fatal(err)
		}
		return summary
	}
	if summary := readSummary(); summary.HarvestedTotal != 2 || summary.Harvested != 0 || summary.Persistent != 2 {
		t.Fatalf("unexpected summary after download: %+v", summary)
	}
	rows, err = env.main.DB.Query(ctx, `SELECT id FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL ORDER BY created_at,id`)
	if err != nil {
		t.Fatal(err)
	}
	var remaining []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		remaining = append(remaining, id)
	}
	rows.Close()
	if len(remaining) != 2 {
		t.Fatalf("expected 2 visible consistent accounts after first copy, got %d", len(remaining))
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 1 {
		t.Fatalf("download should lower pending progress and copy 1 replacement, got copied=%d err=%v", copied, err)
	}
	var replacementID string
	var replacementAccount string
	if err := env.main.DB.QueryRow(ctx, `SELECT id::text, roblox_account_id::text FROM phase3.jobs WHERE state='queued' AND roblox_account_id=$1`, remaining[0]).Scan(&replacementID, &replacementAccount); err != nil {
		t.Fatal(err)
	}
	if replacementAccount != remaining[0].String() {
		t.Fatalf("replacement account = %s, want %s", replacementAccount, remaining[0])
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 0 {
		t.Fatalf("repeated tick after download replacement should do nothing, got copied=%d err=%v", copied, err)
	}

	second := p3Ready(t, conn)
	job2, _, _ := p3Work(t, second)
	job2ID := second.JobID.String()
	account2ID := job2["roblox_account_id"].(string)
	for attempt := 1; attempt <= 200; attempt++ {
		if reply := p3Result(t, conn, second, map[string]any{"outcome": "failed", "error_code": "boom", "error_message": "registration failed"}); reply.Type != "job.ack_result" {
			t.Fatalf("failure not acknowledged: %#v", reply)
		}
		job := p3Job(t, env, job2ID)
		if job["max_attempts"].(float64) != 200 || job["attempt_number"].(float64) != float64(attempt) {
			t.Fatalf("unexpected failed attempt %d: %#v", attempt, job)
		}
		if attempt < 200 {
			if job["state"] != "queued" {
				t.Fatalf("failure before max attempts should requeue the job: %#v", job)
			}
			if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 0 {
				t.Fatalf("retrying job should keep its reservation, got copied=%d err=%v", copied, err)
			}
			second = p3Ready(t, conn)
			if second.Type != "job.assign" || second.JobID.String() != job2ID {
				t.Fatalf("retry should lease the same job: %#v", second)
			}
			p3Work(t, second)
			continue
		}
		if job["state"] != "failed" {
			t.Fatalf("unexpected failed job after max attempts: %#v", job)
		}
	}

	var lastConsistent uuid.UUID
	if err := env.main.DB.QueryRow(ctx, `SELECT id FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL`).Scan(&lastConsistent); err != nil {
		t.Fatal(err)
	}
	if lastConsistent != remaining[1] {
		t.Fatalf("last consistent account = %s, want %s", lastConsistent, remaining[1])
	}
	copied, err = env.store.EnsureHarvestedTarget(ctx)
	if err != nil || copied != 1 {
		t.Fatalf("expected failure to free its reservation and copy remaining consistent account, got copied=%d err=%v", copied, err)
	}
	if job := p3Job(t, env, job2ID); job["state"] != "failed" {
		t.Fatalf("failed job was retried or requeued: %#v", job)
	}
	var activeID string
	var activeAccount string
	if err := env.main.DB.QueryRow(ctx, `SELECT id::text, roblox_account_id::text FROM phase3.jobs WHERE state='queued' AND roblox_account_id=$1`, lastConsistent).Scan(&activeID, &activeAccount); err != nil {
		t.Fatal(err)
	}
	if activeID == job2ID || activeID == replacementID || activeAccount == account2ID || activeAccount != lastConsistent.String() {
		t.Fatalf("unexpected replacement job active=%s account=%s", activeID, activeAccount)
	}
	var queued int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE state='queued' AND roblox_account_id IS NOT NULL`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 3 {
		t.Fatalf("expected 3 queued Phase 3 jobs after failure replacement, got %d", queued)
	}
	if summary := readSummary(); summary.HarvestedTotal != 2 || summary.Persistent != 0 {
		t.Fatalf("unexpected summary after failed attempt and replacement: %+v", summary)
	}
}

func TestMasterboardPhase3TargetCountsLiveHarvested(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 0, 3)
	consistent := make([]uuid.UUID, 0, 4)
	for i := 1; i <= 4; i++ {
		consistent = append(consistent, insertRoblox(t, env, fmt.Sprintf("live_consistent_%d", i), fmt.Sprintf("live_cookie_%d", i), "persistent", false))
		if _, err := env.main.DB.Exec(ctx, `UPDATE roblox_accounts SET created_at=$2 WHERE id=$1`, consistent[i-1], time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	liveHarvested := insertRoblox(t, env, "live_harvested", "live_harvested_cookie", "harvested", false)
	archivedHarvested := insertRoblox(t, env, "archived_harvested", "archived_harvested_cookie", "harvested", true)
	reservedAccount := insertRoblox(t, env, "reserved_account", "reserved_cookie", "persistent", true)
	insertJob := func(account *uuid.UUID, state string, downloaded bool) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := env.main.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,roblox_account_id,payload,cookie_hash,state,max_attempts,downloaded_at,finished_at)
			VALUES($1,$2,'{}'::jsonb,$3,$4,1,CASE WHEN $5 THEN now() END,CASE WHEN $4<>'queued' THEN now() END)`, id, account, "target-"+id.String(), state, downloaded); err != nil {
			t.Fatal(err)
		}
		return id
	}
	insertJob(&liveHarvested, "succeeded", true)
	insertJob(&archivedHarvested, "succeeded", false)
	insertJob(nil, "failed", false)
	insertJob(nil, "canceled", false)
	activeJobID := insertJob(&reservedAccount, "queued", false)

	copied, err := env.store.EnsureHarvestedTarget(ctx)
	if err != nil || copied != 1 {
		t.Fatalf("target 3 with 1 live harvested + 1 active should copy 1 (pending and archived rows do not add to it), got copied=%d err=%v", copied, err)
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 0 {
		t.Fatalf("1 live harvested + 2 active should satisfy target 3, got copied=%d err=%v", copied, err)
	}
	if _, err := env.main.DB.Exec(ctx, `UPDATE phase3.jobs SET state='failed', finished_at=now() WHERE id=$1`, activeJobID); err != nil {
		t.Fatal(err)
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 1 {
		t.Fatalf("1 live harvested + 1 active after failure should copy 1 new account, got copied=%d err=%v", copied, err)
	}
	var failedJobs, activeJobs int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state='failed'), count(*) FILTER (WHERE state IN ('queued','assigned','running') AND roblox_account_id IS NOT NULL) FROM phase3.jobs`).Scan(&failedJobs, &activeJobs); err != nil {
		t.Fatal(err)
	}
	if failedJobs != 2 || activeJobs != 2 {
		t.Fatalf("expected failed jobs untouched and 2 active jobs (sum with 1 harvested >= 3), failed=%d active=%d", failedJobs, activeJobs)
	}
}

func TestMasterboardPhase3TargetDoesNotFillAboveLiveHarvested(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 0, 40)
	for i := 0; i < 163; i++ {
		account := insertRoblox(t, env, fmt.Sprintf("harv_%d", i), fmt.Sprintf("harv_cookie_%d", i), "harvested", false)
		if i >= 131 {
			if _, err := env.main.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,roblox_account_id,payload,cookie_hash,state,max_attempts) VALUES($1,$2,'{}'::jsonb,$3,'queued',1)`, uuid.New(), account, fmt.Sprintf("harv-hash-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 32; i++ {
		account := insertRoblox(t, env, fmt.Sprintf("copied_%d", i), fmt.Sprintf("copied_cookie_%d", i), "persistent", true)
		if _, err := env.main.DB.Exec(ctx, `INSERT INTO phase3.jobs(id,roblox_account_id,payload,cookie_hash,state,max_attempts) VALUES($1,$2,'{}'::jsonb,$3,'queued',1)`, uuid.New(), account, fmt.Sprintf("copied-hash-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	before := 0
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	copied, err := env.store.EnsureHarvestedTarget(ctx)
	if err != nil || copied != 0 {
		t.Fatalf("163 live harvested > target 40 must copy nothing, got copied=%d err=%v", copied, err)
	}
	after := 0
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("Phase 3 job count changed from %d to %d while target already exceeded", before, after)
	}
}

func TestMasterboardPhase3TargetConcurrentShortfall(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 0, 3)
	insertRoblox(t, env, "archived_harvested", "archived_cookie", "harvested", true)
	for i := 0; i < 5; i++ {
		insertRoblox(t, env, fmt.Sprintf("consistent_%d", i), fmt.Sprintf("consistent_cookie_%d", i), "persistent", false)
	}

	const callers = 8
	results := make([]int, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = env.store.EnsureHarvestedTarget(ctx)
		}(i)
	}
	wg.Wait()
	total := 0
	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		total += results[i]
	}
	if total != 3 {
		t.Fatalf("expected harvested shortfall 3 copied once, got %d", total)
	}
	var jobs int
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE state IN ('queued','assigned','running') AND roblox_account_id IS NOT NULL`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 3 {
		t.Fatalf("expected 3 active Phase 3 jobs, got %d", jobs)
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 0 {
		t.Fatalf("repeated tick should do nothing, got copied=%d err=%v", copied, err)
	}
}

func TestMasterboardSettingsValidation(t *testing.T) {
	env := newPhase3(t)
	code, initial := p3Request(t, "GET", env.mainURL+"/api/v1/masterboard/settings", nil)
	if code != http.StatusOK || !strings.Contains(initial, `"cost_optimized":true`) {
		t.Fatalf("get settings status=%d body=%s", code, initial)
	}
	for name, payload := range map[string]map[string]any{
		"missing field": {"auto_buy_below": 1, "auto_reg_below": 2},
		"missing cost":  {"auto_buy_below": 1, "auto_reg_below": 2, "phase3_target": 3},
		"negative":      {"auto_buy_below": 1, "auto_reg_below": 2, "phase3_target": -1, "cost_optimized": false},
	} {
		code, body := p3Request(t, "PUT", env.mainURL+"/api/v1/masterboard/settings", payload)
		if code != http.StatusBadRequest || !strings.Contains(body, "invalid_settings") {
			t.Fatalf("%s: status=%d body=%s", name, code, body)
		}
	}
	code, unchanged := p3Request(t, "GET", env.mainURL+"/api/v1/masterboard/settings", nil)
	if code != http.StatusOK || unchanged != initial {
		t.Fatalf("invalid updates changed settings: status=%d before=%s after=%s", code, initial, unchanged)
	}

	code, body := p3Request(t, "PUT", env.mainURL+"/api/v1/masterboard/settings", map[string]any{
		"auto_buy_below": 4,
		"auto_reg_below": 0,
		"phase3_target":  6,
		"cost_optimized": false,
	})
	if code != http.StatusOK {
		t.Fatalf("valid update status=%d body=%s", code, body)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(body), &settings); err != nil {
		t.Fatal(err)
	}
	if settings["auto_buy_below"].(float64) != 4 || settings["auto_reg_below"].(float64) != 0 || settings["phase3_target"].(float64) != 6 || settings["cost_optimized"].(bool) {
		t.Fatalf("unexpected saved settings: %#v", settings)
	}
	code, saved := p3Request(t, "GET", env.mainURL+"/api/v1/masterboard/settings", nil)
	if code != http.StatusOK || saved != body {
		t.Fatalf("get after update status=%d body=%s want=%s", code, saved, body)
	}
}

func TestMasterboardCostOptimizedBuyAndRegister(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettingsMode(t, env, 50, 50, 3, true)
	insertGoogleAvailable(t, env, "seed@example.com")
	insertProxy(t, env)
	client, fake := newFakeMailedu(t, 10000, []string{
		"buy1@example.com|pw1|https://mail.google.com",
		"buy2@example.com|pw2|https://mail.google.com",
		"buy3@example.com|pw3|https://mail.google.com",
	})
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 2 {
		t.Fatalf("cost-optimized auto-buy bought=%d err=%v, want 2", n, err)
	}
	_, buyCalls, amounts, _ := fake.snapshot()
	if buyCalls != 1 || len(amounts) != 1 || amounts[0] != 2 {
		t.Fatalf("unexpected Mailedu calls: buy=%d amounts=%v", buyCalls, amounts)
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("covered target should not buy again: bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 3 {
		t.Fatalf("cost-optimized auto-reg created=%d err=%v, want 3", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("covered target should not create more jobs: created=%d err=%v", n, err)
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("active Phase 2 jobs cover the target: bought=%d err=%v", n, err)
	}
	var jobs, freeGoogle int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE type='phase1_phase2_harvest' AND state='queued'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM google_accounts g WHERE g.state='available' AND g.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.google_account_id=g.id AND j.state IN ('queued','assigned','running'))`).Scan(&freeGoogle); err != nil {
		t.Fatal(err)
	}
	if jobs != 3 || freeGoogle != 0 {
		t.Fatalf("unexpected cost pipeline stock: jobs=%d free_google=%d", jobs, freeGoogle)
	}
}

func TestMasterboardCostOptimizedFailureReplacement(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettingsMode(t, env, 0, 0, 2, true)
	insertProxy(t, env)
	client, fake := newFakeMailedu(t, 10000, []string{
		"mail1@example.com|pw1|https://mail.google.com",
		"mail2@example.com|pw2|https://mail.google.com",
	})
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 2 {
		t.Fatalf("initial auto-buy bought=%d err=%v, want 2", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 2 {
		t.Fatalf("initial auto-reg created=%d err=%v, want 2", n, err)
	}
	type workJob struct {
		jobID, googleID uuid.UUID
	}
	readQueuedJobs := func() []workJob {
		t.Helper()
		rows, err := env.main.DB.Query(ctx, `SELECT id,google_account_id FROM jobs WHERE type='phase1_phase2_harvest' AND state='queued' ORDER BY created_at,id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var jobs []workJob
		for rows.Next() {
			var job workJob
			if err := rows.Scan(&job.jobID, &job.googleID); err != nil {
				t.Fatal(err)
			}
			jobs = append(jobs, job)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	finishPhase2 := func(jobs []workJob) {
		t.Helper()
		for i, job := range jobs {
			insertRoblox(t, env, fmt.Sprintf("persistent_%s_%d", job.jobID.String()[:8], i), fmt.Sprintf("cookie_%s_%d", job.jobID.String()[:8], i), "persistent", false)
			if _, err := env.main.DB.Exec(ctx, `UPDATE jobs SET state='succeeded',finished_at=now() WHERE id=$1`, job.jobID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.main.DB.Exec(ctx, `UPDATE google_accounts SET state='used' WHERE id=$1`, job.googleID); err != nil {
				t.Fatal(err)
			}
		}
	}
	finishPhase2(readQueuedJobs())
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("persistent supply should cover target: bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("persistent supply should not create jobs: created=%d err=%v", n, err)
	}
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 2 {
		t.Fatalf("copied=%d err=%v, want 2", copied, err)
	}
	var failedID uuid.UUID
	if err := env.main.DB.QueryRow(ctx, `SELECT id FROM phase3.jobs WHERE state='queued' ORDER BY created_at,id LIMIT 1`).Scan(&failedID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.main.DB.Exec(ctx, `UPDATE phase3.jobs SET state='failed',active_attempt_id=NULL,lease_expires_at=NULL,finished_at=now(),error_code='test_failed' WHERE id=$1`, failedID); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.entries = []string{"mail3@example.com|pw3|https://mail.google.com"}
	fake.mu.Unlock()
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 1 {
		t.Fatalf("failed Phase 3 job should buy one replacement: bought=%d err=%v", n, err)
	}
	_, buyCalls, amounts, _ := fake.snapshot()
	if buyCalls != 2 || len(amounts) != 2 || amounts[0] != 2 || amounts[1] != 1 {
		t.Fatalf("unexpected replacement purchase calls: buy=%d amounts=%v", buyCalls, amounts)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 1 {
		t.Fatalf("failed Phase 3 job should create one replacement job: created=%d err=%v", n, err)
	}
	finishPhase2(readQueuedJobs())
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 1 {
		t.Fatalf("copied=%d err=%v, want 1", copied, err)
	}
	rows, err := env.main.DB.Query(ctx, `SELECT id,roblox_account_id FROM phase3.jobs WHERE state='queued'`)
	if err != nil {
		t.Fatal(err)
	}
	var activeJobs []workJob
	for rows.Next() {
		var job workJob
		if err := rows.Scan(&job.jobID, &job.googleID); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		activeJobs = append(activeJobs, job)
	}
	rows.Close()
	if len(activeJobs) != 2 {
		t.Fatalf("expected 2 active Phase 3 jobs, got %d", len(activeJobs))
	}
	for i, job := range activeJobs {
		if _, err := env.main.DB.Exec(ctx, `UPDATE roblox_accounts SET state='harvested',deleted_at=NULL,username=$2,password='pw',cookie=$3,updated_at=now() WHERE id=$1`, job.googleID, fmt.Sprintf("harvested_%d", i), fmt.Sprintf("harvested_cookie_%d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := env.main.DB.Exec(ctx, `UPDATE phase3.jobs SET state='succeeded',finished_at=now() WHERE id=$1`, job.jobID); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("completed target should not buy more: bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("completed target should not create more jobs: created=%d err=%v", n, err)
	}
	var available, persistent, harvested int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM google_accounts WHERE state='available' AND deleted_at IS NULL`).Scan(&available); err != nil {
		t.Fatal(err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL`).Scan(&persistent); err != nil {
		t.Fatal(err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM roblox_accounts WHERE state='harvested' AND deleted_at IS NULL`).Scan(&harvested); err != nil {
		t.Fatal(err)
	}
	if available != 0 || persistent != 0 || harvested != 2 {
		t.Fatalf("completed target left stock: available_google=%d persistent=%d harvested=%d", available, persistent, harvested)
	}
}

func TestMasterboardCostOptimizedPhase2Buffer(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettingsMode(t, env, 0, 0, 20, true)
	if _, err := env.main.DB.Exec(ctx, `UPDATE phase3.runners SET state='maintenance' WHERE name='capacity-runner'`); err != nil {
		t.Fatal(err)
	}
	insertProxy(t, env)
	client, fake := newFakeMailedu(t, 100000, []string{
		"p1@example.com|pw1|https://mail.google.com",
		"p2@example.com|pw2|https://mail.google.com",
		"p3@example.com|pw3|https://mail.google.com",
		"p4@example.com|pw4|https://mail.google.com",
	})
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("maintenance runner must not buy: bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("maintenance runner must not create jobs: created=%d err=%v", n, err)
	}
	if _, err := env.main.DB.Exec(ctx, `UPDATE phase3.runners SET state='ready',slot_limit=2 WHERE name='capacity-runner'`); err != nil {
		t.Fatal(err)
	}
	type workJob struct {
		jobID, googleID uuid.UUID
	}
	readQueuedJobs := func() []workJob {
		t.Helper()
		rows, err := env.main.DB.Query(ctx, `SELECT id,google_account_id FROM jobs WHERE type='phase1_phase2_harvest' AND state='queued' ORDER BY created_at,id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var jobs []workJob
		for rows.Next() {
			var job workJob
			if err := rows.Scan(&job.jobID, &job.googleID); err != nil {
				t.Fatal(err)
			}
			jobs = append(jobs, job)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	finishPhase2 := func(jobs []workJob) {
		t.Helper()
		for i, job := range jobs {
			insertRoblox(t, env, fmt.Sprintf("buffer_%s_%d", job.jobID.String()[:8], i), fmt.Sprintf("buffer_cookie_%s_%d", job.jobID.String()[:8], i), "persistent", false)
			if _, err := env.main.DB.Exec(ctx, `UPDATE jobs SET state='succeeded',finished_at=now() WHERE id=$1`, job.jobID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.main.DB.Exec(ctx, `UPDATE google_accounts SET state='used' WHERE id=$1`, job.googleID); err != nil {
				t.Fatal(err)
			}
		}
	}
	setFakeEntries := func(entries ...string) {
		fake.mu.Lock()
		fake.entries = entries
		fake.mu.Unlock()
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 4 {
		t.Fatalf("first fill bought=%d err=%v, want 4 (2x capacity)", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 4 {
		t.Fatalf("first fill created=%d err=%v, want 4", n, err)
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("full Phase 2 buffer must not buy: bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("full Phase 2 buffer must not create jobs: created=%d err=%v", n, err)
	}
	finishPhase2(readQueuedJobs())
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 4 {
		t.Fatalf("copy into Phase 3 queue copied=%d err=%v, want 4", copied, err)
	}
	setFakeEntries(
		"p5@example.com|pw5|https://mail.google.com",
		"p6@example.com|pw6|https://mail.google.com",
		"p7@example.com|pw7|https://mail.google.com",
		"p8@example.com|pw8|https://mail.google.com",
	)
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 4 {
		t.Fatalf("second fill bought=%d err=%v, want 4", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 4 {
		t.Fatalf("second fill created=%d err=%v, want 4", n, err)
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("second full Phase 2 buffer bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("second full Phase 2 buffer created=%d err=%v", n, err)
	}
	finishPhase2(readQueuedJobs())
	if copied, err := env.store.EnsureHarvestedTarget(ctx); err != nil || copied != 2 {
		t.Fatalf("Phase 3 queue cap should limit copy to 2, got copied=%d err=%v", copied, err)
	}
	setFakeEntries(
		"p9@example.com|pw9|https://mail.google.com",
		"p10@example.com|pw10|https://mail.google.com",
	)
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 2 {
		t.Fatalf("third fill bought=%d err=%v, want 2", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 2 {
		t.Fatalf("third fill created=%d err=%v, want 2", n, err)
	}
	if n, err := env.main.AutoBuyGoogle(ctx, client); err != nil || n != 0 {
		t.Fatalf("5x pipeline full must not buy: bought=%d err=%v", n, err)
	}
	if n, err := env.main.AutoRegisterPersistent(ctx); err != nil || n != 0 {
		t.Fatalf("5x pipeline full must not create jobs: created=%d err=%v", n, err)
	}
	_, buyCalls, amounts, _ := fake.snapshot()
	if buyCalls != 3 || len(amounts) != 3 || amounts[0] != 4 || amounts[1] != 4 || amounts[2] != 2 {
		t.Fatalf("unexpected purchases: buy=%d amounts=%v", buyCalls, amounts)
	}
	var active3, persistent, active2 int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE state='queued'`).Scan(&active3); err != nil {
		t.Fatal(err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL`).Scan(&persistent); err != nil {
		t.Fatal(err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE state='queued' AND type='phase1_phase2_harvest'`).Scan(&active2); err != nil {
		t.Fatal(err)
	}
	if active3 != 6 || persistent != 2 || active2 != 2 {
		t.Fatalf("unexpected 5x pipeline: phase3=%d phase2_persistent=%d phase2_jobs=%d", active3, persistent, active2)
	}
}

func TestMasterboardAutomationDrainsPhase2BeforeBuying(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettingsMode(t, env, 0, 0, 20, true)
	if _, err := env.main.DB.Exec(ctx, `UPDATE phase3.runners SET state='ready',slot_limit=2 WHERE name='capacity-runner'`); err != nil {
		t.Fatal(err)
	}
	insertProxy(t, env)
	for i := 0; i < 4; i++ {
		insertRoblox(t, env, fmt.Sprintf("ready-%d", i), fmt.Sprintf("ready-cookie-%d", i), "persistent", false)
	}
	client, fake := newFakeMailedu(t, 100000, []string{
		"next1@example.com|pw1|https://mail.google.com",
		"next2@example.com|pw2|https://mail.google.com",
		"next3@example.com|pw3|https://mail.google.com",
		"next4@example.com|pw4|https://mail.google.com",
	})
	engine := masterboardautomation.New(env.main, env.store)
	engine.Mailedu = client
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, buyCalls, amounts, _ := fake.snapshot()
	if buyCalls != 1 || len(amounts) != 1 || amounts[0] != 4 {
		t.Fatalf("automation must refill buffer freed earlier in the same pass: buy=%d amounts=%v", buyCalls, amounts)
	}
	var phase3Jobs, phase2Jobs int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE state='queued'`).Scan(&phase3Jobs); err != nil {
		t.Fatal(err)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE type='phase1_phase2_harvest' AND state='queued'`).Scan(&phase2Jobs); err != nil {
		t.Fatal(err)
	}
	if phase3Jobs != 4 || phase2Jobs != 4 {
		t.Fatalf("unexpected pipeline after one pass: phase3=%d phase2=%d", phase3Jobs, phase2Jobs)
	}
}

func TestMasterboardPauseWaitsForInFlightAutomation(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 0, 1, 0)
	insertGoogleAvailable(t, env, "pending@example.com")
	insertProxy(t, env)

	lockTx, err := env.main.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockTx.Rollback(ctx)
	if _, err := lockTx.Exec(ctx, `LOCK TABLE jobs IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	type result struct {
		n   int
		err error
	}
	regDone := make(chan result, 1)
	go func() {
		n, err := env.main.AutoRegisterPersistent(ctx)
		regDone <- result{n: n, err: err}
	}()
	waitBlocked := func(pattern string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var waiting bool
			if err := env.main.DB.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND state='active'
					AND wait_event_type='Lock' AND query ILIKE $1)`, pattern).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for query matching %q to block", pattern)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitBlocked("%phase1_phase2_harvest%")

	pauseDone := make(chan error, 1)
	go func() { pauseDone <- env.store.SetQueuePaused(ctx, true) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-pauseDone:
			t.Fatalf("pause completed while automation transaction was still in flight: %v", err)
		default:
		}
		var waiting bool
		if err := env.main.DB.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND state='active'
				AND wait_event_type='Lock' AND query ILIKE '%phase3.queue_state%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for pause to block on in-flight automation")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-regDone:
		if res.err != nil || res.n != 1 {
			t.Fatalf("auto-register result n=%d err=%v", res.n, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("auto-register did not finish")
	}
	select {
	case err := <-pauseDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pause did not finish")
	}
	if paused, err := env.store.QueuePaused(ctx); err != nil || !paused {
		t.Fatalf("queue should be paused: paused=%v err=%v", paused, err)
	}
}

func TestMasterboardAutomationEngineSingleFlight(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 3, 2, 2)
	insertGoogleAvailable(t, env, "seed@example.com")
	insertRoblox(t, env, "persistent_one", "cookie_persistent_one", "persistent", false)
	insertRoblox(t, env, "archived_one", "cookie_archived_one", "harvested", true)
	insertProxy(t, env)

	client, fake := newFakeMailedu(t, 10000, []string{
		"buy1@example.com|pw1|https://mail.google.com",
		"buy2@example.com|pw2|https://mail.google.com",
	})
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	fake.blockProfile(entered, release)

	engine := masterboardautomation.New(env.main, env.store)
	engine.Mailedu = client
	engine.Logf = func(format string, args ...any) { t.Logf(format, args...) }
	firstDone := make(chan struct{})
	go func() {
		engine.RunOnce(ctx)
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not reach Mailedu profile")
	}

	secondDone := make(chan struct{})
	go func() {
		engine.RunOnce(ctx)
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("overlapping run blocked instead of being skipped")
	}
	var mainJobs, phaseJobs int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&mainJobs); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&phaseJobs); err != nil {
		t.Fatal(err)
	}
	if mainJobs != 0 || phaseJobs != 0 {
		t.Fatalf("overlapping run created jobs while first was in flight: main=%d phase3=%d", mainJobs, phaseJobs)
	}

	close(release)
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not finish")
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&mainJobs); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&phaseJobs); err != nil {
		t.Fatal(err)
	}
	if mainJobs != 1 || phaseJobs != 1 {
		t.Fatalf("first run did not complete all rules: main=%d phase3=%d", mainJobs, phaseJobs)
	}
	profileCalls, buyCalls, amounts, _ := fake.snapshot()
	if profileCalls != 1 || buyCalls != 1 || len(amounts) != 1 || amounts[0] != 2 {
		t.Fatalf("unexpected Mailedu calls: profile=%d buy=%d amounts=%v", profileCalls, buyCalls, amounts)
	}
}

func TestMasterboardAutomationEngineIsolatesRuleErrors(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	setMasterboardSettings(t, env, 2, 2, 2)
	insertGoogleAvailable(t, env, "seed@example.com")
	insertRoblox(t, env, "persistent_one", "cookie_persistent_one", "persistent", false)
	insertRoblox(t, env, "archived_one", "cookie_archived_one", "harvested", true)
	insertProxy(t, env)

	client, fake := newFakeMailedu(t, 10000, nil)
	client.ProfileURL += "/unavailable"
	engine := masterboardautomation.New(env.main, env.store)
	engine.Mailedu = client
	engine.Logf = func(format string, args ...any) { t.Logf(format, args...) }
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var mainJobs, phaseJobs int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&mainJobs); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&phaseJobs); err != nil {
		t.Fatal(err)
	}
	if mainJobs != 1 || phaseJobs != 1 {
		t.Fatalf("Mailedu failure blocked other rules: main=%d phase3=%d", mainJobs, phaseJobs)
	}
	if _, buyCalls, _, _ := fake.snapshot(); buyCalls != 0 {
		t.Fatalf("failed Mailedu profile still bought accounts: buy=%d", buyCalls)
	}
}

func TestMasterboardAutomationEngineRespectsPauseAndZero(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	client, fake := newFakeMailedu(t, 10000, []string{
		"buy1@example.com|pw1|https://mail.google.com",
		"buy2@example.com|pw2|https://mail.google.com",
	})
	setMasterboardSettings(t, env, 2, 2, 2)
	insertGoogleAvailable(t, env, "seed@example.com")
	insertRoblox(t, env, "persistent_one", "cookie_persistent_one", "persistent", false)
	insertProxy(t, env)
	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/queue/pause", nil); code != http.StatusOK {
		t.Fatalf("pause queue status=%d body=%s", code, body)
	}

	engine := masterboardautomation.New(env.main, env.store)
	engine.Mailedu = client
	engine.Logf = func(format string, args ...any) { t.Logf(format, args...) }
	engine.RunOnce(ctx)
	profileCalls, buyCalls, _, _ := fake.snapshot()
	if profileCalls != 0 || buyCalls != 0 {
		t.Fatalf("paused queue called Mailedu: profile=%d buy=%d", profileCalls, buyCalls)
	}
	var mainJobs, phaseJobs int
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&mainJobs); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&phaseJobs); err != nil {
		t.Fatal(err)
	}
	if mainJobs != 0 || phaseJobs != 0 {
		t.Fatalf("paused queue created jobs: main=%d phase3=%d", mainJobs, phaseJobs)
	}
	if paused, err := env.store.QueuePaused(ctx); err != nil || !paused {
		t.Fatalf("rules changed pause state: paused=%v err=%v", paused, err)
	}

	if code, body := p3Request(t, "POST", env.phaseURL+"/api/v3/queue/resume", nil); code != http.StatusOK {
		t.Fatalf("resume queue status=%d body=%s", code, body)
	}
	setMasterboardSettings(t, env, 0, 0, 0)
	engine.RunOnce(ctx)
	profileCalls, buyCalls, _, _ = fake.snapshot()
	if profileCalls != 0 || buyCalls != 0 {
		t.Fatalf("zero thresholds called Mailedu: profile=%d buy=%d", profileCalls, buyCalls)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&mainJobs); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&phaseJobs); err != nil {
		t.Fatal(err)
	}
	if mainJobs != 0 || phaseJobs != 0 {
		t.Fatalf("zero thresholds created jobs: main=%d phase3=%d", mainJobs, phaseJobs)
	}

	setMasterboardSettings(t, env, 2, 2, 2)
	if _, err := env.store.DB.Exec(ctx, `DELETE FROM phase3.queue_state`); err != nil {
		t.Fatal(err)
	}
	engine.RunOnce(ctx)
	profileCalls, buyCalls, _, _ = fake.snapshot()
	if profileCalls != 0 || buyCalls != 0 {
		t.Fatalf("missing queue_state row called Mailedu: profile=%d buy=%d", profileCalls, buyCalls)
	}
	if err := env.main.DB.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&mainJobs); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs`).Scan(&phaseJobs); err != nil {
		t.Fatal(err)
	}
	if mainJobs != 0 || phaseJobs != 0 {
		t.Fatalf("missing queue_state row created jobs: main=%d phase3=%d", mainJobs, phaseJobs)
	}
	var queueRows int
	if err := env.store.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.queue_state`).Scan(&queueRows); err != nil {
		t.Fatal(err)
	}
	if queueRows != 0 {
		t.Fatalf("rules recreated queue_state: rows=%d", queueRows)
	}
	if paused, err := env.store.QueuePaused(ctx); err != nil || !paused {
		t.Fatalf("missing queue_state row must fail closed: paused=%v err=%v", paused, err)
	}
}

func dialPhase3Hello(t *testing.T, base, path string, id uuid.UUID, payload map[string]any) (*websocket.Conn, map[string]any) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(base, "http") + path + "?runner_id=" + id.String()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.hello", MessageID: uuid.NewString(), Payload: p3JSON(payload)})
	welcome := readEnvelope(t, conn)
	if welcome.Type != "runner.welcome" {
		t.Fatalf("expected runner.welcome, got %#v", welcome)
	}
	var body map[string]any
	if err := json.Unmarshal(welcome.Payload, &body); err != nil {
		t.Fatal(err)
	}
	return conn, body
}

func waitPhase3RunnerDisconnected(t *testing.T, env p3Env, id uuid.UUID) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var connected bool
		err := env.store.DB.QueryRow(context.Background(), `SELECT connected FROM phase3.runners WHERE id=$1`, id).Scan(&connected)
		if err == nil && !connected {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("runner %s did not disconnect (err=%v connected=%v)", id, err, connected)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPhase3RunnerNameAuthority(t *testing.T) {
	env := newPhase3(t)
	id := uuid.New()
	helloName := func(name string, changed bool) map[string]any {
		return map[string]any{
			"name":         name,
			"os":           "windows",
			"app_version":  "dev",
			"slot_limit":   2,
			"capabilities": []string{},
			"name_changed": changed,
		}
	}

	conn, welcome := dialPhase3Hello(t, env.phaseURL, "/api/v3/ws", id, helloName("Local Box", false))
	if welcome["name"] != "Local Box" {
		t.Fatalf("initial welcome name = %v", welcome["name"])
	}
	conn.Close()
	waitPhase3RunnerDisconnected(t, env, id)

	code, body := p3Request(t, "PUT", env.phaseURL+"/api/v3/runners/"+id.String(), map[string]any{"name": "Board Rename", "state": "maintenance", "workers": 3})
	if code != http.StatusOK {
		t.Fatalf("update runner status=%d body=%s", code, body)
	}
	var updated map[string]any
	if err := json.Unmarshal([]byte(body), &updated); err != nil {
		t.Fatal(err)
	}
	if updated["name"] != "Board Rename" || updated["state"] != "maintenance" || updated["workers"].(float64) != 3 {
		t.Fatalf("unexpected updated runner: %#v", updated)
	}

	conn, welcome = dialPhase3Hello(t, env.phaseURL, "/api/v3/ws", id, helloName("Local Box", false))
	if welcome["name"] != "Board Rename" {
		t.Fatalf("reconnect overwrote saved name: %v", welcome["name"])
	}
	conn.Close()
	waitPhase3RunnerDisconnected(t, env, id)
	var stored string
	if err := env.store.DB.QueryRow(context.Background(), `SELECT name FROM phase3.runners WHERE id=$1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "Board Rename" {
		t.Fatalf("saved name changed on reconnect: %q", stored)
	}

	conn, welcome = dialPhase3Hello(t, env.phaseURL, "/api/v3/ws", id, helloName("Renamed Locally", true))
	if welcome["name"] != "Renamed Locally" {
		t.Fatalf("explicit local rename was not adopted: %v", welcome["name"])
	}
	conn.Close()
	waitPhase3RunnerDisconnected(t, env, id)

	_, welcome = dialPhase3Hello(t, env.phaseURL, "/api/v3/ws", id, helloName("Stale Local", false))
	if welcome["name"] != "Renamed Locally" {
		t.Fatalf("saved explicit rename was overwritten: %v", welcome["name"])
	}
}

func TestPhase3RunnerConfigAtomicUpdate(t *testing.T) {
	env := newPhase3(t)
	conn, id := p3Dial(t, env.phaseURL, "/api/v3/ws", "Initial", 2)
	defer conn.Close()

	proxies := "http://127.0.0.1:8080\nhttp://127.0.0.1:8081"
	code, body := p3Request(t, "PUT", env.phaseURL+"/api/v3/runners/"+id.String(), map[string]any{
		"name":    "Edited",
		"state":   "maintenance",
		"workers": 4,
		"proxies": proxies,
	})
	if code != http.StatusOK {
		t.Fatalf("update runner status=%d body=%s", code, body)
	}
	var runner map[string]any
	if err := json.Unmarshal([]byte(body), &runner); err != nil {
		t.Fatal(err)
	}
	if runner["name"] != "Edited" || runner["state"] != "maintenance" || runner["workers"].(float64) != 4 || runner["slot_limit"].(float64) != 4 || runner["proxy_count"].(float64) != 2 {
		t.Fatalf("unexpected updated runner: %#v", runner)
	}

	code, body = p3Request(t, "PUT", env.phaseURL+"/api/v3/runners/"+id.String(), map[string]any{
		"name":    "Broken Edit",
		"state":   "ready",
		"workers": 1,
		"proxies": "http://127.0.0.1:8080\nnot-a-proxy",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("invalid proxy update should fail with 400, got status=%d body=%s", code, body)
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/runners", nil)
	if code != http.StatusOK {
		t.Fatalf("list runners status=%d body=%s", code, body)
	}
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal(err)
	}
	var found map[string]any
	for _, item := range listed.Items {
		if item["id"] == id.String() {
			found = item
			break
		}
	}
	if found == nil {
		t.Fatal("updated runner not listed")
	}
	if found["name"] != "Edited" || found["state"] != "maintenance" || found["workers"].(float64) != 4 || found["slot_limit"].(float64) != 4 || found["proxy_count"].(float64) != 2 {
		t.Fatalf("failed update partially changed runner: %#v", found)
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/runners/"+id.String()+"/proxies", nil)
	if code != http.StatusOK {
		t.Fatalf("get proxies status=%d body=%s", code, body)
	}
	var proxyText struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(body), &proxyText); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(proxyText.Text) != proxies {
		t.Fatalf("failed update changed proxies: %q", proxyText.Text)
	}
}
