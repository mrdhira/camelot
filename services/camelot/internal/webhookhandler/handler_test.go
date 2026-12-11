package webhookhandler_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice/alertservicetest"
	"github.com/mrdhira/camelot/services/camelot/internal/webhookhandler"
)

var secret = []byte("fictional-test-secret")

const body = `{"service":"jellyfin","severity":"critical","title":"Jellyfin is down","message":"HTTP 502","dedupe_key":"kuma:jellyfin"}`

// receiver is the handler on a fresh ledger.
func receiver(t *testing.T) (http.Handler, alertservice.Service) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := alertservicetest.New(t, alertservice.Config{})
	h, err := webhookhandler.New([]webhookhandler.Route{{Name: "kuma", Secret: secret}}, logger, svc)
	if err != nil {
		t.Fatal(err)
	}
	srv := webhookhandler.NewServer("127.0.0.1:8644", logger)
	h.Routes(srv)
	return srv, svc
}

// sign is an independent V2 signature: hex HMAC-SHA256 of "<ts>.<body>".
func sign(ts, b string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(ts + "." + b))
	return hex.EncodeToString(mac.Sum(nil))
}

// post delivers b to route with headers.
func post(t *testing.T, srv http.Handler, route, b string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8644/webhooks/"+route, strings.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// signed are valid V2 headers for b at ts.
func signed(ts int64, b string) map[string]string {
	s := strconv.FormatInt(ts, 10)
	return map[string]string{webhookhandler.SignatureHeader: sign(s, b), webhookhandler.TimestampHeader: s}
}

func TestSignature(t *testing.T) {
	now := time.Now().Unix()
	tests := []struct {
		name     string
		headers  map[string]string
		body     string
		expected int
	}{
		{name: "valid V2", headers: signed(now, body), body: body, expected: http.StatusAccepted},
		{name: "valid V2, 299 s old", headers: signed(now-299, body), body: body, expected: http.StatusAccepted},
		{name: "valid V2, 299 s ahead", headers: signed(now+299, body), body: body, expected: http.StatusAccepted},
		{name: "wrong body", headers: signed(now, body), body: strings.Replace(body, "502", "503", 1), expected: http.StatusUnauthorized},
		{name: "stale timestamp: 301 s", headers: signed(now-301, body), body: body, expected: http.StatusUnauthorized},
		{name: "timestamp 305 s ahead", headers: signed(now+305, body), body: body, expected: http.StatusUnauthorized},
		{name: "V1 header only", headers: map[string]string{webhookhandler.LegacySignatureHeader: hex.EncodeToString(hmac.New(sha256.New, secret).Sum([]byte(body)))}, body: body, expected: http.StatusUnauthorized},
		{name: "V1 header holding a valid V2 value", headers: map[string]string{webhookhandler.LegacySignatureHeader: sign(strconv.FormatInt(now, 10), body), webhookhandler.TimestampHeader: strconv.FormatInt(now, 10)}, body: body, expected: http.StatusUnauthorized},
		{name: "V2 with the timestamp header missing", headers: map[string]string{webhookhandler.SignatureHeader: sign(strconv.FormatInt(now, 10), body)}, body: body, expected: http.StatusUnauthorized},
		{name: "V2 signed over a different timestamp", headers: map[string]string{webhookhandler.SignatureHeader: sign(strconv.FormatInt(now, 10), body), webhookhandler.TimestampHeader: strconv.FormatInt(now-1, 10)}, body: body, expected: http.StatusUnauthorized},
		{name: "uppercase hex", headers: map[string]string{webhookhandler.SignatureHeader: strings.ToUpper(sign(strconv.FormatInt(now, 10), body)), webhookhandler.TimestampHeader: strconv.FormatInt(now, 10)}, body: body, expected: http.StatusUnauthorized},
		{name: "a timestamp that is not an integer", headers: map[string]string{webhookhandler.SignatureHeader: sign("soon", body), webhookhandler.TimestampHeader: "soon"}, body: body, expected: http.StatusUnauthorized},
		{name: "no headers", body: body, expected: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, svc := receiver(t)
			code, out := post(t, srv, "kuma", tt.body, tt.headers)
			if code != tt.expected {
				t.Fatalf("status = %d %v, want %d", code, out, tt.expected)
			}
			list, err := svc.List(context.Background(), &alertmodel.ListRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if rows := map[bool]int{true: 1, false: 0}[code == http.StatusAccepted]; len(list.Alerts) != rows {
				t.Errorf("rows = %d, want %d (a refused delivery records nothing)", len(list.Alerts), rows)
			}
			if code == http.StatusAccepted && (out["status"] != "opened" || out["alert_id"] != float64(1)) {
				t.Errorf("body = %v, want opened alert 1", out)
			}
		})
	}
}

func TestSignMatchesSpec(t *testing.T) {
	if got := webhookhandler.Sign(secret, "1796000000", []byte(body)); got != sign("1796000000", body) {
		t.Errorf("Sign() = %s, want %s", got, sign("1796000000", body))
	}
}

func TestDeliveries(t *testing.T) {
	now := time.Now().Unix()
	resolved := `{"dedupe_key":"kuma:jellyfin","status":"resolved"}`
	type delivery struct {
		route    string
		body     string
		expected int
		status   string
	}
	tests := []struct {
		name   string
		input  []delivery
		rows   int
		count  int
		status alertmodel.Status
	}{
		{name: "two identical deliveries inside the window: one row, count 2", input: []delivery{
			{route: "kuma", body: body, expected: http.StatusAccepted, status: "opened"},
			{route: "kuma", body: body, expected: http.StatusAccepted, status: "incremented"},
		}, rows: 1, count: 2, status: alertmodel.StatusOpen},
		{name: "a recovery closes the row", input: []delivery{
			{route: "kuma", body: body, expected: http.StatusAccepted, status: "opened"},
			{route: "kuma", body: resolved, expected: http.StatusAccepted, status: "resolved"},
		}, rows: 1, count: 1, status: alertmodel.StatusResolved},
		{name: "a recovery with nothing open", input: []delivery{
			{route: "kuma", body: resolved, expected: http.StatusAccepted, status: "no_open_alert"},
		}},
		{name: "a repeat right after the recovery reopens the row", input: []delivery{
			{route: "kuma", body: body, expected: http.StatusAccepted, status: "opened"},
			{route: "kuma", body: resolved, expected: http.StatusAccepted, status: "resolved"},
			{route: "kuma", body: body, expected: http.StatusAccepted, status: "reopened"},
		}, rows: 1, count: 2, status: alertmodel.StatusOpen},
		{name: "malformed JSON", input: []delivery{{route: "kuma", body: `{"title":`, expected: http.StatusBadRequest}}},
		{name: "a JSON array", input: []delivery{{route: "kuma", body: `[]`, expected: http.StatusBadRequest}}},
		{name: "no dedupe key", input: []delivery{{route: "kuma", body: `{"title":"x"}`, expected: http.StatusBadRequest}}},
		{name: "an unknown status", input: []delivery{{route: "kuma", body: `{"title":"x","dedupe_key":"k","status":"snoozed"}`, expected: http.StatusBadRequest}}},
		{name: "an unknown route", input: []delivery{{route: "nope", body: body, expected: http.StatusNotFound}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, svc := receiver(t)
			for i, d := range tt.input {
				code, out := post(t, srv, d.route, d.body, signed(now, d.body))
				if code != d.expected {
					t.Fatalf("delivery %d: status %d %v, want %d", i, code, out, d.expected)
				}
				if d.status != "" && out["status"] != d.status {
					t.Errorf("delivery %d: %v, want status %s", i, out, d.status)
				}
			}
			list, err := svc.List(context.Background(), &alertmodel.ListRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Alerts) != tt.rows {
				t.Fatalf("rows = %d, want %d", len(list.Alerts), tt.rows)
			}
			if tt.rows == 1 {
				a := list.Alerts[0]
				if a.Count != tt.count || a.Status != tt.status || a.Source != "kuma" || a.Severity != "critical" {
					t.Errorf("alert = %+v, want count %d status %s source kuma", a, tt.count, tt.status)
				}
			}
		})
	}
}

func TestNew(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tests := []struct {
		name  string
		input []webhookhandler.Route
		ok    bool
	}{
		{name: "a signed route", input: []webhookhandler.Route{{Name: "kuma", Secret: secret}}, ok: true},
		{name: "no secret", input: []webhookhandler.Route{{Name: "kuma"}}},
		{name: "the V1 header", input: []webhookhandler.Route{{Name: "kuma", Secret: secret, Header: "x-webhook-signature"}}},
		{name: "a route twice", input: []webhookhandler.Route{{Name: "kuma", Secret: secret}, {Name: "kuma", Secret: secret}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := webhookhandler.New(tt.input, logger, alertservicetest.New(t, alertservice.Config{}))
			if (err == nil) != tt.ok {
				t.Errorf("New() error = %v, want ok %v", err, tt.ok)
			}
		})
	}
}
