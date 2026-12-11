package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository"
	"github.com/mrdhira/camelot/services/camelot/internal/pkg/sqlitedb"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// store returns the repository on a fresh in-memory database, and the database.
func store(t *testing.T) (alertrepository.Repository, *sql.DB) {
	t.Helper()
	db, err := sqlitedb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlitedb.Migrate(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), db, alertrepository.Migrations); err != nil {
		t.Fatal(err)
	}
	return alertrepository.NewSQLite(db), db
}

// alert is an alert of key in status.
func alert(key string, status alertmodel.Status) *alertmodel.Alert {
	return &alertmodel.Alert{Source: "uptime-kuma", Service: "jellyfin", Severity: "critical", Title: "down", DedupeKey: key, Count: 1,
		FirstSeen: t0, LastSeen: t0, Status: status, UpdatedAt: t0}
}

func opened() []*alertmodel.Event {
	return []*alertmodel.Event{{Kind: alertmodel.EventOpened, At: t0, Actor: "test"}}
}

func TestAlertInsert(t *testing.T) {
	tests := []struct {
		name  string
		first *alertmodel.Alert
		input *alertmodel.Alert
		err   error
	}{
		{name: "a new key", first: alert("a", alertmodel.StatusOpen), input: alert("b", alertmodel.StatusOpen)},
		{name: "a second open row of one key", first: alert("a", alertmodel.StatusOpen), input: alert("a", alertmodel.StatusOpen), err: alertmodel.ErrActiveKey},
		{name: "an acked row holds the key too", first: alert("a", alertmodel.StatusAcked), input: alert("a", alertmodel.StatusOpen), err: alertmodel.ErrActiveKey},
		{name: "an open row beside a resolved one", first: alert("a", alertmodel.StatusResolved), input: alert("a", alertmodel.StatusOpen)},
		{name: "two closed rows of one key", first: alert("a", alertmodel.StatusResolved), input: alert("a", alertmodel.StatusAgedOut)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, _ := store(t)
			ctx := context.Background()
			if err := repo.AlertInsert(ctx, tt.first, opened()); err != nil {
				t.Fatal(err)
			}
			events := opened()
			err := repo.AlertInsert(ctx, tt.input, events)
			if !errors.Is(err, tt.err) {
				t.Fatalf("AlertInsert() error = %v, want %v", err, tt.err)
			}
			if tt.err != nil {
				return
			}
			got, err := repo.AlertGet(ctx, tt.input.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.DedupeKey != tt.input.DedupeKey || got.Status != tt.input.Status || !got.FirstSeen.Equal(t0) || got.Count != 1 {
				t.Errorf("AlertGet() = %+v", got)
			}
			if events[0].ID == 0 || events[0].AlertID != tt.input.ID {
				t.Errorf("event = %+v, want an ID and alert %d", events[0], tt.input.ID)
			}
		})
	}
}

func TestActiveKeyIndex(t *testing.T) {
	// The partial unique index holds even for a write that skips the repository's check.
	_, db := store(t)
	insert := "INSERT INTO alerts (source, severity, title, dedupe_key, first_seen, last_seen, status, updated_at) VALUES ('s', 'info', 't', 'k', ?, ?, ?, ?)"
	for _, status := range []string{"resolved", "aged_out", "open"} {
		if _, err := db.Exec(insert, t0, t0, status, t0); err != nil {
			t.Fatalf("%s: %v", status, err)
		}
	}
	if _, err := db.Exec(insert, t0, t0, "acked", t0); err == nil {
		t.Error("a second active row of one key was stored")
	}
}

func TestAlertUpdate(t *testing.T) {
	later := t0.Add(time.Hour)
	tests := []struct {
		name   string
		readAt time.Time
		status alertmodel.Status
		other  alertmodel.Status
		err    error
		events int
	}{
		{name: "unchanged since read", readAt: t0, status: alertmodel.StatusResolved, events: 2},
		{name: "changed since read", readAt: t0.Add(-time.Second), status: alertmodel.StatusResolved, err: alertmodel.ErrStale, events: 1},
		{name: "reopening beside another open row", readAt: t0, status: alertmodel.StatusOpen, other: alertmodel.StatusOpen, err: alertmodel.ErrActiveKey, events: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, _ := store(t)
			ctx := context.Background()
			a := alert("k", alertmodel.StatusResolved)
			if tt.status == alertmodel.StatusResolved {
				a.Status = alertmodel.StatusOpen
			}
			if err := repo.AlertInsert(ctx, a, opened()); err != nil {
				t.Fatal(err)
			}
			if tt.other != "" {
				if err := repo.AlertInsert(ctx, alert("k", tt.other), opened()); err != nil {
					t.Fatal(err)
				}
			}
			a.Status, a.Count, a.LastSeen, a.UpdatedAt = tt.status, 2, later, later
			err := repo.AlertUpdate(ctx, a, tt.readAt, []*alertmodel.Event{{Kind: alertmodel.EventResolved, At: later, Actor: "test"}})
			if !errors.Is(err, tt.err) {
				t.Fatalf("AlertUpdate() error = %v, want %v", err, tt.err)
			}
			events, err := repo.AlertEventSelect(ctx, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != tt.events {
				t.Errorf("events = %d, want %d (the row and its event commit together)", len(events), tt.events)
			}
		})
	}
}

