package httpapi_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/runnerhub"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

func testRunnerProxiesHash(lines []string) string {
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	return hex.EncodeToString(sum[:])
}

func readEnvelopeWithin(t *testing.T, conn *websocket.Conn, wait time.Duration) runnerhub.Envelope {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		t.Fatal(err)
	}
	defer conn.SetReadDeadline(time.Time{})
	var msg runnerhub.Envelope
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("read websocket message: %v", err)
	}
	return msg
}

func dialPhase3Sync(t *testing.T, base string, id uuid.UUID, name string, slots int, capabilities []string) (*websocket.Conn, runnerhub.Envelope) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/api/v3/ws?runner_id=" + id.String()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	hello := map[string]any{"name": name, "os": "windows", "app_version": "dev", "slot_limit": slots, "capabilities": capabilities}
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: p3JSON(hello)})
	welcome := readEnvelopeWithin(t, conn, 5*time.Second)
	if welcome.Type != "runner.welcome" {
		t.Fatalf("expected runner.welcome, got %#v payload=%s", welcome, welcome.Payload)
	}
	return conn, welcome
}

func welcomePhase3Snapshot(t *testing.T, welcome runnerhub.Envelope) phase3.RunnerSnapshot {
	t.Helper()
	var payload struct {
		Name     string                `json:"name"`
		Snapshot phase3.RunnerSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(welcome.Payload, &payload); err != nil {
		t.Fatalf("decode welcome: %v (%s)", err, welcome.Payload)
	}
	if payload.Snapshot.ConfigRevision == 0 || payload.Snapshot.Config.Name == "" {
		t.Fatalf("welcome has no configuration snapshot: %s", welcome.Payload)
	}
	if payload.Name != payload.Snapshot.Config.Name {
		t.Fatalf("welcome name %q does not match snapshot name %q", payload.Name, payload.Snapshot.Config.Name)
	}
	return payload.Snapshot
}

func phase3Snapshot(t *testing.T, env p3Env, id uuid.UUID) phase3.RunnerSnapshot {
	t.Helper()
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/runners/"+id.String()+"/snapshot", nil)
	if code != http.StatusOK {
		t.Fatalf("get snapshot status %d: %s", code, body)
	}
	var snap phase3.RunnerSnapshot
	if err := json.Unmarshal([]byte(body), &snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func waitPhase3Snapshot(t *testing.T, env p3Env, id uuid.UUID, check func(phase3.RunnerSnapshot) bool) phase3.RunnerSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap := phase3Snapshot(t, env, id)
		if check(snap) {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot did not reach expected state: %#v", snap)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func ackPhase3Snapshot(t *testing.T, conn *websocket.Conn, snap phase3.RunnerSnapshot) {
	t.Helper()
	sendEnvelope(t, conn, runnerhub.Envelope{
		Protocol:  runnerhub.ProtocolVersion,
		Type:      "runner.snapshot_ack",
		MessageID: uuid.NewString(),
		Payload: p3JSON(map[string]any{
			"runner_id":       snap.RunnerID,
			"config_revision": snap.ConfigRevision,
		}),
	})
}

func expectPhase3Idle(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.ready", MessageID: uuid.NewString()})
	msg := readEnvelopeWithin(t, conn, 5*time.Second)
	if msg.Type != "runner.idle" {
		t.Fatalf("expected runner.idle, got %#v payload=%s", msg, msg.Payload)
	}
}

func sendPhase3Config(t *testing.T, env p3Env, id uuid.UUID, baseRevision int64, name, state string, workers int, proxies []string, origin string) (int, string) {
	t.Helper()
	body := map[string]any{
		"base_revision": baseRevision,
		"name":          name,
		"state":         state,
		"worker_limit":  workers,
		"proxies":       proxies,
	}
	if origin != "" {
		body["origin"] = origin
	}
	return p3Request(t, "POST", env.phaseURL+"/api/v3/runners/"+id.String()+"/config", body)
}

type phase3SubmitResult struct {
	Operation phase3.RunnerConfigOperation `json:"operation"`
	Snapshot  phase3.RunnerSnapshot        `json:"snapshot"`
}

func submitPhase3ConfigOK(t *testing.T, env p3Env, id uuid.UUID, baseRevision int64, name, state string, workers int, proxies []string) phase3SubmitResult {
	t.Helper()
	code, body := sendPhase3Config(t, env, id, baseRevision, name, state, workers, proxies, "")
	if code != http.StatusAccepted {
		t.Fatalf("submit config status %d: %s", code, body)
	}
	var out phase3SubmitResult
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Operation.Status != "pending" || out.Operation.ID == uuid.Nil {
		t.Fatalf("unexpected pending operation: %#v", out.Operation)
	}
	if out.Snapshot.Sync.Status != "pending" || out.Snapshot.Sync.OperationID == nil || *out.Snapshot.Sync.OperationID != out.Operation.ID {
		t.Fatalf("unexpected pending snapshot sync: %#v", out.Snapshot.Sync)
	}
	return out
}

type phase3ApplyPayload struct {
	OperationID  uuid.UUID                 `json:"operation_id"`
	RunnerID     uuid.UUID                 `json:"runner_id"`
	BaseRevision int64                     `json:"base_revision"`
	Config       phase3.RunnerConfigValues `json:"config"`
	ProxySHA256  string                    `json:"proxy_sha256"`
}

func readPhase3Apply(t *testing.T, conn *websocket.Conn, op phase3.RunnerConfigOperation) phase3ApplyPayload {
	t.Helper()
	msg := readEnvelopeWithin(t, conn, 5*time.Second)
	if msg.Type != "runner.config.apply" {
		t.Fatalf("expected runner.config.apply, got %#v payload=%s", msg, msg.Payload)
	}
	var payload phase3ApplyPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.OperationID != op.ID || payload.BaseRevision != op.BaseRevision {
		t.Fatalf("apply payload does not match operation: %#v vs %#v", payload, op)
	}
	if payload.ProxySHA256 != testRunnerProxiesHash(op.Config.Proxies) {
		t.Fatalf("apply proxy hash %q does not match canonical hash", payload.ProxySHA256)
	}
	return payload
}

func ackPhase3Apply(t *testing.T, conn *websocket.Conn, opID uuid.UUID, proxyHash string, proxyCount int) {
	t.Helper()
	sendEnvelope(t, conn, runnerhub.Envelope{
		Protocol:  runnerhub.ProtocolVersion,
		Type:      "runner.config.apply_ack",
		MessageID: uuid.NewString(),
		Payload: p3JSON(map[string]any{
			"operation_id": opID.String(),
			"proxy_sha256": proxyHash,
			"proxy_count":  proxyCount,
		}),
	})
}

type phase3ConfigStatus struct {
	Status      string                 `json:"status"`
	OperationID string                 `json:"operation_id"`
	Error       string                 `json:"error"`
	Snapshot    *phase3.RunnerSnapshot `json:"snapshot"`
}

func confirmPhase3Apply(t *testing.T, conn *websocket.Conn, op phase3.RunnerConfigOperation) phase3.RunnerSnapshot {
	t.Helper()
	ackPhase3Apply(t, conn, op.ID, testRunnerProxiesHash(op.Config.Proxies), len(op.Config.Proxies))
	msg := readEnvelopeWithin(t, conn, 5*time.Second)
	if msg.Type != "runner.snapshot" {
		t.Fatalf("expected runner.snapshot, got %#v payload=%s", msg, msg.Payload)
	}
	var snap phase3.RunnerSnapshot
	if err := json.Unmarshal(msg.Payload, &snap); err != nil {
		t.Fatal(err)
	}
	status := readEnvelopeWithin(t, conn, 5*time.Second)
	if status.Type != "runner.config_status" {
		t.Fatalf("expected runner.config_status, got %#v payload=%s", status, status.Payload)
	}
	var state phase3ConfigStatus
	if err := json.Unmarshal(status.Payload, &state); err != nil {
		t.Fatal(err)
	}
	if state.Status != "confirmed" || state.OperationID != op.ID.String() {
		t.Fatalf("unexpected status: %#v", state)
	}
	if snap.ConfigRevision != op.BaseRevision+1 {
		t.Fatalf("revision = %d, want %d", snap.ConfigRevision, op.BaseRevision+1)
	}
	if snap.Sync.Status != "confirmed" {
		t.Fatalf("snapshot sync = %#v, want confirmed", snap.Sync)
	}
	return snap
}

func readPhase3ConfigStatus(t *testing.T, conn *websocket.Conn) phase3ConfigStatus {
	t.Helper()
	msg := readEnvelopeWithin(t, conn, 5*time.Second)
	if msg.Type != "runner.config_status" {
		t.Fatalf("expected runner.config_status, got %#v payload=%s", msg, msg.Payload)
	}
	var state phase3ConfigStatus
	if err := json.Unmarshal(msg.Payload, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestPhase3ConfigSyncSnapshotRevisionAndConflict(t *testing.T) {
	env := newPhase3(t)
	runnerID := uuid.New()
	conn, welcome := dialPhase3Sync(t, env.phaseURL, runnerID, "sync-runner", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	if initial.RunnerID != runnerID || initial.ConfigRevision != 1 {
		t.Fatalf("unexpected initial snapshot: %#v", initial)
	}
	if initial.Config.Name != "sync-runner" || initial.Config.State != "ready" || initial.Config.WorkerLimit != 2 {
		t.Fatalf("unexpected initial config: %#v", initial.Config)
	}
	if initial.Config.Proxies == nil || len(initial.Config.Proxies) != 0 {
		t.Fatalf("initial proxies = %#v, want empty non-nil", initial.Config.Proxies)
	}
	if initial.ProxySHA256 != testRunnerProxiesHash(nil) {
		t.Fatalf("empty proxy hash = %q", initial.ProxySHA256)
	}
	if !initial.Runtime.Connected || initial.Runtime.AppVersion != "dev" {
		t.Fatalf("unexpected runtime: %#v", initial.Runtime)
	}

	// The Admin must acknowledge the snapshot before it may request work.
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.ready", MessageID: uuid.NewString()})
	blocked := readEnvelopeWithin(t, conn, 5*time.Second)
	if blocked.Type != "error" || !strings.Contains(string(blocked.Payload), "snapshot acknowledgement required") {
		t.Fatalf("ready before snapshot ack = %#v payload=%s", blocked, blocked.Payload)
	}
	badAck := initial
	badAck.ConfigRevision = 99
	ackPhase3Snapshot(t, conn, badAck)
	mismatch := readPhase3ConfigStatus(t, conn)
	if mismatch.Status != "failed" || !strings.Contains(mismatch.Error, "snapshot revision mismatch") {
		t.Fatalf("bad snapshot ack status = %#v", mismatch)
	}
	resent := readEnvelopeWithin(t, conn, 5*time.Second)
	if resent.Type != "runner.snapshot" || !strings.Contains(string(resent.Payload), `"config_revision":1`) {
		t.Fatalf("expected authoritative snapshot resend, got %#v payload=%s", resent, resent.Payload)
	}
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "runner.ready", MessageID: uuid.NewString()})
	stillBlocked := readEnvelopeWithin(t, conn, 5*time.Second)
	if stillBlocked.Type != "error" || !strings.Contains(string(stillBlocked.Payload), "snapshot acknowledgement required") {
		t.Fatalf("ready after rejected snapshot ack = %#v payload=%s", stillBlocked, stillBlocked.Payload)
	}
	ackPhase3Snapshot(t, conn, initial)
	expectPhase3Idle(t, conn)

	// Stale writes are rejected with the authoritative snapshot.
	code, body := sendPhase3Config(t, env, runnerID, 0, "Stale", "ready", 2, []string{}, "")
	if code != http.StatusConflict || !strings.Contains(body, `"revision_conflict"`) || !strings.Contains(body, `"current_revision":1`) || !strings.Contains(body, `"current_snapshot"`) {
		t.Fatalf("stale submit = %d %s", code, body)
	}
	// Validation failures never create an operation.
	for _, tc := range []struct {
		name    string
		workers int
	}{
		{"zero", 0},
		{"too high", 11},
	} {
		code, body = sendPhase3Config(t, env, runnerID, 1, "Bad", "ready", tc.workers, []string{}, "")
		if code != http.StatusBadRequest || !strings.Contains(body, "workers must be between 1 and 10") {
			t.Fatalf("%s worker validation = %d %s", tc.name, code, body)
		}
	}
	code, body = sendPhase3Config(t, env, runnerID, 1, "Bad", "ready", 2, []string{"not a proxy"}, "")
	if code != http.StatusBadRequest || !strings.Contains(body, "proxy line 1") {
		t.Fatalf("bad proxy validation = %d %s", code, body)
	}

	proxies := []string{"socks5://user:pass@127.0.0.1:1081", "http://10.0.0.2:8080"}
	submitted := submitPhase3ConfigOK(t, env, runnerID, 1, "Board Name", "maintenance", 4, proxies)
	if submitted.Operation.Origin != "board" {
		t.Fatalf("origin = %q, want board", submitted.Operation.Origin)
	}
	if submitted.Snapshot.ConfigRevision != 1 || submitted.Snapshot.Config.Name != "sync-runner" {
		t.Fatalf("pending snapshot changed confirmed config: %#v", submitted.Snapshot)
	}
	if submitted.Snapshot.Config.WorkerLimit != 2 {
		// Guard against accidentally exposing the pending worker limit as confirmed.
		t.Fatalf("pending snapshot worker limit = %d", submitted.Snapshot.Config.WorkerLimit)
	}
	apply := readPhase3Apply(t, conn, submitted.Operation)
	if apply.RunnerID != runnerID || apply.Config.Name != "Board Name" || apply.Config.State != "maintenance" || apply.Config.WorkerLimit != 4 {
		t.Fatalf("unexpected apply payload: %#v", apply)
	}
	if strings.Join(apply.Config.Proxies, "\n") != strings.Join(proxies, "\n") {
		t.Fatalf("apply proxies = %#v", apply.Config.Proxies)
	}
	// A second writer cannot stack an operation and pending configuration blocks leases.
	code, body = sendPhase3Config(t, env, runnerID, 1, "Second", "ready", 2, []string{}, "")
	if code != http.StatusConflict || !strings.Contains(body, `"operation_pending"`) {
		t.Fatalf("concurrent submit = %d %s", code, body)
	}
	expectPhase3Idle(t, conn)

	confirmed := confirmPhase3Apply(t, conn, submitted.Operation)
	if confirmed.Config.Name != "Board Name" || confirmed.Config.State != "maintenance" || confirmed.Config.WorkerLimit != 4 || confirmed.ConfigRevision != 2 {
		t.Fatalf("confirmed snapshot = %#v", confirmed)
	}
	if strings.Join(confirmed.Config.Proxies, "\n") != strings.Join(proxies, "\n") {
		t.Fatalf("confirmed proxies = %#v", confirmed.Config.Proxies)
	}
	live := phase3Snapshot(t, env, runnerID)
	if live.ConfigRevision != 2 || live.Config.Name != "Board Name" || live.ProxySHA256 != confirmed.ProxySHA256 {
		t.Fatalf("live snapshot after confirm = %#v", live)
	}
	code, body = sendPhase3Config(t, env, runnerID, 1, "Stale Again", "ready", 2, []string{}, "")
	if code != http.StatusConflict || !strings.Contains(body, `"revision_conflict"`) || !strings.Contains(body, `"current_revision":2`) {
		t.Fatalf("stale submit after confirm = %d %s", code, body)
	}
}

func TestPhase3ConfigSyncBoardEventsStream(t *testing.T) {
	env := newPhase3(t)
	runnerID := uuid.New()
	conn, welcome := dialPhase3Sync(t, env.phaseURL, runnerID, "events-runner", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	ackPhase3Snapshot(t, conn, initial)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", env.phaseURL+"/api/v3/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected SSE response: %d %v", resp.StatusCode, resp.Header)
	}
	type sseEvent struct {
		name string
		data struct {
			Seq      uint64                `json:"seq"`
			Snapshot phase3.RunnerSnapshot `json:"snapshot"`
		}
	}
	events := make(chan sseEvent, 16)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		var ev, data string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			case line == "" && ev != "":
				var parsed sseEvent
				parsed.name = ev
				if err := json.Unmarshal([]byte(data), &parsed.data); err == nil {
					select {
					case events <- parsed:
					case <-ctx.Done():
						return
					}
				}
				ev, data = "", ""
			}
		}
	}()
	nextEvent := func() sseEvent {
		t.Helper()
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("SSE stream ended early")
			}
			if ev.name != "snapshot" {
				t.Fatalf("unexpected SSE event %q", ev.name)
			}
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for SSE event")
			return sseEvent{}
		}
	}
	initialEvent := nextEvent()
	if initialEvent.data.Snapshot.RunnerID != runnerID || initialEvent.data.Snapshot.ConfigRevision != 1 {
		t.Fatalf("initial SSE snapshot = %#v", initialEvent.data)
	}
	submitted := submitPhase3ConfigOK(t, env, runnerID, 1, "Streamed", "ready", 3, []string{})
	readPhase3Apply(t, conn, submitted.Operation)
	pendingEvent := nextEvent()
	if pendingEvent.data.Snapshot.ConfigRevision != 1 || pendingEvent.data.Snapshot.Sync.Status != "pending" {
		t.Fatalf("pending SSE snapshot = %#v", pendingEvent.data)
	}
	confirmPhase3Apply(t, conn, submitted.Operation)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("SSE stream ended before confirmed revision")
			}
			if ev.data.Snapshot.ConfigRevision == 2 {
				if ev.data.Snapshot.Config.Name != "Streamed" || ev.data.Snapshot.Sync.Status != "confirmed" || ev.data.Snapshot.ProxySHA256 != testRunnerProxiesHash(nil) {
					t.Fatalf("confirmed SSE snapshot = %#v", ev.data.Snapshot)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for confirmed SSE snapshot")
		}
	}
}

