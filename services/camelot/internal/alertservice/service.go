// Package alertservice keeps the homelab alert ledger honest: a repeat of
// an active condition is counted on its row, a recovery closes it, a row
// nobody repeats ages out, and every transition is an event.
package alertservice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository"
)

// ImportActor is who imported rows' events are recorded as.
const ImportActor = "dita.db import"

// attempts is how often a write that lost a race is retried.
const attempts = 3

// Service is the alert service.
type Service interface {
	// OpenOrIncrement records a firing condition: it increments the active row of its dedupe key,
	// reopens the row that closed within the dedupe window, or opens a new row.
	OpenOrIncrement(ctx context.Context, request *alertmodel.OpenRequest) (*alertmodel.OpenResponse, error)
	// Resolve closes the active alert of a dedupe key, or the active alert with an ID.
	Resolve(ctx context.Context, request *alertmodel.ResolveRequest) (*alertmodel.CloseResponse, error)
	// ResolveAll closes every active alert of a source.
	ResolveAll(ctx context.Context, request *alertmodel.ResolveAllRequest) (*alertmodel.CloseResponse, error)
	// AgeOut closes, as aged_out, the active alerts not seen for the given number of days.
	AgeOut(ctx context.Context, request *alertmodel.AgeOutRequest) (*alertmodel.CloseResponse, error)
	// List returns alerts, newest last_seen first.
	List(ctx context.Context, request *alertmodel.ListRequest) (*alertmodel.ListResponse, error)
	// Events returns an alert's transitions, oldest first.
	Events(ctx context.Context, id int64) ([]*alertmodel.Event, error)
	// Summary counts the alerts by status and the active ones by source.
	Summary(ctx context.Context) (*alertmodel.Summary, error)
	// Updates returns the container updates.
	Updates(ctx context.Context) ([]*alertmodel.Update, error)
	// Services returns the homelab services.
	Services(ctx context.Context) ([]*alertmodel.Service, error)
	// Import copies dita.db's alerts, container updates and services into the ledger; running it again changes nothing.
	Import(ctx context.Context, source alertrepository.Source) (*alertmodel.ImportResponse, error)
}

// Config is the service's settings.
type Config struct {
	// DedupeWindow is how long after an alert closes a repeat reopens it; zero means alertmodel.DefaultDedupeWindow.
	DedupeWindow time.Duration
}

type service struct {
	config    Config
	alertRepo alertrepository.Repository
}

// New returns the Service.
func New(config Config, alertRepo alertrepository.Repository) Service {
	if config.DedupeWindow <= 0 {
		config.DedupeWindow = alertmodel.DefaultDedupeWindow
	}
	return &service{config: config, alertRepo: alertRepo}
}

// OpenOrIncrement records a firing condition.
func (s *service) OpenOrIncrement(ctx context.Context, request *alertmodel.OpenRequest) (*alertmodel.OpenResponse, error) {
	a, err := parseOpen(request)
	if err != nil {
		return nil, err
	}
	actor, err := parseActor(request.Actor)
	if err != nil {
		return nil, err
	}
	at := request.At.UTC()
	if request.At.IsZero() {
		at = time.Now().UTC()
	}
	for range attempts {
		resp, err := s.record(ctx, a, at, actor)
		if errors.Is(err, alertmodel.ErrStale) || errors.Is(err, alertmodel.ErrActiveKey) {
			continue
		}
		return resp, err
	}
	return nil, fmt.Errorf("%w: %s kept changing; try again", alertmodel.ErrStale, a.DedupeKey)
}