func TestAlertSelect(t *testing.T) {
	repo, _ := store(t)
	ctx := context.Background()
	for i, a := range []*alertmodel.Alert{alert("a", alertmodel.StatusOpen), alert("b", alertmodel.StatusResolved), alert("c", alertmodel.StatusAcked)} {
		a.LastSeen = t0.Add(time.Duration(i) * time.Minute)
		if i == 2 {
			a.Source = "beszel"
		}
		if err := repo.AlertInsert(ctx, a, opened()); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name     string
		input    alertmodel.Filter
		expected []string
	}{
		{name: "all, newest first", expected: []string{"c", "b", "a"}},
		{name: "by status", input: alertmodel.Filter{Status: alertmodel.StatusResolved}, expected: []string{"b"}},
		{name: "active", input: alertmodel.Filter{ActiveOnly: true}, expected: []string{"c", "a"}},
		{name: "by source", input: alertmodel.Filter{Source: "beszel"}, expected: []string{"c"}},
		{name: "limited", input: alertmodel.Filter{Limit: 1}, expected: []string{"c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := repo.AlertSelect(ctx, &tt.input)
			if err != nil {
				t.Fatal(err)
			}
			var keys []string
			for _, a := range got {
				keys = append(keys, a.DedupeKey)
			}
			if len(keys) != len(tt.expected) {
				t.Fatalf("AlertSelect() = %v, want %v", keys, tt.expected)
			}
			for i := range keys {
				if keys[i] != tt.expected[i] {
					t.Fatalf("AlertSelect() = %v, want %v", keys, tt.expected)
				}
			}
		})
	}
}

func TestUpsert(t *testing.T) {
	repo, _ := store(t)
	ctx := context.Background()
	applied := t0
	tests := []struct {
		name     string
		update   *alertmodel.Update
		service  *alertmodel.Service
		expected string
	}{
		{name: "new", update: &alertmodel.Update{Container: "jellyfin", Image: "jellyfin/jellyfin", RunningVersion: "10.9", LatestVersion: "10.10", Status: "pending"},
			service: &alertmodel.Service{Name: "jellyfin", URL: "http://jellyfin", Health: "running"}, expected: alertrepository.Inserted},
		{name: "the same again", update: &alertmodel.Update{Container: "jellyfin", Image: "jellyfin/jellyfin", RunningVersion: "10.9", LatestVersion: "10.10", Status: "pending"},
			service: &alertmodel.Service{Name: "jellyfin", URL: "http://jellyfin", Health: "running"}, expected: alertrepository.Unchanged},
		{name: "changed", update: &alertmodel.Update{Container: "jellyfin", Image: "jellyfin/jellyfin", RunningVersion: "10.10", LatestVersion: "10.10", Status: "applied", AppliedAt: &applied},
			service: &alertmodel.Service{Name: "jellyfin", URL: "http://jellyfin", Health: "running", CheckedAt: &applied}, expected: alertrepository.Updated},
		{name: "changed, then the same", update: &alertmodel.Update{Container: "jellyfin", Image: "jellyfin/jellyfin", RunningVersion: "10.10", LatestVersion: "10.10", Status: "applied", AppliedAt: &applied},
			service: &alertmodel.Service{Name: "jellyfin", URL: "http://jellyfin", Health: "running", CheckedAt: &applied}, expected: alertrepository.Unchanged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := repo.UpdateUpsert(ctx, tt.update)
			if err != nil || got != tt.expected {
				t.Errorf("UpdateUpsert() = %q, %v; want %q", got, err, tt.expected)
			}
			got, err = repo.ServiceUpsert(ctx, tt.service)
			if err != nil || got != tt.expected {
				t.Errorf("ServiceUpsert() = %q, %v; want %q", got, err, tt.expected)
			}
		})
	}
	updates, err := repo.UpdateSelect(ctx)
	if err != nil || len(updates) != 1 || updates[0].AppliedAt == nil || !updates[0].AppliedAt.Equal(applied) || updates[0].RunningVersion != "10.10" {
		t.Errorf("UpdateSelect() = %+v, %v", updates, err)
	}
	services, err := repo.ServiceSelect(ctx)
	if err != nil || len(services) != 1 || services[0].CheckedAt == nil {
		t.Errorf("ServiceSelect() = %+v, %v", services, err)
	}
}
