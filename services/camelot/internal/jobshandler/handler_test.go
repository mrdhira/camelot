package jobshandler_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wigata-Intech/w-tools/httpx"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice/alertservicetest"
	"github.com/mrdhira/camelot/services/camelot/internal/jobshandler"
)

// api is the endpoints on the web server, over a ledger holding two open alerts (kuma, beszel) and one resolved (old).
func api(t *testing.T) (http.Handler, alertservice.Service) {
	t.Helper()
	ctx := context.Background()
	svc := alertservicetest.New(t, alertservice.Config{})
	now := time.Now().UTC()
	for i, r := range []*alertmodel.OpenRequest{
		{Source: "uptime-kuma", Title: "old", DedupeKey: "old", At: now.Add(-3 * time.Minute)},
		{Source: "uptime-kuma", Title: "Jellyfin down", DedupeKey: "kuma", At: now.Add(-2 * time.Minute)},
		{Source: "beszel", Title: "Disk 91%", DedupeKey: "beszel", At: now.Add(-time.Minute)},
	} {
		r.Actor = "test"
		if _, err := svc.OpenOrIncrement(ctx, r); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := svc.Resolve(ctx, &alertmodel.ResolveRequest{DedupeKey: "old", Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httpx.New(httpx.Config{Addr: "127.0.0.1:7700"})
	jobshandler.New(logger, svc).Routes(srv)
	return srv, svc
}

func do(t *testing.T, srv http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "http://127.0.0.1:7700"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, "http://127.0.0.1:7700"+path, nil)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %d %q is not JSON: %v", method, path, w.Code, w.Body.String(), err)
	}
	return w.Code, out
}

// keys are the dedupe keys of a list response.
func keys(out map[string]any) []string {
	var ks []string
	list, _ := out["alerts"].([]any)
	for _, a := range list {
		ks = append(ks, a.(map[string]any)["dedupe_key"].(string))
	}
	return ks
}

func TestAlerts(t *testing.T) {
	srv, _ := api(t)
	tests := []struct {
		name     string
		path     string
		status   int
		expected string
	}{
		{name: "every alert, newest first", path: "/api/homelab/alerts", status: http.StatusOK, expected: "beszel kuma old"},
		{name: "open only", path: "/api/homelab/alerts?status=open", status: http.StatusOK, expected: "beszel kuma"},
		{name: "by source", path: "/api/homelab/alerts?source=uptime-kuma", status: http.StatusOK, expected: "kuma old"},
		{name: "limited", path: "/api/homelab/alerts?limit=1", status: http.StatusOK, expected: "beszel"},
		{name: "an unknown status", path: "/api/homelab/alerts?status=closed", status: http.StatusBadRequest},
		{name: "a limit that is not a number", path: "/api/homelab/alerts?limit=all", status: http.StatusBadRequest},
		{name: "a limit too large", path: "/api/homelab/alerts?limit=5000", status: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out := do(t, srv, http.MethodGet, tt.path, "")
			if code != tt.status {
				t.Fatalf("status = %d %v, want %d", code, out, tt.status)
			}
			if tt.status == http.StatusOK && strings.Join(keys(out), " ") != tt.expected {
				t.Errorf("alerts = %v, want %s", keys(out), tt.expected)
			}
		})
	}
}

func TestUpdates(t *testing.T) {
	srv, _ := api(t)
	code, out := do(t, srv, http.MethodGet, "/api/homelab/updates", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if list, ok := out["updates"].([]any); !ok || len(list) != 0 {
		t.Errorf("updates = %v, want an empty list", out["updates"])
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		status int
		actor  string
	}{
		{name: "by dedupe key", body: `{"dedupe_key":"kuma","actor":"dita"}`, status: http.StatusOK, actor: "dita"},
		{name: "by id, no actor", body: `{"id":2}`, status: http.StatusOK, actor: jobshandler.DefaultActor},
		{name: "malformed JSON", body: `{"dedupe_key":`, status: http.StatusBadRequest},
		{name: "an unknown field", body: `{"key":"kuma"}`, status: http.StatusBadRequest},
		{name: "neither key nor id", body: `{}`, status: http.StatusBadRequest},
		{name: "a key with nothing open", body: `{"dedupe_key":"old"}`, status: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, svc := api(t)
			code, out := do(t, srv, http.MethodPost, "/api/homelab/alerts/resolve", tt.body)
			if code != tt.status {
				t.Fatalf("status = %d %v, want %d", code, out, tt.status)
			}
			if tt.status != http.StatusOK {
				return
			}
			closed, _ := out["closed"].([]any)
			if len(closed) != 1 || closed[0].(map[string]any)["status"] != "resolved" {
				t.Fatalf("closed = %v", out)
			}
			events, err := svc.Events(context.Background(), 2)
			if err != nil {
				t.Fatal(err)
			}
			if last := events[len(events)-1]; last.Kind != alertmodel.EventResolved || last.Actor != tt.actor {
				t.Errorf("last event = %+v, want resolved by %s", last, tt.actor)
			}
		})
	}
}
