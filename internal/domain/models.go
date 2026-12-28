package domain

import (
	"time"

	"github.com/google/uuid"
)

type Proxy struct {
	ID        uuid.UUID  `json:"id"`
	Scheme    string     `json:"scheme"`
	Host      string     `json:"host"`
	Port      int        `json:"port"`
	Username  *string    `json:"username,omitempty"`
	Password  *string    `json:"password,omitempty"`
	Enabled   bool       `json:"enabled"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

type GoogleAccount struct {
	ID               uuid.UUID  `json:"id"`
	Email            string     `json:"email"`
	Password         string     `json:"password,omitempty"`
	LoginURL         string     `json:"login_url"`
	State            string     `json:"state"`
	AssignedRunnerID *uuid.UUID `json:"assigned_runner_id,omitempty"`
	CurrentSessionID *uuid.UUID `json:"current_session_id,omitempty"`
	FailureReason    string     `json:"failure_reason,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
}

type RobloxAccount struct {
	ID              uuid.UUID  `json:"id"`
	Username        *string    `json:"username,omitempty"`
	Password        *string    `json:"password,omitempty"`
	Cookie          string     `json:"cookie,omitempty"`
	State           string     `json:"state"`
	GoogleAccountID *uuid.UUID `json:"google_account_id,omitempty"`
	Phase2JobID     *uuid.UUID `json:"phase2_job_id,omitempty"`
	Phase3JobID     *uuid.UUID `json:"phase3_job_id,omitempty"`
	HarvestText     *string    `json:"harvest_text,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at,omitempty"`
}

type Loop struct {
	ID                uuid.UUID  `json:"id"`
	JobCount          int        `json:"job_count"`
	IntervalMinutes   int        `json:"interval_minutes"`
	RequestedRunnerID *uuid.UUID `json:"requested_runner_id,omitempty"`
	NextRunAt         time.Time  `json:"next_run_at"`
	LastRunAt         *time.Time `json:"last_run_at,omitempty"`
	StoppedAt         *time.Time `json:"stopped_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

type DownloadLink struct {
	Slot        string    `json:"slot"`
	DownloadURL string    `json:"download_url"`
	DocsURL     string    `json:"docs_url"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Runner struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	OS            string     `json:"os"`
	State         string     `json:"state"`
	Connected     bool       `json:"connected"`
	Capabilities  []string   `json:"capabilities"`
	SlotLimit     int        `json:"slot_limit"`
	Workers       int        `json:"workers"`
	ActiveSlots   int        `json:"active_slots"`
	AppVersion    string     `json:"app_version"`
	CPUPercent    float64    `json:"cpu_percent"`
	MemoryPercent float64    `json:"memory_percent"`
	LastSeenAt    *time.Time `json:"last_seen_at,omitempty"`
	Proxy         string     `json:"proxy,omitempty"`
	ProxyCount    int        `json:"proxy_count"`
	CreatedAt     time.Time  `json:"created_at"`
}

type Job struct {
	ID                uuid.UUID      `json:"id"`
	Type              string         `json:"type"`
	State             string         `json:"state"`
	RequestedRunnerID *uuid.UUID     `json:"requested_runner_id,omitempty"`
	RunnerID          *uuid.UUID     `json:"runner_id,omitempty"`
	GoogleAccountID   *uuid.UUID     `json:"google_account_id,omitempty"`
	RobloxAccountID   *uuid.UUID     `json:"roblox_account_id,omitempty"`
	GoogleEmail       string         `json:"google_email,omitempty"`
	RobloxUsername    string         `json:"roblox_username,omitempty"`
	SessionID         *uuid.UUID     `json:"session_id,omitempty"`
	ProxyID           *uuid.UUID     `json:"proxy_id,omitempty"`
	Payload           map[string]any `json:"payload,omitempty"`
	Result            map[string]any `json:"result,omitempty"`
	AttemptNumber     int            `json:"attempt_number"`
	ActiveAttemptID   *uuid.UUID     `json:"-"`
	CancelRequested   bool           `json:"cancel_requested"`
	ErrorCode         string         `json:"error_code,omitempty"`
	ErrorMessage      string         `json:"error_message,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	StartedAt         *time.Time     `json:"started_at,omitempty"`
	FinishedAt        *time.Time     `json:"finished_at,omitempty"`
}

type JobEvent struct {
	ID        int64          `json:"id"`
	AttemptID uuid.UUID      `json:"attempt_id"`
	Level     string         `json:"level"`
	Phase     string         `json:"phase,omitempty"`
	Message   string         `json:"message"`
	Data      map[string]any `json:"data,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

func ValidJobType(value string) bool {
	switch value {
	case "phase1", "phase2", "phase3_harvest", "phase2_phase3_harvest", "phase1_phase2_harvest", "phase1_phase2_phase3_harvest", "phase1_phase2":
		return true
	}
	return false
}
