package store

import (
	"context"
	"errors"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"camoucat.local/server/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func database(t *testing.T) *Store {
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
	schema := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	st, err := OpenDSN(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func googleAccount(t *testing.T, st *Store, email string) domain.GoogleAccount {
	t.Helper()
	account, err := st.CreateGoogle(context.Background(), domain.GoogleAccount{Email: email, Password: "pw", LoginURL: "https://example.test/login"})
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func proxy(t *testing.T, st *Store, host string) domain.Proxy {
	t.Helper()
	item, err := st.CreateProxy(context.Background(), domain.Proxy{Scheme: "http", Host: host, Port: 8080, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func phase1Ready(t *testing.T, st *Store, runnerID uuid.UUID, email string) (domain.GoogleAccount, domain.Job) {
	t.Helper()
	account := googleAccount(t, st, email)
	proxy(t, st, uuid.NewString()+".test")
	job, err := st.CreateJob(context.Background(), domain.Job{Type: "phase1", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := st.Lease(context.Background(), runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.StartAttempt(context.Background(), runnerID, assignment.AttemptID); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(context.Background(), runnerID, assignment.AttemptID, map[string]any{"outcome": "succeeded", "workspace_ref": "workspaces/google"}); err != nil {
		t.Fatal(err)
	}
	return account, job
}

func runnerSlots(t *testing.T, st *Store, id uuid.UUID) int {
	t.Helper()
	var slots int
	if err := st.DB.QueryRow(context.Background(), `SELECT active_slots FROM runners WHERE id=$1`, id).Scan(&slots); err != nil {
		t.Fatal(err)
	}
	return slots
}

func TestOpenMarksStoredRunnersDisconnected(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	id := uuid.New()
	if err := st.RunnerHello(ctx, id, "stale", "windows", "0.1.0", 1, []string{"headless"}); err != nil {
		t.Fatal(err)
	}
	account := googleAccount(t, st, "startup-pin@example.test")
	proxy(t, st, "startup-pin.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", RequestedRunnerID: &id, GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := st.DB.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	st.Close()
	reopened, err := OpenDSN(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	var connected bool
	if err := reopened.DB.QueryRow(ctx, `SELECT connected FROM runners WHERE id=$1`, id).Scan(&connected); err != nil {
		t.Fatal(err)
	}
	if connected {
		t.Fatal("a runner stored as connected before restart stayed connected")
	}
	var requested *uuid.UUID
	if err := reopened.DB.QueryRow(ctx, `SELECT requested_runner_id FROM jobs WHERE id=$1`, job.ID).Scan(&requested); err != nil {
		t.Fatal(err)
	}
	if requested != nil {
		t.Fatal("a queued job stayed pinned to a runner disconnected by restart")
	}
}

func TestStaleInventoryEdit(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	g := googleAccount(t, st, "edit@example.test")
	if _, err := st.DB.Exec(ctx, `UPDATE google_accounts SET state='disabled',updated_at=now() WHERE id=$1`, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateGoogle(ctx, g); !errors.Is(err, ErrConflict) {
		t.Errorf("stale state overwrite: %v", err)
	}
	p := proxy(t, st, "edit.test")
	if err := st.ArchiveProxy(ctx, p.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveProxy(ctx, p.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateProxy(ctx, p); !errors.Is(err, ErrConflict) {
		t.Errorf("pre-archive edit: %v", err)
	}
	a, err := st.CreateRoblox(ctx, domain.RobloxAccount{State: "persistent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateRoblox(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateRoblox(ctx, a); !errors.Is(err, ErrConflict) {
		t.Errorf("reused version: %v", err)
	}
}

func TestInventoryArchiveRestore(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	google := googleAccount(t, st, "person@example.test")
	proxy := proxy(t, st, "proxy.test")
	roblox, err := st.CreateRoblox(ctx, domain.RobloxAccount{Cookie: "persistent-cookie", State: "persistent"})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.ArchiveGoogle(ctx, google.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveProxy(ctx, proxy.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveRoblox(ctx, roblox.ID, false); err != nil {
		t.Fatal(err)
	}
	archivedGoogle, err := st.GetGoogle(ctx, google.ID)
	if err != nil || archivedGoogle.DeletedAt == nil {
		t.Fatalf("Google account was not archived: %#v %v", archivedGoogle, err)
	}
	archivedProxy, err := st.GetProxy(ctx, proxy.ID)
	if err != nil || archivedProxy.DeletedAt == nil {
		t.Fatalf("proxy was not archived: %#v %v", archivedProxy, err)
	}
	archivedRoblox, err := st.GetRoblox(ctx, roblox.ID)
	if err != nil || archivedRoblox.DeletedAt == nil {
		t.Fatalf("Roblox account was not archived: %#v %v", archivedRoblox, err)
	}
	if items, err := st.ListGoogle(ctx, false, 10, 0); err != nil || len(items) != 0 {
		t.Fatalf("archived Google account appeared in default list: %#v %v", items, err)
	}
	if items, err := st.ListProxies(ctx, true, 10, 0); err != nil || len(items) != 1 {
		t.Fatalf("archived proxy missing from inclusive list: %#v %v", items, err)
	}
	var count int
	if err := st.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM google_accounts)+(SELECT count(*) FROM proxies)+(SELECT count(*) FROM roblox_accounts)`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("archive physically removed records: count=%d err=%v", count, err)
	}
	if err := st.ArchiveGoogle(ctx, google.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveProxy(ctx, proxy.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveRoblox(ctx, roblox.ID, true); err != nil {
		t.Fatal(err)
	}
	restored, err := st.GetRoblox(ctx, roblox.ID)
	if err != nil || restored.DeletedAt != nil {
		t.Fatalf("Roblox account was not restored: %#v %v", restored, err)
	}
}

func TestProxyRoundRobinAndDuplicateJobGuard(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	var expected []uuid.UUID
	for _, host := range []string{"one.test", "two.test", "three.test"} {
		expected = append(expected, proxy(t, st, host).ID)
	}
	sort.Slice(expected, func(i, j int) bool { return expected[i].String() < expected[j].String() })
	for i := 0; i < 7; i++ {
		account := googleAccount(t, st, uuid.NewString()+"@example.test")
		job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", GoogleAccountID: &account.ID})
		if err != nil {
			t.Fatal(err)
		}
		if job.ProxyID == nil || *job.ProxyID != expected[i%len(expected)] {
			t.Fatalf("job %d used proxy %v, expected %s", i, job.ProxyID, expected[i%len(expected)])
		}
		if _, err := st.CreateJob(ctx, domain.Job{Type: "phase1", GoogleAccountID: &account.ID}); !errors.Is(err, ErrConflict) {
			t.Fatalf("duplicate active job was not rejected: %v", err)
		}
	}
}

func TestCaptchaErrorKeepsRunnerName(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "MAY 6", "linux", "dev", 1, []string{"headless"}); err != nil {
		t.Fatal(err)
	}
	account := googleAccount(t, st, "captcha@example.test")
	proxy(t, st, "proxy.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.StartAttempt(ctx, runnerID, assignment.AttemptID); err != nil {
		t.Fatal(err)
	}
	message := "[Rb10] CAPTCHA detected at signup: Press-and-hold button shown (proxy IP dirty)"
	if err := st.AddEvent(ctx, runnerID, assignment.AttemptID, "error", "signup", message, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment.AttemptID, map[string]any{"outcome": "failed", "error_code": "captcha", "error_message": message}); err != nil {
		t.Fatal(err)
	}
	job, err = st.GetJob(ctx, job.ID)
	if err != nil || job.ErrorMessage != "MAY 6 "+message {
		t.Fatalf("captcha error without runner name: %#v %v", job, err)
	}
	events, err := st.JobEvents(ctx, job.ID)
	if err != nil || len(events) != 1 || events[0].Message != "MAY 6 "+message {
		t.Fatalf("captcha event without runner name: %#v %v", events, err)
	}
}

func TestJobLifecycleAndIdempotentResults(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "linux-runner", "linux", "dev", 2, []string{"headless"}); err != nil {
		t.Fatal(err)
	}

	account := googleAccount(t, st, "person@example.test")
	proxy := proxy(t, st, "proxy.test")
	phase1, err := st.CreateJob(ctx, domain.Job{Type: "phase1", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if assignment.Job.ID != phase1.ID || assignment.Job.ProxyID == nil || *assignment.Job.ProxyID != proxy.ID {
		t.Fatalf("unexpected Phase 1 assignment: %#v", assignment)
	}
	if len(assignment.Payload) != 2 || assignment.Payload["google_account"] == nil || assignment.Payload["proxy"] == nil {
		t.Fatalf("Phase 1 payload is not job scoped: %#v", assignment.Payload)
	}
	assignedProxy := assignment.Payload["proxy"].(domain.Proxy)
	if assignedProxy.ID != *assignment.Job.ProxyID {
		t.Fatalf("payload proxy does not match job proxy: %#v", assignedProxy)
	}
	if err := st.Heartbeat(ctx, runnerID, assignment.AttemptID, 12.5, 25); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Lease(ctx, runnerID); !errors.Is(err, ErrNoJob) {
		t.Fatalf("empty queue lease returned %v", err)
	}
	if slots := runnerSlots(t, st, runnerID); slots != 1 {
		t.Fatalf("failed lease changed active slots: %d", slots)
	}
	if err := st.StartAttempt(ctx, runnerID, assignment.AttemptID); err != nil {
		t.Fatal(err)
	}
	if err := st.AddEvent(ctx, runnerID, assignment.AttemptID, "info", "phase1", "prepared", nil); err != nil {
		t.Fatal(err)
	}
	if events, err := st.JobEvents(ctx, phase1.ID); err != nil || len(events) != 1 {
		t.Fatalf("job event was not retained: %#v %v", events, err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment.AttemptID, map[string]any{"outcome": "succeeded", "workspace_ref": "workspaces/google"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment.AttemptID, map[string]any{"outcome": "succeeded", "workspace_ref": "workspaces/google"}); err != nil {
		t.Fatalf("duplicate Phase 1 result failed: %v", err)
	}
	if slots := runnerSlots(t, st, runnerID); slots != 0 {
		t.Fatalf("duplicate completion released slots more than once: %d", slots)
	}
	ready, err := st.GetGoogle(ctx, account.ID)
	if err != nil || ready.State != "phase1_ready" {
		t.Fatalf("Phase 1 did not persist readiness: %#v %v", ready, err)
	}

	phase2, err := st.CreateJob(ctx, domain.Job{Type: "phase2", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	if phase2.RequestedRunnerID == nil || *phase2.RequestedRunnerID != runnerID || phase2.ProxyID == nil || *phase2.ProxyID != proxy.ID {
		t.Fatalf("Phase 2 did not retain its runner and proxy: %#v", phase2)
	}
	assignment2, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if assignment2.Payload["workspace_ref"] != "workspaces/google" || assignment2.Payload["google_account"] != nil || assignment2.Payload["roblox_account"] != nil {
		t.Fatalf("Phase 2 payload leaked unrelated inventory: %#v", assignment2.Payload)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment2.AttemptID, map[string]any{"outcome": "succeeded", "roblox_cookie": "persistent-cookie"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment2.AttemptID, map[string]any{"outcome": "succeeded", "roblox_cookie": "persistent-cookie"}); err != nil {
		t.Fatalf("duplicate Phase 2 result failed: %v", err)
	}
	robloxRows, err := st.ListRoblox(ctx, "persistent", false, 10, 0)
	if err != nil || len(robloxRows) != 1 || robloxRows[0].Cookie != "persistent-cookie" {
		t.Fatalf("persistent account was not stored exactly once: %#v %v", robloxRows, err)
	}
	roblox := robloxRows[0]

	phase3, err := st.CreateJob(ctx, domain.Job{Type: "phase3_harvest", RobloxAccountID: &roblox.ID})
	if err != nil {
		t.Fatal(err)
	}
	assignment3, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	harvestInput := assignment3.Payload["roblox_account"].(domain.RobloxAccount)
	if harvestInput.ID != roblox.ID || harvestInput.Cookie != "persistent-cookie" || harvestInput.State != "persistent" {
		t.Fatalf("Phase 3 did not receive the persistent account: %#v", harvestInput)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment3.AttemptID, map[string]any{"outcome": "succeeded", "username": "harvested-name", "password": "harvested-password", "roblox_cookie": "harvested-cookie"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment3.AttemptID, map[string]any{"outcome": "succeeded", "username": "harvested-name", "password": "harvested-password", "roblox_cookie": "harvested-cookie"}); err != nil {
		t.Fatalf("duplicate Phase 3 result failed: %v", err)
	}
	harvested, err := st.GetRoblox(ctx, roblox.ID)
	if err != nil || harvested.State != "harvested" || harvested.Phase3JobID == nil || *harvested.Phase3JobID != phase3.ID || harvested.HarvestText == nil || *harvested.HarvestText != "harvested-name:harvested-password:harvested-cookie" {
		t.Fatalf("harvest transition was not persisted: %#v %v", harvested, err)
	}
	harvested.State = "persistent"
	if _, err := st.UpdateRoblox(ctx, harvested); err != nil {
		t.Fatal(err)
	}
	stillHarvested, err := st.GetRoblox(ctx, roblox.ID)
	if err != nil || stillHarvested.State != "harvested" {
		t.Fatalf("harvested account was downgraded: %#v %v", stillHarvested, err)
	}
	allRoblox, err := st.ListRoblox(ctx, "", true, 10, 0)
	if err != nil || len(allRoblox) != 1 {
		t.Fatalf("idempotent results duplicated Roblox accounts: %#v %v", allRoblox, err)
	}
}

func TestCombinedHarvestRecordsBothJobReferences(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "linux", "linux", "dev", 1, []string{"virtual_display"}); err != nil {
		t.Fatal(err)
	}
	account, _ := phase1Ready(t, st, runnerID, "combined@example.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase2_phase3_harvest", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assignment.AttemptID, map[string]any{"outcome": "succeeded", "username": "combined-name", "password": "combined-password", "roblox_cookie": "combined-cookie"}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListRoblox(ctx, "harvested", false, 10, 0)
	if err != nil || len(rows) != 1 || rows[0].Phase2JobID == nil || *rows[0].Phase2JobID != job.ID || rows[0].Phase3JobID == nil || *rows[0].Phase3JobID != job.ID {
		t.Fatalf("combined harvest lost job references: %#v %v", rows, err)
	}
}

func TestLeaseExpiryRequeuesAndStaleResultIsIgnored(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "linux", "linux", "dev", 1, nil); err != nil {
		t.Fatal(err)
	}
	account := googleAccount(t, st, "retry@example.test")
	proxy := proxy(t, st, "retry-proxy.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `UPDATE jobs SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReapExpired(ctx); err != nil {
		t.Fatal(err)
	}
	requeued, err := st.GetJob(ctx, job.ID)
	if err != nil || requeued.State != "queued" || requeued.ActiveAttemptID != nil || requeued.SessionID != nil {
		t.Fatalf("expired job was not reset: %#v %v", requeued, err)
	}
	if slots := runnerSlots(t, st, runnerID); slots != 0 {
		t.Fatalf("expired lease retained its slot: %d", slots)
	}
	available, err := st.GetGoogle(ctx, account.ID)
	if err != nil || available.State != "available" || available.CurrentSessionID != nil {
		t.Fatalf("expired Phase 1 retained its account reservation: %#v %v", available, err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, first.AttemptID, map[string]any{"outcome": "succeeded", "workspace_ref": "stale"}); err != nil {
		t.Fatalf("stale result was not idempotently ignored: %v", err)
	}
	stillQueued, err := st.GetJob(ctx, job.ID)
	if err != nil || stillQueued.State != "queued" {
		t.Fatalf("stale result changed newer job state: %#v %v", stillQueued, err)
	}
	second, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if second.AttemptID == first.AttemptID || second.Job.AttemptNumber != 2 || second.Job.ProxyID == nil || *second.Job.ProxyID != proxy.ID {
		t.Fatalf("retry did not receive a fenced attempt with its original proxy: first=%#v second=%#v", first, second)
	}
	target, err := st.CancelJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if target.RunnerID == nil || *target.RunnerID != runnerID || target.AttemptID == nil || *target.AttemptID != second.AttemptID {
		t.Fatalf("cancel did not identify the active attempt: %#v", target)
	}
	canceled, err := st.GetJob(ctx, job.ID)
	if err != nil || canceled.State != "canceled" || canceled.ActiveAttemptID != nil || runnerSlots(t, st, runnerID) != 0 {
		t.Fatalf("canceled job was not finalized immediately: %#v %v", canceled, err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, second.AttemptID, map[string]any{"outcome": "canceled"}); err != nil {
		t.Fatal(err)
	}
	stillCanceled, err := st.GetJob(ctx, job.ID)
	if err != nil || stillCanceled.State != "canceled" || runnerSlots(t, st, runnerID) != 0 {
		t.Fatalf("late cancel result changed the finalized job: %#v %v", stillCanceled, err)
	}
}

func TestReaperFinalizesCancelRequestedBeforeLeaseExpiry(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "linux", "linux", "dev", 1, nil); err != nil {
		t.Fatal(err)
	}
	account := googleAccount(t, st, "cancel@example.test")
	proxy(t, st, "cancel-proxy.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Lease(ctx, runnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(ctx, `UPDATE jobs SET cancel_requested=true WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReapExpired(ctx); err != nil {
		t.Fatal(err)
	}
	canceled, err := st.GetJob(ctx, job.ID)
	if err != nil || canceled.State != "canceled" || canceled.ActiveAttemptID != nil {
		t.Fatalf("cancel-requested job was not finalized by the reaper: %#v %v", canceled, err)
	}
	if slots := runnerSlots(t, st, runnerID); slots != 0 {
		t.Fatalf("canceled job retained its slot: %d", slots)
	}
	available, err := st.GetGoogle(ctx, account.ID)
	if err != nil || available.State != "available" || available.CurrentSessionID != nil {
		t.Fatalf("canceled Phase 1 retained its account reservation: %#v %v", available, err)
	}
}

func TestBatchJobsPickAccountsAndProxies(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	proxy(t, st, "batch-proxy.test")
	var expected []uuid.UUID
	for _, email := range []string{"one@example.test", "two@example.test", "three@example.test"} {
		account := googleAccount(t, st, email)
		expected = append(expected, account.ID)
	}

	jobs, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("expected 2 jobs, got %d", len(jobs))
	}
	seen := map[uuid.UUID]bool{}
	for _, job := range jobs {
		if job.GoogleAccountID == nil || job.RobloxAccountID != nil || job.ProxyID == nil {
			t.Fatalf("batch job is missing its account or proxy: %#v", job)
		}
		if seen[*job.GoogleAccountID] {
			t.Fatalf("batch reused a Google account: %#v", jobs)
		}
		seen[*job.GoogleAccountID] = true
	}
	for _, id := range expected[:2] {
		if !seen[id] {
			t.Fatalf("batch did not take the oldest two accounts first: %#v", jobs)
		}
	}
	if seen[expected[2]] {
		t.Fatalf("batch skipped an older account: %#v", jobs)
	}

	jobs, err = st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].GoogleAccountID == nil || *jobs[0].GoogleAccountID != expected[2] {
		t.Fatalf("expected 1 remaining job, got %#v", jobs)
	}
}

func TestLoopCyclesReuseAccountsAndStopReleasesThem(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "runner", "windows", "dev", 10, []string{"headless"}); err != nil {
		t.Fatal(err)
	}
	proxy(t, st, "loop-proxy.test")
	expected := map[uuid.UUID]bool{}
	for _, email := range []string{"loop-one@example.test", "loop-two@example.test"} {
		expected[googleAccount(t, st, email).ID] = true
	}

	loop, err := st.CreateLoop(ctx, domain.Loop{JobCount: 2, IntervalMinutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	if loop.NextRunAt.Sub(loop.CreatedAt) > time.Second {
		t.Fatalf("a new loop should schedule its first cycle immediately: created %s next %s", loop.CreatedAt, loop.NextRunAt)
	}
	for id := range expected {
		account, err := st.GetGoogle(ctx, id)
		if err != nil || account.State != "looping" {
			t.Fatalf("loop account was not bound: %#v %v", account, err)
		}
	}
	normal, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 2)
	if err != nil || len(normal) != 0 {
		t.Fatalf("a normal batch took looping accounts: %#v %v", normal, err)
	}

	if err := st.RunDueLoops(ctx, loop.NextRunAt); err != nil {
		t.Fatal(err)
	}
	cycleJobs := func() []domain.Job {
		t.Helper()
		jobs, err := st.ListJobs(ctx, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []domain.Job
		for _, job := range jobs {
			if job.Type == "phase1_phase2" {
				out = append(out, job)
			}
		}
		return out
	}
	if jobs := cycleJobs(); len(jobs) != 2 {
		t.Fatalf("expected two loop jobs after the first cycle, got %d", len(jobs))
	}
	for i := 0; i < 2; i++ {
		assign, err := st.Lease(ctx, runnerID)
		if err != nil {
			t.Fatal(err)
		}
		if assign.Job.Type != "phase1_phase2" {
			t.Fatalf("unexpected loop job type: %#v", assign.Job)
		}
		if err := st.StartAttempt(ctx, runnerID, assign.AttemptID); err != nil {
			t.Fatal(err)
		}
		if err := st.CompleteAttempt(ctx, runnerID, assign.AttemptID, map[string]any{"outcome": "succeeded"}); err != nil {
			t.Fatal(err)
		}
		account, err := st.GetGoogle(ctx, *assign.Job.GoogleAccountID)
		if err != nil || account.State != "looping" {
			t.Fatalf("loop completion changed the account state: %#v %v", account, err)
		}
	}

	if _, err := st.DB.Exec(ctx, `UPDATE loops SET next_run_at=now() WHERE id=$1`, loop.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.RunDueLoops(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	jobs := cycleJobs()
	if len(jobs) != 4 {
		t.Fatalf("expected the loop to add two jobs in the second cycle, got %d total", len(jobs))
	}
	for _, job := range jobs {
		if job.GoogleAccountID == nil || !expected[*job.GoogleAccountID] {
			t.Fatalf("loop used an account outside its fixed set: %#v", job)
		}
	}

	if err := st.StopLoop(ctx, loop.ID); err != nil {
		t.Fatal(err)
	}
	for id := range expected {
		account, err := st.GetGoogle(ctx, id)
		if err != nil || account.State != "available" {
			t.Fatalf("stopped loop did not release its account: %#v %v", account, err)
		}
	}
	if _, err := st.DB.Exec(ctx, `UPDATE loops SET next_run_at=now() - interval '1 minute' WHERE id=$1`, loop.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.RunDueLoops(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if jobs := cycleJobs(); len(jobs) != 4 {
		t.Fatalf("a stopped loop added another cycle: %d jobs", len(jobs))
	}
}

func TestCombinedJobsPersistConsistentAndHarvested(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	runnerID := uuid.New()
	if err := st.RunnerHello(ctx, runnerID, "runner", "windows", "dev", 1, []string{"headless"}); err != nil {
		t.Fatal(err)
	}
	proxy(t, st, "combined-proxy.test")
	consistent := googleAccount(t, st, "consistent@example.test")

	consistentJobs, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 1)
	if err != nil || len(consistentJobs) != 1 || consistentJobs[0].GoogleAccountID == nil || *consistentJobs[0].GoogleAccountID != consistent.ID {
		t.Fatalf("unexpected consistent job: %#v %v", consistentJobs, err)
	}

	assign, err := st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if assign.Payload["google_account"] == nil {
		t.Fatalf("combined job did not receive its Google account: %#v", assign.Payload)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assign.AttemptID, map[string]any{"outcome": "failed", "error_code": "automation_failed"}); err != nil {
		t.Fatal(err)
	}
	available, err := st.GetGoogle(ctx, consistent.ID)
	if err != nil || available.State != "available" {
		t.Fatalf("failed combined job did not leave the Google account available: %#v %v", available, err)
	}
	if _, err := st.Lease(ctx, runnerID); !errors.Is(err, ErrNoJob) {
		t.Fatalf("a failed job was leased again: %v", err)
	}

	if _, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 1); err != nil {
		t.Fatal(err)
	}
	assign, err = st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assign.AttemptID, map[string]any{"outcome": "succeeded", "username": "consistent-name", "roblox_cookie": "consistent-cookie"}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListRoblox(ctx, "persistent", false, 10, 0)
	if err != nil || len(rows) != 1 || rows[0].Username == nil || *rows[0].Username != "consistent-name" || rows[0].Phase2JobID == nil || rows[0].Phase3JobID != nil {
		t.Fatalf("consistent account was not stored: %#v %v", rows, err)
	}
	used, err := st.GetGoogle(ctx, consistent.ID)
	if err != nil || used.State != "used" {
		t.Fatalf("consistent job did not mark the Google account used: %#v %v", used, err)
	}
	consistentRoblox := rows[0]

	otherRoblox, err := st.CreateRoblox(ctx, domain.RobloxAccount{Username: strPtr("other-name"), Cookie: "other-cookie", State: "persistent"})
	if err != nil {
		t.Fatal(err)
	}
	phase3Jobs, err := st.CreateJobs(ctx, domain.Job{Type: "phase3_harvest"}, 3)
	if err != nil || len(phase3Jobs) != 2 {
		t.Fatalf("unexpected phase3 batch: %#v %v", phase3Jobs, err)
	}
	assign, err = st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if assign.Job.RobloxAccountID == nil || *assign.Job.RobloxAccountID != consistentRoblox.ID {
		t.Fatalf("phase3 batch leased the wrong account first: %#v", assign.Job)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assign.AttemptID, map[string]any{"outcome": "succeeded", "username": "consistent-name", "password": "consistent-password", "roblox_cookie": "harvested-cookie"}); err != nil {
		t.Fatal(err)
	}
	upgraded, err := st.GetRoblox(ctx, consistentRoblox.ID)
	if err != nil || upgraded.State != "harvested" || upgraded.HarvestText == nil || *upgraded.HarvestText != "consistent-name:consistent-password:harvested-cookie" {
		t.Fatalf("phase3 batch did not upgrade the account: %#v %v", upgraded, err)
	}
	stillConsistent, err := st.GetRoblox(ctx, otherRoblox.ID)
	if err != nil || stillConsistent.State != "persistent" {
		t.Fatalf("phase3 batch touched the wrong account: %#v %v", stillConsistent, err)
	}

	remaining, err := st.DB.Exec(ctx, `UPDATE jobs SET state='canceled',finished_at=now() WHERE state='queued' AND type='phase3_harvest'`)
	if err != nil || remaining.RowsAffected() != 1 {
		t.Fatalf("could not drop the extra phase3 job: %v %v", remaining, err)
	}

	full := googleAccount(t, st, "full@example.test")
	fullJobs, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_phase3_harvest"}, 1)
	if err != nil || len(fullJobs) != 1 || fullJobs[0].GoogleAccountID == nil || *fullJobs[0].GoogleAccountID != full.ID {
		t.Fatalf("unexpected full job: %#v %v", fullJobs, err)
	}
	assign, err = st.Lease(ctx, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(ctx, runnerID, assign.AttemptID, map[string]any{"outcome": "succeeded", "username": "full-name", "password": "full-password", "roblox_cookie": "full-cookie"}); err != nil {
		t.Fatal(err)
	}
	harvested, err := st.ListRoblox(ctx, "harvested", false, 10, 0)
	if err != nil || len(harvested) != 2 {
		t.Fatalf("full job did not add a harvested account: %#v %v", harvested, err)
	}
	usedFull, err := st.GetGoogle(ctx, full.ID)
	if err != nil || usedFull.State != "used" {
		t.Fatalf("full job did not mark the Google account used: %#v %v", usedFull, err)
	}
}

func strPtr(value string) *string { return &value }

func TestBatchRejectsMissingProxy(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	googleAccount(t, st, "noproxy@example.test")
	if _, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 1); err == nil || !strings.Contains(err.Error(), "no_proxy_available") {
		t.Fatalf("expected missing proxy error, got %v", err)
	}
}

func TestAutomaticJobsBalanceAcrossRunners(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	firstRunner, secondRunner := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{firstRunner, secondRunner} {
		if err := st.RunnerHello(ctx, id, id.String(), "windows", "dev", 4, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		googleAccount(t, st, "balance-"+uuid.NewString()+"@example.test")
	}
	proxy(t, st, "balance-proxy.test")
	if _, err := st.CreateJobs(ctx, domain.Job{Type: "phase1_phase2_harvest"}, 4); err != nil {
		t.Fatal(err)
	}

	leased := map[uuid.UUID]int{}
	for i := 0; i < 4; i++ {
		if _, err := st.Lease(ctx, firstRunner); err == nil {
			leased[firstRunner]++
			continue
		} else if !errors.Is(err, ErrNoJob) {
			t.Fatal(err)
		}
		if _, err := st.Lease(ctx, secondRunner); err != nil {
			t.Fatal(err)
		}
		leased[secondRunner]++
	}
	if leased[firstRunner] != 2 || leased[secondRunner] != 2 {
		t.Fatalf("automatic jobs were not balanced across runners: %#v", leased)
	}
	if runnerSlots(t, st, firstRunner) != 2 || runnerSlots(t, st, secondRunner) != 2 {
		t.Fatalf("balanced runners retained different loads: %d and %d", runnerSlots(t, st, firstRunner), runnerSlots(t, st, secondRunner))
	}
}

func TestRequestedRunnerAssignment(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	firstRunner, secondRunner := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{firstRunner, secondRunner} {
		if err := st.RunnerHello(ctx, id, id.String(), "windows", "dev", 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	account := googleAccount(t, st, "manual@example.test")
	proxy(t, st, "manual-proxy.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", RequestedRunnerID: &secondRunner, GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Lease(ctx, firstRunner); !errors.Is(err, ErrNoJob) {
		t.Fatalf("manually assigned job leaked to another runner: %v", err)
	}
	assignment, err := st.Lease(ctx, secondRunner)
	if err != nil || assignment.Job.ID != job.ID {
		t.Fatalf("requested runner did not receive its job: %#v %v", assignment, err)
	}
}

func TestDisconnectReleasesQueuedRequestedRunnerPin(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	firstRunner, secondRunner := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{firstRunner, secondRunner} {
		if err := st.RunnerHello(ctx, id, id.String(), "windows", "dev", 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	account := googleAccount(t, st, "disconnect-pin@example.test")
	proxy(t, st, "disconnect-pin.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", RequestedRunnerID: &firstRunner, GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	st.RunnerDisconnected(ctx, firstRunner)
	var requested *uuid.UUID
	if err := st.DB.QueryRow(ctx, `SELECT requested_runner_id FROM jobs WHERE id=$1`, job.ID).Scan(&requested); err != nil {
		t.Fatal(err)
	}
	if requested != nil {
		t.Fatalf("queued job stayed pinned to disconnected runner %s", *requested)
	}
	assignment, err := st.Lease(ctx, secondRunner)
	if err != nil || assignment.Job.ID != job.ID {
		t.Fatalf("released job was not leased by a connected runner: %#v %v", assignment, err)
	}
}

func TestReapReleasesRequeuedDisconnectedRequestedRunnerPin(t *testing.T) {
	ctx := context.Background()
	st := database(t)
	firstRunner, secondRunner := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{firstRunner, secondRunner} {
		if err := st.RunnerHello(ctx, id, id.String(), "windows", "dev", 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	account := googleAccount(t, st, "reap-pin@example.test")
	proxy(t, st, "reap-pin.test")
	job, err := st.CreateJob(ctx, domain.Job{Type: "phase1", RequestedRunnerID: &firstRunner, GoogleAccountID: &account.ID})
	if err != nil {
		t.Fatal(err)
	}
	if assignment, err := st.Lease(ctx, firstRunner); err != nil || assignment.Job.ID != job.ID {
		t.Fatalf("requested runner did not lease its job: %#v %v", assignment, err)
	}
	st.RunnerDisconnected(ctx, firstRunner)
	if _, err := st.DB.Exec(ctx, `UPDATE jobs SET lease_expires_at=now()-interval '1 minute' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReapExpired(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var requested *uuid.UUID
	if err := st.DB.QueryRow(ctx, `SELECT state,requested_runner_id FROM jobs WHERE id=$1`, job.ID).Scan(&state, &requested); err != nil {
		t.Fatal(err)
	}
	if state != "queued" || requested != nil {
		t.Fatalf("reaper left state=%s requested_runner_id=%v", state, requested)
	}
	assignment, err := st.Lease(ctx, secondRunner)
	if err != nil || assignment.Job.ID != job.ID {
		t.Fatalf("requeued job was not leased by a connected runner: %#v %v", assignment, err)
	}
}
