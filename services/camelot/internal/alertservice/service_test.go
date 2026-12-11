package alertservice_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice/alertservicetest"
)

// report is a firing condition of key, seen at.
func report(key string, at time.Time) *alertmodel.OpenRequest {
	return &alertmodel.OpenRequest{Source: "uptime-kuma", Service: "jellyfin", Severity: "critical", Title: "Jellyfin is down", DedupeKey: key, At: at, Actor: "webhook:kuma"}
}

// kinds lists an alert's event kinds.
func kinds(t *testing.T, svc alertservice.Service, id int64) []alertmodel.EventKind {
	t.Helper()
	events, err := svc.Events(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []alertmodel.EventKind
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func TestOpenOrIncrement(t *testing.T) {
	at := time.Now().UTC().Add(-time.Minute)
	tests := []struct {
		name     string
		input    func(*alertmodel.OpenRequest)
		expected *alertmodel.Alert
		err      error
	}{
		{name: "a new condition", expected: &alertmodel.Alert{Source: "uptime-kuma", Service: "jellyfin", Severity: "critical", Title: "Jellyfin is down", DedupeKey: "k", Count: 1, Status: alertmodel.StatusOpen}},
		{name: "no severity is a warning", input: func(r *alertmodel.OpenRequest) { r.Severity = "" },
			expected: &alertmodel.Alert{Source: "uptime-kuma", Service: "jellyfin", Severity: "warning", Title: "Jellyfin is down", DedupeKey: "k", Count: 1, Status: alertmodel.StatusOpen}},
		{name: "an unknown severity", input: func(r *alertmodel.OpenRequest) { r.Severity = "page" }, err: alertmodel.ErrInvalid},
		{name: "no dedupe key", input: func(r *alertmodel.OpenRequest) { r.DedupeKey = " " }, err: alertmodel.ErrInvalid},
		{name: "no title", input: func(r *alertmodel.OpenRequest) { r.Title = "" }, err: alertmodel.ErrInvalid},
		{name: "a two-line title", input: func(r *alertmodel.OpenRequest) { r.Title = "a\nb" }, err: alertmodel.ErrInvalid},
		{name: "no actor", input: func(r *alertmodel.OpenRequest) { r.Actor = "" }, err: alertmodel.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := alertservicetest.New(t, alertservice.Config{})
			r := report("k", at)
			if tt.input != nil {
				tt.input(r)
			}
			got, err := svc.OpenOrIncrement(context.Background(), r)
			if !errors.Is(err, tt.err) {
				t.Fatalf("OpenOrIncrement() error = %v, want %v", err, tt.err)
			}
			if tt.err != nil {
				return
			}
			a := got.Alert
			if got.Outcome != alertmodel.OutcomeOpened || a.ID == 0 || a.Source != tt.expected.Source || a.Service != tt.expected.Service || a.Severity != tt.expected.Severity ||
				a.Title != tt.expected.Title || a.DedupeKey != tt.expected.DedupeKey || a.Count != 1 || a.Status != alertmodel.StatusOpen || !a.FirstSeen.Equal(at) || !a.LastSeen.Equal(at) {
				t.Errorf("OpenOrIncrement() = %s %+v, want opened %+v", got.Outcome, a, tt.expected)
			}
		})
	}
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	first := time.Now().UTC().Add(-5 * time.Minute)
	tests := []struct {
		name     string
		window   time.Duration
		expected []string
		rows     int
		events   []alertmodel.EventKind
	}{
		{name: "a repeat inside the window reopens the row", window: 10 * time.Minute, expected: []string{"opened", "incremented", "resolved", "reopened"}, rows: 1,
			events: []alertmodel.EventKind{alertmodel.EventOpened, alertmodel.EventIncremented, alertmodel.EventResolved, alertmodel.EventOpened}},
		{name: "a repeat after the window opens a new row", window: time.Nanosecond, expected: []string{"opened", "incremented", "resolved", "opened"}, rows: 2,
			events: []alertmodel.EventKind{alertmodel.EventOpened, alertmodel.EventIncremented, alertmodel.EventResolved}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := alertservicetest.New(t, alertservice.Config{DedupeWindow: tt.window})
			var got []string
			opened, err := svc.OpenOrIncrement(ctx, report("k", first))
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, opened.Outcome)
			again, err := svc.OpenOrIncrement(ctx, report("k", first.Add(time.Minute)))
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, again.Outcome)
			if again.Alert.ID != opened.Alert.ID || again.Alert.Count != 2 || !again.Alert.LastSeen.Equal(first.Add(time.Minute)) || !again.Alert.FirstSeen.Equal(first) {
				t.Errorf("increment = %+v, want alert %d count 2", again.Alert, opened.Alert.ID)
			}
			closed, err := svc.Resolve(ctx, &alertmodel.ResolveRequest{DedupeKey: "k", Actor: "webhook:kuma"})
			if err != nil {
				t.Fatal(err)
			}
			if len(closed.Closed) != 1 || closed.Closed[0].Status != alertmodel.StatusResolved {
				t.Fatalf("Resolve() = %+v", closed.Closed)
			}
			got = append(got, alertmodel.OutcomeResolved)
			repeat, err := svc.OpenOrIncrement(ctx, report("k", time.Time{}))
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, repeat.Outcome)
			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("outcomes = %v, want %v", got, tt.expected)
			}
			if k := kinds(t, svc, opened.Alert.ID); !reflect.DeepEqual(k, tt.events) {
				t.Errorf("events = %v, want %v", k, tt.events)
			}
			list, err := svc.List(ctx, &alertmodel.ListRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Alerts) != tt.rows {
				t.Errorf("rows = %d, want %d", len(list.Alerts), tt.rows)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name  string
		input alertmodel.ResolveRequest
		err   error
	}{
		{name: "by dedupe key", input: alertmodel.ResolveRequest{DedupeKey: "k", Actor: "dita"}},
		{name: "by id", input: alertmodel.ResolveRequest{ID: 1, Actor: "dita"}},
		{name: "a key with no active alert", input: alertmodel.ResolveRequest{DedupeKey: "nope", Actor: "dita"}, err: alertmodel.ErrNotFound},
		{name: "a missing id", input: alertmodel.ResolveRequest{ID: 99, Actor: "dita"}, err: alertmodel.ErrNotFound},
		{name: "an id already resolved", input: alertmodel.ResolveRequest{ID: 2, Actor: "dita"}, err: alertmodel.ErrInvalid},
		{name: "both a key and an id", input: alertmodel.ResolveRequest{DedupeKey: "k", ID: 1, Actor: "dita"}, err: alertmodel.ErrInvalid},
		{name: "neither", input: alertmodel.ResolveRequest{Actor: "dita"}, err: alertmodel.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			svc := alertservicetest.New(t, alertservice.Config{})
			for _, key := range []string{"k", "gone"} {
				if _, err := svc.OpenOrIncrement(ctx, report(key, time.Time{})); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := svc.Resolve(ctx, &alertmodel.ResolveRequest{DedupeKey: "gone", Actor: "dita"}); err != nil {
				t.Fatal(err)
			}
			got, err := svc.Resolve(ctx, &tt.input)
			if !errors.Is(err, tt.err) {
				t.Fatalf("Resolve() error = %v, want %v", err, tt.err)
			}
			if tt.err == nil && (len(got.Closed) != 1 || got.Closed[0].ID != 1 || got.Closed[0].Status != alertmodel.StatusResolved) {
				t.Errorf("Resolve() = %+v, want alert 1 resolved", got.Closed)
			}
		})
	}
}