// record is one attempt of OpenOrIncrement.
func (s *service) record(ctx context.Context, report *alertmodel.Alert, at time.Time, actor string) (*alertmodel.OpenResponse, error) {
	rows, err := s.alertRepo.AlertSelect(ctx, &alertmodel.Filter{DedupeKey: report.DedupeKey, ActiveOnly: true, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		if rows, err = s.alertRepo.AlertSelect(ctx, &alertmodel.Filter{DedupeKey: report.DedupeKey, Limit: 1}); err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	if len(rows) == 1 {
		a := rows[0]
		readAt := a.UpdatedAt
		if a.Status.Active() {
			a.Count++
			a.LastSeen = latest(a.LastSeen, at)
			a.UpdatedAt = now
			e := &alertmodel.Event{Kind: alertmodel.EventIncremented, At: at, Actor: actor, Note: fmt.Sprintf("repeat %d", a.Count)}
			if err := s.alertRepo.AlertUpdate(ctx, a, readAt, []*alertmodel.Event{e}); err != nil {
				return nil, err
			}
			return &alertmodel.OpenResponse{Outcome: alertmodel.OutcomeIncremented, Alert: a}, nil
		}
		if closedAt, ok, err := s.closedAt(ctx, a.ID); err != nil {
			return nil, err
		} else if ok && at.Sub(closedAt) <= s.config.DedupeWindow {
			a.Count++
			a.Status = alertmodel.StatusOpen
			a.LastSeen = latest(a.LastSeen, at)
			a.UpdatedAt = now
			e := &alertmodel.Event{Kind: alertmodel.EventOpened, At: at, Actor: actor,
				Note: fmt.Sprintf("reopened: repeated %s after it closed, inside the %s dedupe window", at.Sub(closedAt).Round(time.Second), s.config.DedupeWindow)}
			if err := s.alertRepo.AlertUpdate(ctx, a, readAt, []*alertmodel.Event{e}); err != nil {
				return nil, err
			}
			return &alertmodel.OpenResponse{Outcome: alertmodel.OutcomeReopened, Alert: a}, nil
		}
	}
	a := *report
	a.Count, a.FirstSeen, a.LastSeen, a.Status, a.UpdatedAt = 1, at, at, alertmodel.StatusOpen, now
	e := &alertmodel.Event{Kind: alertmodel.EventOpened, At: at, Actor: actor}
	if err := s.alertRepo.AlertInsert(ctx, &a, []*alertmodel.Event{e}); err != nil {
		return nil, err
	}
	return &alertmodel.OpenResponse{Outcome: alertmodel.OutcomeOpened, Alert: &a}, nil
}

// closedAt is when alert id was closed here; false when its last event is not
// a close recorded by this module (an imported close has no known time).
func (s *service) closedAt(ctx context.Context, id int64) (time.Time, bool, error) {
	events, err := s.alertRepo.AlertEventSelect(ctx, id)
	if err != nil || len(events) == 0 {
		return time.Time{}, false, err
	}
	last := events[len(events)-1]
	if (last.Kind != alertmodel.EventResolved && last.Kind != alertmodel.EventAgedOut) || last.Actor == ImportActor {
		return time.Time{}, false, nil
	}
	return last.At, true, nil
}

// Resolve closes one active alert.
func (s *service) Resolve(ctx context.Context, request *alertmodel.ResolveRequest) (*alertmodel.CloseResponse, error) {
	actor, err := parseActor(request.Actor)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(request.DedupeKey)
	if (key == "") == (request.ID == 0) {
		return nil, fmt.Errorf("%w: give either a dedupe key or an alert id", alertmodel.ErrInvalid)
	}
	at := request.At.UTC()
	if request.At.IsZero() {
		at = time.Now().UTC()
	}
	var a *alertmodel.Alert
	if request.ID != 0 {
		if a, err = s.alertRepo.AlertGet(ctx, request.ID); err != nil {
			return nil, err
		}
		if !a.Status.Active() {
			return nil, fmt.Errorf("%w: alert %d is %s, not open or acked", alertmodel.ErrInvalid, a.ID, a.Status)
		}
	} else {
		rows, err := s.alertRepo.AlertSelect(ctx, &alertmodel.Filter{DedupeKey: key, ActiveOnly: true, Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("%w: no open or acked alert has dedupe key %q", alertmodel.ErrNotFound, key)
		}
		a = rows[0]
	}
	if err := s.close(ctx, a, alertmodel.StatusResolved, alertmodel.EventResolved, at, actor, ""); err != nil {
		return nil, err
	}
	return &alertmodel.CloseResponse{Closed: []*alertmodel.Alert{a}}, nil
}

// ResolveAll closes a source's active alerts.
func (s *service) ResolveAll(ctx context.Context, request *alertmodel.ResolveAllRequest) (*alertmodel.CloseResponse, error) {
	actor, err := parseActor(request.Actor)
	if err != nil {
		return nil, err
	}
	source := strings.TrimSpace(request.Source)
	if source == "" {
		return nil, fmt.Errorf("%w: source is required", alertmodel.ErrInvalid)
	}
	rows, err := s.alertRepo.AlertSelect(ctx, &alertmodel.Filter{Source: source, ActiveOnly: true})
	if err != nil {
		return nil, err
	}
	at := time.Now().UTC()
	for _, a := range rows {
		if err := s.close(ctx, a, alertmodel.StatusResolved, alertmodel.EventResolved, at, actor, "every alert of "+source+" resolved"); err != nil {
			return nil, err
		}
	}
	return &alertmodel.CloseResponse{Closed: rows}, nil
}

// AgeOut closes the active alerts not seen for OlderThanDays days.
func (s *service) AgeOut(ctx context.Context, request *alertmodel.AgeOutRequest) (*alertmodel.CloseResponse, error) {
	actor, err := parseActor(request.Actor)
	if err != nil {
		return nil, err
	}
	if request.OlderThanDays < 1 {
		return nil, fmt.Errorf("%w: older-than days %d (at least 1)", alertmodel.ErrInvalid, request.OlderThanDays)
	}
	rows, err := s.alertRepo.AlertSelect(ctx, &alertmodel.Filter{ActiveOnly: true})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	cutoff := now.AddDate(0, 0, -request.OlderThanDays)
	closed := []*alertmodel.Alert{}
	for _, a := range rows {
		if !a.LastSeen.Before(cutoff) {
			continue
		}
		note := fmt.Sprintf("no repeat for %d days (last seen %s)", request.OlderThanDays, a.LastSeen.Format(time.RFC3339))
		if err := s.close(ctx, a, alertmodel.StatusAgedOut, alertmodel.EventAgedOut, now, actor, note); err != nil {
			return nil, err
		}
		closed = append(closed, a)
	}
	return &alertmodel.CloseResponse{Closed: closed}, nil
}

// close moves a to status with its event.
func (s *service) close(ctx context.Context, a *alertmodel.Alert, status alertmodel.Status, kind alertmodel.EventKind, at time.Time, actor, note string) error {
	readAt := a.UpdatedAt
	a.Status, a.UpdatedAt = status, time.Now().UTC()
	return s.alertRepo.AlertUpdate(ctx, a, readAt, []*alertmodel.Event{{Kind: kind, At: at, Actor: actor, Note: note}})
}

// List returns alerts.
func (s *service) List(ctx context.Context, request *alertmodel.ListRequest) (*alertmodel.ListResponse, error) {
	filter := &alertmodel.Filter{Source: strings.TrimSpace(request.Source), ActiveOnly: request.ActiveOnly, Limit: request.Limit}
	if request.Status != "" {
		st, err := alertmodel.ParseStatus(request.Status)
		if err != nil {
			return nil, err
		}
		filter.Status = st
	}
	switch {
	case filter.Limit == 0:
		filter.Limit = alertmodel.DefaultListLimit
	case filter.Limit < 0 || filter.Limit > alertmodel.MaxListLimit:
		return nil, fmt.Errorf("%w: limit %d (1 to %d)", alertmodel.ErrInvalid, filter.Limit, alertmodel.MaxListLimit)
	}
	rows, err := s.alertRepo.AlertSelect(ctx, filter)
	if err != nil {
		return nil, err
	}
	return &alertmodel.ListResponse{Alerts: rows, Limit: filter.Limit}, nil
}

// Events returns an alert's transitions.
func (s *service) Events(ctx context.Context, id int64) ([]*alertmodel.Event, error) {
	if _, err := s.alertRepo.AlertGet(ctx, id); err != nil {
		return nil, err
	}
	return s.alertRepo.AlertEventSelect(ctx, id)
}

// Summary counts the alerts.
func (s *service) Summary(ctx context.Context) (*alertmodel.Summary, error) {
	counts, err := s.alertRepo.AlertCount(ctx)
	if err != nil {
		return nil, err
	}
	sum := &alertmodel.Summary{ByStatus: map[alertmodel.Status]int{}, BySource: map[string]int{}}
	for _, st := range alertmodel.Statuses {
		sum.ByStatus[st] = 0
	}
	for _, c := range counts {
		sum.ByStatus[c.Status] += c.N
		sum.Total += c.N
		if c.Status.Active() {
			sum.BySource[c.Source] += c.N
			sum.Active += c.N
		}
	}
	return sum, nil
}

// Updates returns the container updates.
func (s *service) Updates(ctx context.Context) ([]*alertmodel.Update, error) {
	return s.alertRepo.UpdateSelect(ctx)
}

// Services returns the homelab services.
func (s *service) Services(ctx context.Context) ([]*alertmodel.Service, error) {
	return s.alertRepo.ServiceSelect(ctx)
}

// Import copies dita.db into the ledger.
func (s *service) Import(ctx context.Context, source alertrepository.Source) (*alertmodel.ImportResponse, error) {
	snap, err := source.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	resp := &alertmodel.ImportResponse{Source: source.Path()}
	for _, a := range snap.Alerts {
		resp.Alerts.Read++
		outcome, err := s.importAlert(ctx, a)
		if err != nil {
			return nil, err
		}
		count(&resp.Alerts, outcome, fmt.Sprintf("%d %s", a.OriginID, a.DedupeKey))
	}
	for _, u := range snap.Updates {
		resp.Updates.Read++
		outcome, err := s.alertRepo.UpdateUpsert(ctx, u)
		if err != nil {
			return nil, err
		}
		count(&resp.Updates, outcome, u.Container)
	}
	for _, svc := range snap.Services {
		resp.Services.Read++
		outcome, err := s.alertRepo.ServiceUpsert(ctx, svc)
		if err != nil {
			return nil, err
		}
		count(&resp.Services, outcome, svc.Name)
	}
	return resp, nil
}

// importAlert inserts or updates one imported alert; any outcome but the
// repository's three is why the row was skipped.
func (s *service) importAlert(ctx context.Context, in *alertmodel.Alert) (string, error) {
	if _, err := alertmodel.ParseStatus(string(in.Status)); err != nil {
		return "status " + string(in.Status), nil
	}
	if in.DedupeKey == "" || in.Source == "" || in.FirstSeen.IsZero() || in.LastSeen.IsZero() {
		return "no dedupe key, source or times", nil
	}
	in.Count = max(in.Count, 1)
	now := time.Now().UTC()
	old, err := s.alertRepo.AlertGetByOrigin(ctx, in.OriginID)
	if err != nil {
		return "", err
	}
	if old == nil {
		a := *in
		a.UpdatedAt = now
		events := []*alertmodel.Event{{Kind: alertmodel.EventOpened, At: a.FirstSeen, Actor: ImportActor, Note: fmt.Sprintf("dita.db alert %d, count %d", a.OriginID, a.Count)}}
		if !a.Status.Active() {
			events = append(events, &alertmodel.Event{Kind: kindFor(a.Status), At: now, Actor: ImportActor, Note: "closed in dita.db; when is unknown"})
		}
		if err := s.alertRepo.AlertInsert(ctx, &a, events); err != nil {
			if errors.Is(err, alertmodel.ErrActiveKey) {
				return "an active alert received here holds the key", nil
			}
			return "", err
		}
		return alertrepository.Inserted, nil
	}
	if old.Count == in.Count && old.LastSeen.Equal(in.LastSeen) && old.Status == in.Status && old.Reported == in.Reported &&
		old.Severity == in.Severity && old.Title == in.Title && old.Message == in.Message && old.Service == in.Service {
		return alertrepository.Unchanged, nil
	}
	var events []*alertmodel.Event
	switch {
	case old.Status.Active() && !in.Status.Active():
		events = append(events, &alertmodel.Event{Kind: kindFor(in.Status), At: now, Actor: ImportActor, Note: "closed in dita.db; when is unknown"})
	case !old.Status.Active() && in.Status.Active():
		events = append(events, &alertmodel.Event{Kind: alertmodel.EventOpened, At: in.LastSeen, Actor: ImportActor, Note: "reopened in dita.db"})
	case in.Count > old.Count:
		events = append(events, &alertmodel.Event{Kind: alertmodel.EventIncremented, At: in.LastSeen, Actor: ImportActor, Note: fmt.Sprintf("count %d → %d in dita.db", old.Count, in.Count)})
	}
	readAt := old.UpdatedAt
	old.Service, old.Severity, old.Title, old.Message = in.Service, in.Severity, in.Title, in.Message
	old.Count, old.FirstSeen, old.LastSeen, old.Status, old.Reported, old.UpdatedAt = in.Count, in.FirstSeen, in.LastSeen, in.Status, in.Reported, now
	if err := s.alertRepo.AlertUpdate(ctx, old, readAt, events); err != nil {
		if errors.Is(err, alertmodel.ErrActiveKey) {
			return "an active alert received here holds the key", nil
		}
		return "", err
	}
	return alertrepository.Updated, nil
}

// kindFor is the event that closes an alert into status.
func kindFor(status alertmodel.Status) alertmodel.EventKind {
	if status == alertmodel.StatusAgedOut {
		return alertmodel.EventAgedOut
	}
	return alertmodel.EventResolved
}

// count adds one outcome to c; anything but inserted, updated or unchanged is a skip reason.
func count(c *alertmodel.ImportCount, outcome, what string) {
	switch outcome {
	case alertrepository.Inserted:
		c.Inserted++
	case alertrepository.Updated:
		c.Updated++
	case alertrepository.Unchanged:
		c.Unchanged++
	default:
		c.Skipped = append(c.Skipped, what+": "+outcome)
	}
}

// latest is the later of two times.
func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// parseOpen checks a report's fields.
func parseOpen(r *alertmodel.OpenRequest) (*alertmodel.Alert, error) {
	a := &alertmodel.Alert{Severity: strings.ToLower(strings.TrimSpace(r.Severity))}
	if a.Severity == "" {
		a.Severity = alertmodel.SeverityWarning
	}
	if !slices.Contains(alertmodel.Severities, a.Severity) {
		return nil, fmt.Errorf("%w: severity %q (critical, warning or info)", alertmodel.ErrInvalid, r.Severity)
	}
	fields := []struct {
		name     string
		raw      string
		dst      *string
		max      int
		required bool
		oneLine  bool
	}{
		{"source", r.Source, &a.Source, alertmodel.MaxKey, true, true},
		{"dedupe_key", r.DedupeKey, &a.DedupeKey, alertmodel.MaxKey, true, true},
		{"service", r.Service, &a.Service, alertmodel.MaxKey, false, true},
		{"title", r.Title, &a.Title, alertmodel.MaxTitle, true, true},
		{"message", r.Message, &a.Message, alertmodel.MaxMessage, false, false},
	}
	for _, f := range fields {
		v := strings.TrimSpace(f.raw)
		switch {
		case f.required && v == "":
			return nil, fmt.Errorf("%w: %s is required", alertmodel.ErrInvalid, f.name)
		case !utf8.ValidString(v):
			return nil, fmt.Errorf("%w: %s is not valid UTF-8", alertmodel.ErrInvalid, f.name)
		case utf8.RuneCountInString(v) > f.max:
			return nil, fmt.Errorf("%w: %s has %d characters, at most %d", alertmodel.ErrInvalid, f.name, utf8.RuneCountInString(v), f.max)
		case f.oneLine && strings.ContainsAny(v, "\r\n"):
			return nil, fmt.Errorf("%w: %s must be one line", alertmodel.ErrInvalid, f.name)
		}
		*f.dst = v
	}
	return a, nil
}

// parseActor reads who makes a change.
func parseActor(raw string) (string, error) {
	actor := strings.TrimSpace(raw)
	if actor == "" || strings.ContainsAny(actor, "\r\n") || utf8.RuneCountInString(actor) > alertmodel.MaxKey {
		return "", fmt.Errorf("%w: actor must be one non-empty line", alertmodel.ErrInvalid)
	}
	return actor, nil
}
