// Package alertmodel holds the homelab alert ledger: alerts (one row per
// incident, repeats counted on it), their append-only transitions, the
// container updates and the homelab services, mirrored from dita.db.
package alertmodel

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Status is an alert's state.
type Status string

// The alert states; open and acked are active (at most one active row per dedupe key).
const (
	StatusOpen     Status = "open"
	StatusAcked    Status = "acked"
	StatusResolved Status = "resolved"
	StatusAgedOut  Status = "aged_out"
)

// Statuses is every alert state, active first.
var Statuses = []Status{StatusOpen, StatusAcked, StatusResolved, StatusAgedOut}

// Active reports whether s is a state that still needs attention.
func (s Status) Active() bool { return s == StatusOpen || s == StatusAcked }

// ParseStatus reads a status; ErrInvalid names the allowed values.
func ParseStatus(raw string) (Status, error) {
	if s := Status(raw); slices.Contains(Statuses, s) {
		return s, nil
	}
	return "", fmt.Errorf("%w: status %q (open, acked, resolved or aged_out)", ErrInvalid, raw)
}

// The severities, most urgent first.
const (
	SeverityCritical = "critical"
	SeverityWarning  = "warning"
	SeverityInfo     = "info"
)

// Severities is every severity, most urgent first.
var Severities = []string{SeverityCritical, SeverityWarning, SeverityInfo}

// EventKind is one alert transition.
type EventKind string

// The transitions.
const (
	EventOpened      EventKind = "opened"
	EventIncremented EventKind = "incremented"
	EventResolved    EventKind = "resolved"
	EventAgedOut     EventKind = "aged_out"
)

// Limits on stored text, in characters.
const (
	MaxKey     = 200
	MaxTitle   = 300
	MaxMessage = 8000
)

// DefaultDedupeWindow is how long after an alert closes a repeat reopens it instead of opening a new row.
const DefaultDedupeWindow = 600 * time.Second

// DefaultListLimit and MaxListLimit bound a list.
const (
	DefaultListLimit = 100
	MaxListLimit     = 1000
)

// Alert is one incident: a dedupe key's open period, with its repeats counted.
type Alert struct {
	ID        int64     `json:"id"`
	Source    string    `json:"source"`
	Service   string    `json:"service"`
	Severity  string    `json:"severity"`
	Title     string    `json:"title"`
	Message   string    `json:"message"`
	DedupeKey string    `json:"dedupe_key"`
	Count     int       `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	Status    Status    `json:"status"`
	// Reported is whether the alert was sent to chat (by the Python pipeline; this module sends nothing).
	Reported bool `json:"reported"`
	// OriginID is the row's id in dita.db when it was imported; 0 when it was received here.
	OriginID  int64     `json:"origin_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Event is one transition of an alert, append-only.
type Event struct {
	ID      int64     `json:"id"`
	AlertID int64     `json:"alert_id"`
	Kind    EventKind `json:"kind"`
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Note    string    `json:"note,omitempty"`
}

// Update is a container's image update, as the scanner found it.
type Update struct {
	Container      string     `json:"container"`
	Image          string     `json:"image"`
	RunningVersion string     `json:"running_version"`
	LatestVersion  string     `json:"latest_version"`
	Status         string     `json:"status"`
	ComposeDir     string     `json:"compose_dir"`
	ServiceName    string     `json:"service_name"`
	AppliedAt      *time.Time `json:"applied_at"`
}

// Service is a homelab service and its last health check.
type Service struct {
	Name      string     `json:"name"`
	URL       string     `json:"url"`
	Health    string     `json:"health"`
	CheckedAt *time.Time `json:"checked_at"`
}

// Filter selects alerts.
type Filter struct {
	Status     Status
	Source     string
	DedupeKey  string
	ActiveOnly bool
	Limit      int
}

// OpenRequest reports a firing condition; At zero means now.
type OpenRequest struct {
	Source    string `json:"source"`
	Service   string `json:"service"`
	Severity  string `json:"severity"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	DedupeKey string `json:"dedupe_key"`
	At        time.Time
	Actor     string
}

// The outcomes of OpenOrIncrement.
const (
	OutcomeOpened      = "opened"
	OutcomeIncremented = "incremented"
	OutcomeReopened    = "reopened"
	OutcomeResolved    = "resolved"
	OutcomeNoOpenAlert = "no_open_alert"
)

// OpenResponse is the alert a report landed on and what happened to it.
type OpenResponse struct {
	Outcome string `json:"status"`
	Alert   *Alert `json:"alert"`
}

// ListRequest lists alerts, newest last_seen first; Status and Source empty mean any.
type ListRequest struct {
	Status string
	Source string
	// ActiveOnly keeps the open and acked alerts.
	ActiveOnly bool
	Limit      int
}

// ListResponse is a page of alerts.
type ListResponse struct {
	Alerts []*Alert `json:"alerts"`
	Limit  int      `json:"limit"`
}

// ResolveRequest closes the active alert of a dedupe key, or the alert with ID.
type ResolveRequest struct {
	DedupeKey string `json:"dedupe_key"`
	ID        int64  `json:"id"`
	Actor     string `json:"actor"`
	At        time.Time
}

// ResolveAllRequest closes every active alert of a source.
type ResolveAllRequest struct {
	Source string
	Actor  string
}

// AgeOutRequest closes the active alerts with no repeat for OlderThanDays days.
type AgeOutRequest struct {
	OlderThanDays int
	Actor         string
}

// CloseResponse is the alerts a resolve or an age-out closed.
type CloseResponse struct {
	Closed []*Alert `json:"closed"`
}

// Summary is the ledger in numbers, for the board header.
type Summary struct {
	// ByStatus counts every alert per status.
	ByStatus map[Status]int `json:"by_status"`
	// BySource counts the active (open or acked) alerts per source.
	BySource map[string]int `json:"by_source"`
	Active   int            `json:"active"`
	Total    int            `json:"total"`
}

// The summary's formulas (AGENTS.md rule 4).
const (
	FormulaActive   = "alerts whose status is open or acked"
	FormulaBySource = "active alerts grouped by the source that raised them"
	FormulaByStatus = "every alert in the ledger, grouped by status"
)

// Snapshot is what a read of dita.db returns.
type Snapshot struct {
	Alerts   []*Alert
	Updates  []*Update
	Services []*Service
}

// ImportCount is what an import did to one table.
type ImportCount struct {
	Read      int `json:"read"`
	Inserted  int `json:"inserted"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	// Skipped are alerts whose dedupe key already has an active row received here.
	Skipped []string `json:"skipped,omitempty"`
}

// ImportResponse is what an import did.
type ImportResponse struct {
	Source   string      `json:"source"`
	Alerts   ImportCount `json:"alerts"`
	Updates  ImportCount `json:"container_updates"`
	Services ImportCount `json:"homelab_services"`
}

// The domain's errors.
var (
	ErrNotFound  = errors.New("alert not found")
	ErrInvalid   = errors.New("invalid alert")
	ErrActiveKey = errors.New("an active alert already holds this dedupe key")
	ErrStale     = errors.New("the alert changed since it was read")
	ErrReadOnly  = errors.New("the import source is read-only")
)