func TestResolveAll(t *testing.T) {
	ctx := context.Background()
	svc := alertservicetest.New(t, alertservice.Config{})
	for _, r := range []*alertmodel.OpenRequest{report("a", time.Time{}), report("b", time.Time{}), {Source: "beszel", Title: "disk", DedupeKey: "c", Actor: "t"}} {
		if _, err := svc.OpenOrIncrement(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.ResolveAll(ctx, &alertmodel.ResolveAllRequest{Source: "uptime-kuma", Actor: "dita"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Closed) != 2 {
		t.Errorf("ResolveAll() closed %d, want 2", len(got.Closed))
	}
	sum, err := svc.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := &alertmodel.Summary{
		ByStatus: map[alertmodel.Status]int{alertmodel.StatusOpen: 1, alertmodel.StatusAcked: 0, alertmodel.StatusResolved: 2, alertmodel.StatusAgedOut: 0},
		BySource: map[string]int{"beszel": 1}, Active: 1, Total: 3,
	}
	if !reflect.DeepEqual(sum, expected) {
		t.Errorf("Summary() = %+v, want %+v", sum, expected)
	}
}

func TestAgeOut(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	svc := alertservicetest.New(t, alertservice.Config{})
	for key, at := range map[string]time.Time{"stale": now.AddDate(0, 0, -40), "fresh": now.AddDate(0, 0, -2), "closed": now.AddDate(0, 0, -40)} {
		if _, err := svc.OpenOrIncrement(ctx, report(key, at)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Resolve(ctx, &alertmodel.ResolveRequest{DedupeKey: "closed", Actor: "dita"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AgeOut(ctx, &alertmodel.AgeOutRequest{OlderThanDays: 0, Actor: "dita"}); !errors.Is(err, alertmodel.ErrInvalid) {
		t.Errorf("AgeOut(0) error = %v, want ErrInvalid", err)
	}
	got, err := svc.AgeOut(ctx, &alertmodel.AgeOutRequest{OlderThanDays: 30, Actor: "dita"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Closed) != 1 || got.Closed[0].DedupeKey != "stale" || got.Closed[0].Status != alertmodel.StatusAgedOut {
		t.Fatalf("AgeOut() = %+v, want only stale aged out", got.Closed)
	}
	if k := kinds(t, svc, got.Closed[0].ID); !reflect.DeepEqual(k, []alertmodel.EventKind{alertmodel.EventOpened, alertmodel.EventAgedOut}) {
		t.Errorf("events = %v", k)
	}
	open, err := svc.List(ctx, &alertmodel.ListRequest{Status: "open"})
	if err != nil {
		t.Fatal(err)
	}
	if len(open.Alerts) != 1 || open.Alerts[0].DedupeKey != "fresh" {
		t.Errorf("open after AgeOut = %+v, want fresh", open.Alerts)
	}
}

func TestList(t *testing.T) {
	tests := []struct {
		name  string
		input alertmodel.ListRequest
		limit int
		err   error
	}{
		{name: "default limit", limit: alertmodel.DefaultListLimit},
		{name: "a limit", input: alertmodel.ListRequest{Limit: 5}, limit: 5},
		{name: "too large", input: alertmodel.ListRequest{Limit: alertmodel.MaxListLimit + 1}, err: alertmodel.ErrInvalid},
		{name: "negative", input: alertmodel.ListRequest{Limit: -1}, err: alertmodel.ErrInvalid},
		{name: "an unknown status", input: alertmodel.ListRequest{Status: "closed"}, err: alertmodel.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := alertservicetest.New(t, alertservice.Config{}).List(context.Background(), &tt.input)
			if !errors.Is(err, tt.err) {
				t.Fatalf("List() error = %v, want %v", err, tt.err)
			}
			if tt.err == nil && (got.Limit != tt.limit || got.Alerts == nil) {
				t.Errorf("List() = %+v, want limit %d and a non-nil list", got, tt.limit)
			}
		})
	}
}

// fileSum is the sha256 of a file.
func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestImport(t *testing.T) {
	ctx := context.Background()
	path := alertservicetest.DitaDB(t,
		`INSERT INTO alerts VALUES (1, 'uptime-kuma', NULL, 'critical', 'Jellyfin down', 'HTTP 502', 'kuma:jellyfin', 3, 1796000000.25, 1796000600.5, 'open', 0)`,
		`INSERT INTO alerts VALUES (2, 'beszel', NULL, 'warning', 'Disk 91%', '', 'beszel:disk', 1, 1796000000, 1796000000, 'resolved', 1)`,
		`INSERT INTO alerts VALUES (3, 'backup-verify', NULL, 'warning', 'Backup late', '', 'backup', 1, 1796000000, 1796000000, 'acked', 0)`,
		`INSERT INTO alerts VALUES (4, 'test', NULL, 'info', 'odd', '', 'odd', 1, 1796000000, 1796000000, 'snoozed', 0)`,
		`INSERT INTO container_updates (container, image, service, running_version, latest_version, status, applied_at) VALUES ('jellyfin', 'jellyfin/jellyfin', 'jellyfin', '10.9', '10.10', 'applied', 1796000000)`,
		`INSERT INTO container_updates (container, image, running_version, latest_version, status) VALUES ('sonarr', 'linuxserver/sonarr', '4.0', '4.1', 'pending')`,
		`INSERT INTO services VALUES ('jellyfin', 'container', 'http://jellyfin:8096', 'jellyfin', 1796000000, 'running', NULL)`,
	)
	before := fileSum(t, path)
	svc := alertservicetest.New(t, alertservice.Config{})
	importOnce := func() *alertmodel.ImportResponse {
		t.Helper()
		src, err := alertrepository.OpenDitaDB(path, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = src.Close() }()
		got, err := svc.Import(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	first := importOnce()
	expected := alertmodel.ImportResponse{Source: path,
		Alerts:   alertmodel.ImportCount{Read: 4, Inserted: 3, Skipped: []string{"4 odd: status snoozed"}},
		Updates:  alertmodel.ImportCount{Read: 2, Inserted: 2},
		Services: alertmodel.ImportCount{Read: 1, Inserted: 1},
	}
	if !reflect.DeepEqual(*first, expected) {
		t.Errorf("first import = %+v, want %+v", *first, expected)
	}
	second := importOnce()
	expected.Alerts = alertmodel.ImportCount{Read: 4, Unchanged: 3, Skipped: []string{"4 odd: status snoozed"}}
	expected.Updates = alertmodel.ImportCount{Read: 2, Unchanged: 2}
	expected.Services = alertmodel.ImportCount{Read: 1, Unchanged: 1}
	if !reflect.DeepEqual(*second, expected) {
		t.Errorf("second import = %+v, want %+v (idempotent)", *second, expected)
	}
	if fileSum(t, path) != before {
		t.Error("the import changed dita.db")
	}

	list, err := svc.List(ctx, &alertmodel.ListRequest{Status: "open"})
	if err != nil {
		t.Fatal(err)
	}
	kuma := list.Alerts[0]
	if len(list.Alerts) != 1 || kuma.OriginID != 1 || kuma.Count != 3 || !kuma.FirstSeen.Equal(time.Unix(1796000000, 250000000).UTC()) {
		t.Fatalf("imported open alerts = %+v", list.Alerts)
	}
	if k := kinds(t, svc, list.Alerts[0].ID); !reflect.DeepEqual(k, []alertmodel.EventKind{alertmodel.EventOpened}) {
		t.Errorf("imported open alert events = %v", k)
	}
	// A receiver-side repeat counts on the imported row.
	again, err := svc.OpenOrIncrement(ctx, &alertmodel.OpenRequest{Source: "uptime-kuma", Title: "Jellyfin down", DedupeKey: "kuma:jellyfin", Actor: "webhook:kuma"})
	if err != nil || again.Outcome != alertmodel.OutcomeIncremented || again.Alert.ID != kuma.ID || again.Alert.Count != 4 {
		t.Errorf("repeat of an imported alert = %+v, %v", again, err)
	}
	// A recovery right after the import of a closed row opens a new row: the import's close time is unknown.
	repeat, err := svc.OpenOrIncrement(ctx, &alertmodel.OpenRequest{Source: "beszel", Title: "Disk 91%", DedupeKey: "beszel:disk", Actor: "webhook:beszel"})
	if err != nil || repeat.Outcome != alertmodel.OutcomeOpened {
		t.Errorf("repeat of an imported closed alert = %+v, %v", repeat, err)
	}
	updates, err := svc.Updates(ctx)
	if err != nil || len(updates) != 2 || updates[0].ServiceName != "jellyfin" || updates[0].AppliedAt == nil || updates[1].AppliedAt != nil {
		t.Errorf("Updates() = %+v, %v", updates, err)
	}
}

func TestImportFollowsTheSource(t *testing.T) {
	ctx := context.Background()
	path := alertservicetest.DitaDB(t, `INSERT INTO alerts VALUES (1, 'uptime-kuma', NULL, 'critical', 'Jellyfin down', '', 'kuma:jellyfin', 1, 1796000000, 1796000000, 'open', 0)`)
	svc := alertservicetest.New(t, alertservice.Config{})
	steps := []struct {
		name   string
		change string
		count  alertmodel.ImportCount
		events []alertmodel.EventKind
	}{
		{name: "first import", count: alertmodel.ImportCount{Read: 1, Inserted: 1}, events: []alertmodel.EventKind{alertmodel.EventOpened}},
		{name: "a repeat in dita.db", change: "UPDATE alerts SET count = 2, last_seen = 1796000300", count: alertmodel.ImportCount{Read: 1, Updated: 1},
			events: []alertmodel.EventKind{alertmodel.EventOpened, alertmodel.EventIncremented}},
		{name: "resolved in dita.db", change: "UPDATE alerts SET status = 'resolved'", count: alertmodel.ImportCount{Read: 1, Updated: 1},
			events: []alertmodel.EventKind{alertmodel.EventOpened, alertmodel.EventIncremented, alertmodel.EventResolved}},
		{name: "no change", count: alertmodel.ImportCount{Read: 1, Unchanged: 1},
			events: []alertmodel.EventKind{alertmodel.EventOpened, alertmodel.EventIncremented, alertmodel.EventResolved}},
	}
	for _, st := range steps {
		if st.change != "" {
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(st.change); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
		}
		src, err := alertrepository.OpenDitaDB(path, "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.Import(ctx, src)
		_ = src.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Alerts, st.count) {
			t.Errorf("%s: alerts = %+v, want %+v", st.name, got.Alerts, st.count)
		}
		if k := kinds(t, svc, 1); !reflect.DeepEqual(k, st.events) {
			t.Errorf("%s: events = %v, want %v", st.name, k, st.events)
		}
	}
}

func TestOpenDitaDBRefusesOwnDatabase(t *testing.T) {
	path := alertservicetest.DitaDB(t)
	if _, err := alertrepository.OpenDitaDB(path, path); !errors.Is(err, alertmodel.ErrReadOnly) {
		t.Errorf("OpenDitaDB(own database) error = %v, want ErrReadOnly", err)
	}
}