func TestPhase3ConfigSyncApplyFailuresPreserveConfirmed(t *testing.T) {
	env := newPhase3(t)
	ctx := context.Background()
	runnerID := uuid.New()
	conn, welcome := dialPhase3Sync(t, env.phaseURL, runnerID, "failure-runner", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	ackPhase3Snapshot(t, conn, initial)
	expectPhase3Idle(t, conn)

	proxies := []string{"socks5://u:p@127.0.0.1:1080"}
	mismatchOp := submitPhase3ConfigOK(t, env, runnerID, 1, "Mismatch", "ready", 3, proxies)
	readPhase3Apply(t, conn, mismatchOp.Operation)
	ackPhase3Apply(t, conn, mismatchOp.Operation.ID, strings.Repeat("0", 64), 1)
	mismatch := readPhase3ConfigStatus(t, conn)
	if mismatch.Status != "failed" || !strings.Contains(mismatch.Error, "proxy sync mismatch") || mismatch.Snapshot == nil {
		t.Fatalf("mismatch ack status = %#v", mismatch)
	}
	if mismatch.Snapshot.ConfigRevision != 1 || mismatch.Snapshot.Config.Name != "failure-runner" || mismatch.Snapshot.Config.WorkerLimit != 2 {
		t.Fatalf("mismatch changed confirmed config: %#v", mismatch.Snapshot)
	}

	// Replaying the old acknowledgement must not apply the already failed operation.
	ackPhase3Apply(t, conn, mismatchOp.Operation.ID, testRunnerProxiesHash(proxies), len(proxies))
	resolved := readPhase3ConfigStatus(t, conn)
	if resolved.Status != "failed" || resolved.Error == "" || resolved.Snapshot == nil || resolved.Snapshot.ConfigRevision != 1 {
		t.Fatalf("resolved ack status = %#v", resolved)
	}
	expectPhase3Idle(t, conn)

	rejectOp := submitPhase3ConfigOK(t, env, runnerID, 1, "Rejected", "maintenance", 5, proxies)
	readPhase3Apply(t, conn, rejectOp.Operation)
	sendEnvelope(t, conn, runnerhub.Envelope{
		Protocol:  runnerhub.ProtocolVersion,
		Type:      "runner.config.apply_nack",
		MessageID: uuid.NewString(),
		Payload:   p3JSON(map[string]any{"operation_id": rejectOp.Operation.ID.String(), "error": "admin rejected"}),
	})
	nackSnapshot := readEnvelopeWithin(t, conn, 5*time.Second)
	if nackSnapshot.Type != "runner.snapshot" {
		t.Fatalf("expected runner.snapshot after nack, got %#v", nackSnapshot)
	}
	var rejected phase3.RunnerSnapshot
	if err := json.Unmarshal(nackSnapshot.Payload, &rejected); err != nil {
		t.Fatal(err)
	}
	if rejected.ConfigRevision != 1 || rejected.Config.Name != "failure-runner" {
		t.Fatalf("nack changed confirmed config: %#v", rejected)
	}
	nackStatus := readPhase3ConfigStatus(t, conn)
	if nackStatus.Status != "failed" || nackStatus.Error != "admin rejected" || nackStatus.Snapshot == nil || nackStatus.Snapshot.ConfigRevision != 1 {
		t.Fatalf("nack status = %#v", nackStatus)
	}

	timeoutOp := submitPhase3ConfigOK(t, env, runnerID, 1, "Timeout", "ready", 3, proxies)
	readPhase3Apply(t, conn, timeoutOp.Operation)
	time.Sleep(20 * time.Millisecond)
	expired, err := env.store.FailExpiredConfigOperations(ctx, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if expired != 1 {
		t.Fatalf("expired operations = %d, want 1", expired)
	}
	ackPhase3Apply(t, conn, timeoutOp.Operation.ID, testRunnerProxiesHash(proxies), len(proxies))
	late := readPhase3ConfigStatus(t, conn)
	if late.Status != "failed" || late.Error == "" || late.Snapshot == nil || late.Snapshot.ConfigRevision != 1 || late.Snapshot.Config.Name != "failure-runner" {
		t.Fatalf("late ack after timeout = %#v", late)
	}
	afterTimeout := phase3Snapshot(t, env, runnerID)
	if afterTimeout.ConfigRevision != 1 || afterTimeout.Sync.Status != "failed" || !strings.Contains(afterTimeout.Sync.Error, "timed out") {
		t.Fatalf("snapshot after timeout = %#v", afterTimeout)
	}

	disconnectOp := submitPhase3ConfigOK(t, env, runnerID, 1, "Disconnected", "maintenance", 5, proxies)
	readPhase3Apply(t, conn, disconnectOp.Operation)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	disconnected := waitPhase3Snapshot(t, env, runnerID, func(snap phase3.RunnerSnapshot) bool {
		return !snap.Runtime.Connected && snap.Sync.Status == "failed" && strings.Contains(snap.Sync.Error, "disconnected")
	})
	if disconnected.ConfigRevision != 1 || disconnected.Config.Name != "failure-runner" || disconnected.Config.State != "ready" || disconnected.Config.WorkerLimit != 2 {
		t.Fatalf("disconnect changed confirmed config: %#v", disconnected)
	}

	reconnected, welcomeBack := dialPhase3Sync(t, env.phaseURL, runnerID, "Local Rename Ignored", 2, []string{"phase3", "config_sync"})
	reconnectedSnap := welcomePhase3Snapshot(t, welcomeBack)
	if reconnectedSnap.ConfigRevision != 1 || reconnectedSnap.Config.Name != "failure-runner" || reconnectedSnap.Config.State != "ready" || reconnectedSnap.Config.WorkerLimit != 2 {
		t.Fatalf("welcome after reconnect = %#v", reconnectedSnap)
	}
	if strings.Join(reconnectedSnap.Config.Proxies, "\n") != "" {
		t.Fatalf("welcome after reconnect restored unconfirmed proxies: %#v", reconnectedSnap.Config.Proxies)
	}
	ackPhase3Snapshot(t, reconnected, reconnectedSnap)
	expectPhase3Idle(t, reconnected)
	recovered := submitPhase3ConfigOK(t, env, runnerID, 1, "Recovered", "ready", 3, proxies)
	readPhase3Apply(t, reconnected, recovered.Operation)
	finalSnap := confirmPhase3Apply(t, reconnected, recovered.Operation)
	if finalSnap.ConfigRevision != 2 || finalSnap.Config.Name != "Recovered" || finalSnap.Config.WorkerLimit != 3 {
		t.Fatalf("recovered snapshot = %#v", finalSnap)
	}
}

func TestPhase3ConfigSyncProxyFidelityEmptyAndLarge(t *testing.T) {
	env := newPhase3(t)
	runnerID := uuid.New()
	conn, welcome := dialPhase3Sync(t, env.phaseURL, runnerID, "proxy-runner", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	ackPhase3Snapshot(t, conn, initial)

	empty := submitPhase3ConfigOK(t, env, runnerID, 1, "proxy-runner", "ready", 2, []string{})
	if empty.Operation.ProxySHA256 != testRunnerProxiesHash(nil) {
		t.Fatalf("empty proxy operation hash = %q", empty.Operation.ProxySHA256)
	}
	applyEmpty := readPhase3Apply(t, conn, empty.Operation)
	if len(applyEmpty.Config.Proxies) != 0 || applyEmpty.Config.Proxies == nil {
		t.Fatalf("empty apply proxies = %#v", applyEmpty.Config.Proxies)
	}
	confirmedEmpty := confirmPhase3Apply(t, conn, empty.Operation)
	if confirmedEmpty.ConfigRevision != 2 || confirmedEmpty.ProxySHA256 != testRunnerProxiesHash(nil) || len(confirmedEmpty.Config.Proxies) != 0 {
		t.Fatalf("empty confirmed snapshot = %#v", confirmedEmpty)
	}
	code, body := p3Request(t, "GET", env.phaseURL+"/api/v3/runners/"+runnerID.String()+"/snapshot", nil)
	if code != http.StatusOK || !strings.Contains(body, `"proxies":[]`) {
		t.Fatalf("empty proxies snapshot JSON = %d %s", code, body)
	}

	lines := make([]string, 1000)
	for i := range lines {
		lines[i] = fmt.Sprintf("socks5://user%04d:pass%04d@127.0.0.1:%d", i, i, 20000+i)
	}
	large := submitPhase3ConfigOK(t, env, runnerID, 2, "Large Pool", "ready", 2, lines)
	wantHash := testRunnerProxiesHash(lines)
	if large.Operation.ProxySHA256 != wantHash || large.Operation.Config.WorkerLimit != 2 {
		t.Fatalf("large operation = %#v hash=%s want=%s", large.Operation, large.Operation.ProxySHA256, wantHash)
	}
	applyLarge := readPhase3Apply(t, conn, large.Operation)
	if len(applyLarge.Config.Proxies) != 1000 {
		t.Fatalf("apply proxy count = %d, want 1000", len(applyLarge.Config.Proxies))
	}
	for i, line := range applyLarge.Config.Proxies {
		if line != lines[i] {
			t.Fatalf("apply proxy %d = %q, want %q", i, line, lines[i])
		}
	}
	confirmedLarge := confirmPhase3Apply(t, conn, large.Operation)
	if confirmedLarge.ConfigRevision != 3 || confirmedLarge.ProxySHA256 != wantHash || confirmedLarge.Config.WorkerLimit != 2 {
		t.Fatalf("large confirmed snapshot revision=%d hash=%s", confirmedLarge.ConfigRevision, confirmedLarge.ProxySHA256)
	}
	live := phase3Snapshot(t, env, runnerID)
	if len(live.Config.Proxies) != 1000 || live.ProxySHA256 != wantHash {
		t.Fatalf("large live snapshot count=%d hash=%s", len(live.Config.Proxies), live.ProxySHA256)
	}
	for i, line := range live.Config.Proxies {
		if line != lines[i] {
			t.Fatalf("live proxy %d = %q, want %q", i, line, lines[i])
		}
	}
	code, body = p3Request(t, "GET", env.phaseURL+"/api/v3/runners", nil)
	if code != http.StatusOK || !strings.Contains(body, `"proxy_count":1000`) {
		t.Fatalf("runner list proxy count = %d %s", code, body)
	}
	// A new operation after an empty pool and after a large pool uses the newest revision.
	code, body = sendPhase3Config(t, env, runnerID, 2, "Stale Pool", "ready", 2, lines, "")
	if code != http.StatusConflict || !strings.Contains(body, `"current_revision":3`) {
		t.Fatalf("stale large pool submit = %d %s", code, body)
	}
}

func TestPhase3ConfigSyncWorkerLimitDrainAndMaintenance(t *testing.T) {
	env := newPhase3(t)
	runnerID := uuid.New()
	conn, welcome := dialPhase3Sync(t, env.phaseURL, runnerID, "drain-runner", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	ackPhase3Snapshot(t, conn, initial)
	expectPhase3Idle(t, conn)

	readyOp := submitPhase3ConfigOK(t, env, runnerID, 1, "drain-runner", "ready", 2, []string{})
	readPhase3Apply(t, conn, readyOp.Operation)
	confirmed := confirmPhase3Apply(t, conn, readyOp.Operation)
	if confirmed.ConfigRevision != 2 || confirmed.Config.WorkerLimit != 2 {
		t.Fatalf("ready confirmation = %#v", confirmed)
	}
	code, body := p3Create(t, env, "u1:p:cookie_one\nu2:p:cookie_two", 1)
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":2`) {
		t.Fatalf("create jobs = %d %s", code, body)
	}
	first := p3Ready(t, conn)
	if first.Type != "job.assign" {
		t.Fatalf("first ready = %#v payload=%s", first, first.Payload)
	}
	sendEnvelope(t, conn, runnerhub.Envelope{Protocol: runnerhub.ProtocolVersion, Type: "job.ack", MessageID: "ack-1", JobID: first.JobID, AttemptID: first.AttemptID})

	// Lower the limit while one job is active: the active attempt stays alive,
	// but no second job may be leased at the new limit.
	drainOp := submitPhase3ConfigOK(t, env, runnerID, 2, "drain-runner", "ready", 1, []string{})
	readPhase3Apply(t, conn, drainOp.Operation)
	drained := confirmPhase3Apply(t, conn, drainOp.Operation)
	if drained.ConfigRevision != 3 || drained.Config.WorkerLimit != 1 || drained.Runtime.ActiveJobs != 1 {
		t.Fatalf("drained snapshot = %#v", drained)
	}
	job := p3Job(t, env, first.JobID.String())
	if state, _ := job["state"].(string); state != "running" && state != "assigned" {
		t.Fatalf("active job changed state after limit decrease: %#v", job)
	}
	expectPhase3Idle(t, conn)
	if queued := p3Queued(t, env); len(queued) != 1 {
		t.Fatalf("queued jobs after drain = %d, want 1", len(queued))
	}
	result := p3Result(t, conn, first, map[string]any{"outcome": "succeeded", "username": "u1", "password": "p", "roblox_cookie": "cookie_one"})
	if result.Type != "job.ack_result" {
		t.Fatalf("complete first job = %#v payload=%s", result, result.Payload)
	}
	second := p3Ready(t, conn)
	if second.Type != "job.assign" || second.JobID == first.JobID {
		t.Fatalf("second ready = %#v payload=%s", second, second.Payload)
	}
	result = p3Result(t, conn, second, map[string]any{"outcome": "succeeded", "username": "u2", "password": "p", "roblox_cookie": "cookie_two"})
	if result.Type != "job.ack_result" {
		t.Fatalf("complete second job = %#v payload=%s", result, result.Payload)
	}

	maintenanceOp := submitPhase3ConfigOK(t, env, runnerID, 3, "drain-runner", "maintenance", 1, []string{})
	readPhase3Apply(t, conn, maintenanceOp.Operation)
	inMaintenance := confirmPhase3Apply(t, conn, maintenanceOp.Operation)
	if inMaintenance.ConfigRevision != 4 || inMaintenance.Config.State != "maintenance" {
		t.Fatalf("maintenance snapshot = %#v", inMaintenance)
	}
	code, body = p3Create(t, env, "u3:p:cookie_three", 1)
	if code != http.StatusCreated || !strings.Contains(body, `"inserted":1`) {
		t.Fatalf("create maintenance job = %d %s", code, body)
	}
	expectPhase3Idle(t, conn)
	if queued := p3Queued(t, env); len(queued) != 1 {
		t.Fatalf("queued jobs in maintenance = %d, want 1", len(queued))
	}

	resumeOp := submitPhase3ConfigOK(t, env, runnerID, 4, "drain-runner", "ready", 1, []string{})
	readPhase3Apply(t, conn, resumeOp.Operation)
	resumed := confirmPhase3Apply(t, conn, resumeOp.Operation)
	if resumed.ConfigRevision != 5 || resumed.Config.State != "ready" {
		t.Fatalf("resumed snapshot = %#v", resumed)
	}
	third := p3Ready(t, conn)
	if third.Type != "job.assign" {
		t.Fatalf("ready after maintenance = %#v payload=%s", third, third.Payload)
	}
	result = p3Result(t, conn, third, map[string]any{"outcome": "succeeded", "username": "u3", "password": "p", "roblox_cookie": "cookie_three"})
	if result.Type != "job.ack_result" {
		t.Fatalf("complete third job = %#v payload=%s", result, result.Payload)
	}
}

func TestPhase3ConfigSyncAdminOriginAndLegacyCompatibility(t *testing.T) {
	env := newPhase3(t)

	legacyID := uuid.New()
	legacyConn, legacyWelcome := dialPhase3Sync(t, env.phaseURL, legacyID, "legacy-runner", 2, []string{"phase3"})
	legacySnap := welcomePhase3Snapshot(t, legacyWelcome)
	if legacySnap.ConfigRevision != 1 || legacySnap.Config.Name != "legacy-runner" {
		t.Fatalf("legacy welcome snapshot = %#v", legacySnap)
	}
	// Old Admins never send snapshot_ack and must still lease jobs.
	expectPhase3Idle(t, legacyConn)
	code, body := sendPhase3Config(t, env, legacyID, 1, "Legacy Board", "ready", 2, []string{}, "")
	if code != http.StatusConflict || !strings.Contains(body, `"admin_upgrade_required"`) {
		t.Fatalf("legacy config submit = %d %s", code, body)
	}
	if live := phase3Snapshot(t, env, legacyID); live.ConfigRevision != 1 || live.Config.Name != "legacy-runner" {
		t.Fatalf("legacy snapshot changed after rejected submit: %#v", live)
	}

	adminID := uuid.New()
	conn, welcome := dialPhase3Sync(t, env.phaseURL, adminID, "admin-runner", 2, []string{"phase3", "config_sync"})
	initial := welcomePhase3Snapshot(t, welcome)
	ackPhase3Snapshot(t, conn, initial)
	expectPhase3Idle(t, conn)

	sendEnvelope(t, conn, runnerhub.Envelope{
		Protocol:  runnerhub.ProtocolVersion,
		Type:      "runner.config.update",
		MessageID: "admin-update",
		Payload: p3JSON(map[string]any{
			"base_revision": 1,
			"origin":        "admin",
			"name":          "Admin Renamed",
			"state":         "maintenance",
			"worker_limit":  5,
			"proxies":       []string{"http://10.0.0.1:8080"},
		}),
	})
	pending := readPhase3ConfigStatus(t, conn)
	if pending.Status != "pending" || pending.Snapshot == nil || pending.Snapshot.ConfigRevision != 1 || pending.Snapshot.Sync.Status != "pending" {
		t.Fatalf("admin pending status = %#v", pending)
	}
	opID, err := uuid.Parse(pending.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	applyMsg := readEnvelopeWithin(t, conn, 5*time.Second)
	if applyMsg.Type != "runner.config.apply" {
		t.Fatalf("expected runner.config.apply for admin update, got %#v payload=%s", applyMsg, applyMsg.Payload)
	}
	var apply phase3ApplyPayload
	if err := json.Unmarshal(applyMsg.Payload, &apply); err != nil {
		t.Fatal(err)
	}
	if apply.OperationID != opID || apply.BaseRevision != 1 || apply.Config.Name != "Admin Renamed" || apply.Config.State != "maintenance" || apply.Config.WorkerLimit != 5 {
		t.Fatalf("admin apply payload = %#v", apply)
	}
	op := phase3.RunnerConfigOperation{ID: opID, RunnerID: adminID, BaseRevision: 1, Config: apply.Config}
	confirmed := confirmPhase3Apply(t, conn, op)
	if confirmed.ConfigRevision != 2 || confirmed.Config.Name != "Admin Renamed" || confirmed.Config.State != "maintenance" || confirmed.Config.WorkerLimit != 5 {
		t.Fatalf("admin confirmed snapshot = %#v", confirmed)
	}

	// Stale Admin updates fail through the same revision check.
	sendEnvelope(t, conn, runnerhub.Envelope{
		Protocol:  runnerhub.ProtocolVersion,
		Type:      "runner.config.update",
		MessageID: "stale-admin-update",
		Payload: p3JSON(map[string]any{
			"base_revision": 1,
			"origin":        "admin",
			"name":          "Stale Admin",
			"state":         "ready",
			"worker_limit":  2,
			"proxies":       []string{},
		}),
	})
	stale := readPhase3ConfigStatus(t, conn)
	if stale.Status != "failed" || !strings.Contains(stale.Error, "configuration revision changed") || stale.Snapshot == nil || stale.Snapshot.ConfigRevision != 2 {
		t.Fatalf("stale admin update = %#v", stale)
	}
	expectPhase3Idle(t, conn)

	// Runtime-only updates publish a new snapshot without bumping the config revision.
	sendEnvelope(t, conn, runnerhub.Envelope{
		Protocol:  runnerhub.ProtocolVersion,
		Type:      "runner.runtime",
		MessageID: "runtime",
		Payload:   p3JSON(map[string]any{"cpu_percent": 12.5, "memory_percent": 33.5}),
	})
	runtimeSnap := waitPhase3Snapshot(t, env, adminID, func(snap phase3.RunnerSnapshot) bool {
		return snap.Runtime.CPUPercent == 12.5 && snap.Runtime.MemoryPercent == 33.5
	})
	if runtimeSnap.ConfigRevision != 2 || runtimeSnap.Config.Name != "Admin Renamed" {
		t.Fatalf("runtime snapshot changed config revision: %#v", runtimeSnap)
	}

	// Reconnecting with a local name must keep the server-confirmed identity.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitPhase3Snapshot(t, env, adminID, func(snap phase3.RunnerSnapshot) bool { return !snap.Runtime.Connected })
	reconnected, welcomeBack := dialPhase3Sync(t, env.phaseURL, adminID, "Local Name", 2, []string{"phase3", "config_sync"})
	back := welcomePhase3Snapshot(t, welcomeBack)
	if back.ConfigRevision != 2 || back.Config.Name != "Admin Renamed" || back.Config.State != "maintenance" || back.Config.WorkerLimit != 5 {
		t.Fatalf("welcome after admin reconnect = %#v", back)
	}
	if strings.Join(back.Config.Proxies, "\n") != "http://10.0.0.1:8080" {
		t.Fatalf("welcome after admin reconnect proxies = %#v", back.Config.Proxies)
	}
	ackPhase3Snapshot(t, reconnected, back)
	expectPhase3Idle(t, reconnected)
	// Confirmed state is durable in PostgreSQL and visible to all Board readers.
	live := phase3Snapshot(t, env, adminID)
	if live.ConfigRevision != 2 || live.Config.Name != "Admin Renamed" || live.ProxySHA256 != testRunnerProxiesHash([]string{"http://10.0.0.1:8080"}) {
		t.Fatalf("durable admin snapshot = %#v", live)
	}
}
