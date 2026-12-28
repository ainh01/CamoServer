package runnerhub

import (
	"encoding/json"

	"github.com/google/uuid"
)

const ProtocolVersion = 1

const MaxMessageBytes = 8 << 20

type Envelope struct {
	Protocol  int             `json:"protocol"`
	Type      string          `json:"type"`
	MessageID string          `json:"message_id,omitempty"`
	RunnerID  uuid.UUID       `json:"runner_id,omitempty"`
	JobID     uuid.UUID       `json:"job_id,omitempty"`
	AttemptID uuid.UUID       `json:"attempt_id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

type runnerHello struct {
	Name         string   `json:"name"`
	OS           string   `json:"os"`
	AppVersion   string   `json:"app_version"`
	SlotLimit    int      `json:"slot_limit"`
	Capabilities []string `json:"capabilities"`
	NameChanged  bool     `json:"name_changed"`

	ActiveAttemptIDs []string `json:"active_attempt_ids"`
}

type heartbeat struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryPercent float64 `json:"memory_percent"`
}

type jobEvent struct {
	Level   string         `json:"level"`
	Phase   string         `json:"phase"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

type runnerConfigApplyAck struct {
	OperationID string `json:"operation_id"`
	ProxySHA256 string `json:"proxy_sha256"`
	ProxyCount  int    `json:"proxy_count"`
}

type runnerConfigApplyNack struct {
	OperationID string `json:"operation_id"`
	Error       string `json:"error"`
}

type runnerConfigUpdate struct {
	BaseRevision int64    `json:"base_revision"`
	Origin       string   `json:"origin"`
	Name         string   `json:"name"`
	State        string   `json:"state"`
	WorkerLimit  int      `json:"worker_limit"`
	Proxies      []string `json:"proxies"`
}

type runnerSnapshotAck struct {
	RunnerID       uuid.UUID `json:"runner_id"`
	ConfigRevision int64     `json:"config_revision"`
}

func hasCapability(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}
