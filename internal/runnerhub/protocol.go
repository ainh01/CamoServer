package runnerhub

import (
	"encoding/json"

	"github.com/google/uuid"
)

// ProtocolVersion is incremented when the runner envelope contract changes.
const ProtocolVersion = 1

const MaxMessageBytes = 8 << 20

type Envelope struct {
	Protocol  int             `json:"protocol"`
	Type      string          `json:"type"`
	MessageID string          `json:"message_id,omitempty"`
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
	// ActiveAttemptIDs is sent by runners that keep running their in-flight
	// jobs across a WebSocket drop. nil = legacy runner (forgets jobs on
	// reconnect); non-nil = exact set of attempts the runner still holds.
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
