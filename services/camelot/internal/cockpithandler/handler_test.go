package cockpithandler_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice/alertservicetest"
	"github.com/mrdhira/camelot/services/camelot/internal/cockpithandler"
	"github.com/mrdhira/camelot/services/camelot/internal/commentmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/insightservice"
	"github.com/mrdhira/camelot/services/camelot/internal/searchservice"
	"github.com/mrdhira/camelot/services/camelot/internal/taskmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/taskservice/taskservicetest"
	"github.com/mrdhira/camelot/services/camelot/src/app"
)

// site is the full handler on the harness's services.
type site struct {
	h   *taskservicetest.Harness
	srv http.Handler
}

func newSite(t *testing.T) *site {
	t.Helper()
	h := taskservicetest.New(t)
	h.Seed(t)
	folder := filepath.Join(h.Vault, "tasks", "DITA-001-seed")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "PLAN.md"), []byte("# Plan\n\n<script>alert(1)</script>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Vault, "tasks", "secret.md"), []byte("outside the folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	folderName := "tasks/DITA-001-seed"
	if _, err := h.Tasks.Update(context.Background(), &taskmodel.UpdateRequest{ID: "DITA-001", Folder: &folderName, Actor: "dita"}); err != nil {
		t.Fatal(err)
	}
	alerts := alertservicetest.New(t, alertservice.Config{})
	if _, err := alerts.OpenOrIncrement(context.Background(), &alertmodel.OpenRequest{Source: "uptime-kuma", Severity: "critical", Title: "Jellyfin is down",
		Message: "<script>alert(2)</script>", DedupeKey: "kuma:jellyfin", Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := cockpithandler.NewServer("127.0.0.1:7700", []string{"127.0.0.1:7700", "camelot.localhost"}, logger)
	cockpithandler.New(cockpithandler.Config{DocRoots: []string{taskservicetest.DocRoot}}, logger, h.Tasks, h.Docs,
		insightservice.New(h.Tasks, h.Docs), h.Feed, searchservice.New(h.Tasks, h.Docs), h.Comments, alerts).Routes(srv)
	return &site{h: h, srv: srv}
}

// do sends a request; form values make it a same-origin form POST.
func (s *site) do(t *testing.T, method, path string, form url.Values, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:7700"+path, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.srv.ServeHTTP(w, r)
	return w
}

func TestPages(t *testing.T) {
	s := newSite(t)
	tests := []struct {
		name     string
		path     string
		status   int
		contains string
	}{
		{name: "cockpit leads with what's new", path: "/", status: http.StatusOK, contains: `id="whats-new"`},
		{name: "cockpit has the decision inbox", path: "/", status: http.StatusOK, contains: "Waiting for your decision"},
		{name: "every page has the unread count and the change stamp", path: "/board", status: http.StatusOK, contains: `data-stamp="c`},
		{name: "board filtered to a stage", path: "/board?status=backlog", status: http.StatusOK, contains: "Showing cards in Backlog"},
		{name: "board filtered to blocked cards", path: "/board?blocked=1", status: http.StatusOK, contains: "Showing blocked cards"},
		{name: "a card's side panel is a fragment", path: "/tasks/DITA-001/panel", status: http.StatusOK, contains: `data-panel-card="DITA-001"`},
		{name: "the change stamp", path: "/changes/stamp", status: http.StatusOK, contains: "c"},
		{name: "search finds a card by title", path: "/search?q=seed", status: http.StatusOK, contains: `"id":"DITA-001"`},
		{name: "search finds a document by its text", path: "/search?q=product", status: http.StatusOK, contains: `"id":"PRD001"`},
		{name: "a document has its table of contents", path: "/docs/PRD001", status: http.StatusOK, contains: "On this page"},
		{name: "board", path: "/board", status: http.StatusOK, contains: `data-card="DITA-001"`},
		{name: "board filtered to milestones", path: "/board?type=milestone", status: http.StatusOK, contains: `data-card="M1"`},
		{name: "insights", path: "/insights", status: http.StatusOK, contains: "Throughput per week"},
		{name: "documents", path: "/docs", status: http.StatusOK, contains: "PRD001"},
		{name: "a document rendered", path: "/docs/PRD001", status: http.StatusOK, contains: "<table>"},
		{name: "a card", path: "/tasks/DITA-001", status: http.StatusOK, contains: "Seed card"},
		{name: "a card folder file, raw HTML omitted", path: "/tasks/DITA-001/files/PLAN.md", status: http.StatusOK, contains: "<h1 id=\"plan\">Plan</h1>"},
		{name: "the create form", path: "/tasks/new", status: http.StatusOK, contains: `name="prefix"`},
		{name: "data quality", path: "/check", status: http.StatusOK, contains: "Data quality"},
		{name: "the design book", path: "/design", status: http.StatusOK, contains: `data-tone="you"`},
		{name: "a card's stage is a meaning tag", path: "/tasks/DITA-001", status: http.StatusOK, contains: `data-tone="neutral"`},
		{name: "the side panel shows the stage as a tag", path: "/tasks/DITA-001/panel", status: http.StatusOK, contains: `data-tone="neutral"`},
		{name: "a document's status is a meaning tag", path: "/docs/PRD001", status: http.StatusOK, contains: `data-tone="neutral"`},
		{name: "an unknown type filter", path: "/board?type=story", status: http.StatusBadRequest, contains: "invalid type"},
		{name: "a missing card", path: "/tasks/NOPE-1", status: http.StatusNotFound, contains: "card not found"},
		{name: "a missing document", path: "/docs/PRD404", status: http.StatusNotFound, contains: "document not found"},
		{name: "a file outside the card folder", path: "/tasks/DITA-001/files/..%2Fsecret.md", status: http.StatusNotFound, contains: "no such file"},
		{name: "an unknown page", path: "/nope", status: http.StatusNotFound, contains: "There is no page here."},
		{name: "health", path: "/healthz", status: http.StatusOK, contains: "ok"},
		{name: "homelab: an open incident as a card", path: "/homelab", status: http.StatusOK, contains: `data-alert="1"`},
		{name: "homelab: the summary header", path: "/homelab", status: http.StatusOK, contains: "Active alerts by source"},
		{name: "homelab: severity is a meaning tag", path: "/homelab", status: http.StatusOK, contains: `data-tone="danger"`},
		{name: "homelab: the message is escaped", path: "/homelab", status: http.StatusOK, contains: "&lt;script&gt;alert(2)"},
		{name: "homelab: in the navigation", path: "/", status: http.StatusOK, contains: `href="/homelab"`},
		{name: "homelab: a status view", path: "/homelab?status=resolved", status: http.StatusOK, contains: "Showing Resolved alerts"},
		{name: "homelab: an unknown status", path: "/homelab?status=closed", status: http.StatusUnprocessableEntity, contains: "open, acked, resolved or aged_out"},
		{name: "homelab: container updates", path: "/homelab/updates", status: http.StatusOK, contains: "No container updates in the ledger"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := s.do(t, http.MethodGet, tt.path, nil, nil)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d", w.Code, tt.status)
			}
			body := w.Body.String()
			if !strings.Contains(body, tt.contains) {
				t.Errorf("body lacks %q", tt.contains)
			}
			if strings.Contains(body, "<script>alert") {
				t.Errorf("raw HTML from Markdown reached the page")
			}
			if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
				t.Errorf("Content-Security-Policy = %q", csp)
			}
			if w.Header().Get("Cache-Control") != "no-store" && tt.status == http.StatusOK {
				t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestHosts(t *testing.T) {
	s := newSite(t)
	tests := []struct {
		name     string
		host     string
		expected int
	}{
		{name: "the listen address", host: "127.0.0.1:7700", expected: http.StatusOK},
		{name: "the proxy's name, any case", host: "Camelot.Localhost", expected: http.StatusOK},
		{name: "a rebound DNS name", host: "evil.example:7700", expected: http.StatusMisdirectedRequest},
		{name: "the right name on another port", host: "camelot.localhost:8080", expected: http.StatusMisdirectedRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Host = tt.host
			w := httptest.NewRecorder()
			s.srv.ServeHTTP(w, r)
			if w.Code != tt.expected {
				t.Errorf("status = %d, want %d", w.Code, tt.expected)
			}
			if tt.expected != http.StatusOK && strings.Contains(w.Body.String(), "Seed card") {
				t.Errorf("a refused host saw the cards")
			}
		})
	}
}

func TestWrites(t *testing.T) {
	type expected struct {
		status   int
		location string
		contains string
		check    func(t *testing.T, s *site)
	}
	statusOf := func(id string) func(t *testing.T, s *site) taskmodel.Status {
		return func(t *testing.T, s *site) taskmodel.Status {
			got, err := s.h.Tasks.Get(context.Background(), &taskmodel.GetRequest{ID: id})
			if err != nil {
				t.Fatal(err)
			}
			return got.Card.Status
		}
	}
	tests := []struct {
		name     string
		path     string
		form     func(s *site) url.Values
		header   map[string]string
		expected expected
	}{
		{
			name: "create with a prefix, recorded as dhira",
			path: "/tasks",
			form: func(*site) url.Values {
				return url.Values{"prefix": {"DITA"}, "title": {"From the UI"}, "type": {"bug"}, "status": {"todo"}, "docs": {"PRD001"}}
			},
			expected: expected{status: http.StatusSeeOther, location: "/tasks/DITA-002", check: func(t *testing.T, s *site) {
				got, err := s.h.Tasks.Get(context.Background(), &taskmodel.GetRequest{ID: "DITA-002"})
				if err != nil || got.Events[0].Actor != cockpithandler.Actor || got.Card.Type != taskmodel.TypeBug {
					t.Errorf("created card = %+v, %v", got, err)
				}
			}},
		},
		{
			name:     "create refused: the form comes back with the reason",
			path:     "/tasks",
			form:     func(*site) url.Values { return url.Values{"prefix": {"DITA"}, "title": {""}} },
			expected: expected{status: http.StatusUnprocessableEntity, contains: "a title is one line"},
		},
		{
			name: "move from the board returns to the board",
			path: "/tasks/DITA-001/move",
			form: func(s *site) url.Values {
				got, _ := s.h.Tasks.Get(context.Background(), &taskmodel.GetRequest{ID: "DITA-001"})
				return url.Values{"status": {"plan"}, "updated_at": {app.ISO(got.Card.UpdatedAt)}, "return": {"board"}}
			},
			header: map[string]string{"Referer": "http://127.0.0.1:7700/board?q=seed"},
			expected: expected{status: http.StatusSeeOther, location: "/board?q=seed", check: func(t *testing.T, s *site) {
				if got := statusOf("DITA-001")(t, s); got != taskmodel.StatusPlan {
					t.Errorf("status = %s, want plan", got)
				}
			}},
		},
		{
			name: "a comment on a card, recorded as dhira, back to it on the card",
			path: "/tasks/DITA-001/comments",
			form: func(*site) url.Values { return url.Values{"body": {"Split the plan."}} },
			expected: expected{status: http.StatusSeeOther, location: "/tasks/DITA-001#camelot-comment-1", check: func(t *testing.T, s *site) {
				got, err := s.h.Comments.Thread(context.Background(), &commentmodel.ListRequest{Kind: "card", TargetID: "DITA-001"})
				if err != nil || len(got.Comments) != 1 || got.Comments[0].Actor != "dhira" || !got.AwaitsReply {
					t.Errorf("thread = %+v, %v", got, err)
				}
			}},
		},
		{
			name:     "a comment from the board's side panel goes back to the board",
			path:     "/tasks/DITA-001/comments",
			form:     func(*site) url.Values { return url.Values{"body": {"From the panel."}} },
			header:   map[string]string{"Referer": "http://127.0.0.1:7700/board"},
			expected: expected{status: http.StatusSeeOther, location: "/board"},
		},
		{
			name:     "an empty comment is refused on the card's page",
			path:     "/tasks/DITA-001/comments",
			form:     func(*site) url.Values { return url.Values{"body": {"  "}} },
			expected: expected{status: http.StatusUnprocessableEntity, contains: "the comment is empty"},
		},
		{
			name:     "a comment on a missing card",
			path:     "/tasks/DITA-404/comments",
			form:     func(*site) url.Values { return url.Values{"body": {"x"}} },
			expected: expected{status: http.StatusNotFound, contains: "card not found"},
		},
		{
			name:     "a comment on a document section",
			path:     "/docs/PRD001/comments",
			form:     func(*site) url.Values { return url.Values{"body": {"Which clicks?"}, "section": {"goals"}} },
			expected: expected{status: http.StatusSeeOther, location: "/docs/PRD001#camelot-comment-1"},
		},
		{
			name:     "a section that is not a heading names the headings",
			path:     "/docs/PRD001/comments",
			form:     func(*site) url.Values { return url.Values{"body": {"x"}, "section": {"nope"}} },
			expected: expected{status: http.StatusUnprocessableEntity, contains: "headings: goals"},
		},
		{
			name: "resolve a comment",
			path: "/comments/1/resolve",
			form: func(s *site) url.Values {
				if _, err := s.h.Comments.Add(context.Background(), &commentmodel.AddRequest{Kind: "card", TargetID: "DITA-001", Body: "x", Actor: "go-engineer"}); err != nil {
					t.Fatal(err)
				}
				return url.Values{}
			},
			expected: expected{status: http.StatusSeeOther, location: "/tasks/DITA-001#camelot-comment-1", check: func(t *testing.T, s *site) {
				got, _ := s.h.Comments.Thread(context.Background(), &commentmodel.ListRequest{Kind: "card", TargetID: "DITA-001"})
				if got.Open != 0 || got.Comments[0].ResolvedBy != "dhira" {
					t.Errorf("thread after resolve = %+v", got.Comments[0])
				}
			}},
		},
		{
			name:     "resolve a missing comment",
			path:     "/comments/99/resolve",
			form:     func(*site) url.Values { return url.Values{} },
			expected: expected{status: http.StatusNotFound, contains: "comment not found"},
		},
		{
			name:     "resolve a comment ID that is not a number",
			path:     "/comments/x/resolve",
			form:     func(*site) url.Values { return url.Values{} },
			expected: expected{status: http.StatusNotFound, contains: "No such comment"},
		},
		{
			name: "a Referer from another host never becomes the redirect",
			path: "/tasks/DITA-001/move",
			form: func(s *site) url.Values {
				got, _ := s.h.Tasks.Get(context.Background(), &taskmodel.GetRequest{ID: "DITA-001"})
				return url.Values{"status": {"todo"}, "updated_at": {app.ISO(got.Card.UpdatedAt)}, "return": {"board"}}
			},
			header:   map[string]string{"Referer": "http://evil.example/board?x=1"},
			expected: expected{status: http.StatusSeeOther, location: "/board"},
		},
		{
			name: "a stale move is refused with the reason",
			path: "/tasks/DITA-001/move",
			form: func(*site) url.Values {
				return url.Values{"status": {"wip"}, "updated_at": {app.ISO(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))}}
			},
			expected: expected{status: http.StatusConflict, contains: "changed since it was read", check: func(t *testing.T, s *site) {
				if got := statusOf("DITA-001")(t, s); got != taskmodel.StatusBacklog {
					t.Errorf("status = %s, want unchanged backlog", got)
				}
			}},
		},
		{
			name:     "a cross-origin post is refused",
			path:     "/tasks/DITA-001/move",
			form:     func(*site) url.Values { return url.Values{"status": {"done"}} },
			header:   map[string]string{"Sec-Fetch-Site": "cross-site"},
			expected: expected{status: http.StatusForbidden},
		},
		{
			name: "deleting a milestone with cards is refused",
			path: "/tasks/M1/delete",
			form: func(*site) url.Values { return url.Values{"note": {"test"}} },
			expected: expected{status: http.StatusUnprocessableEntity, contains: "unlink them first", check: func(t *testing.T, s *site) {
				if got := statusOf("M1")(t, s); got != taskmodel.StatusBacklog {
					t.Errorf("M1 changed: %s", got)
				}
			}},
		},
		{
			name:     "a document status from the review form",
			path:     "/docs/PRD001/status",
			form:     func(*site) url.Values { return url.Values{"status": {"in-review"}} },
			expected: expected{status: http.StatusSeeOther, location: "/docs/PRD001"},
		},
		{
			name: "an answer from the cockpit records the decision and returns there",
			path: "/tasks/DITA-001/answer",
			form: func(s *site) url.Values {
				q := "Pick A or B?"
				if _, err := s.h.Tasks.Update(context.Background(), &taskmodel.UpdateRequest{ID: "DITA-001", Waiting: &q, Options: &[]string{"A", "B"}, Actor: "dita"}); err != nil {
					t.Fatal(err)
				}
				return url.Values{"answer": {"B"}}
			},
			header: map[string]string{"Referer": "http://127.0.0.1:7700/"},
			expected: expected{status: http.StatusSeeOther, location: "/", check: func(t *testing.T, s *site) {
				got, err := s.h.Tasks.Get(context.Background(), &taskmodel.GetRequest{ID: "DITA-001"})
				if err != nil || got.Card.Waiting != "" || got.Events[0].Field != taskmodel.FieldDecision || got.Events[0].ToValue != "B" || got.Events[0].Actor != cockpithandler.Actor {
					t.Errorf("after the answer: %+v, %v", got.Events[0], err)
				}
			}},
		},
		{
			name:     "an answer where nothing waits comes back with the reason",
			path:     "/tasks/DITA-001/answer",
			form:     func(*site) url.Values { return url.Values{"custom": {"yes"}} },
			expected: expected{status: http.StatusUnprocessableEntity, contains: "no question waits"},
		},
		{
			name: "mark all seen empties the feed",
			path: "/feed/seen",
			form: func(s *site) url.Values {
				stamp, err := s.h.Feed.Stamp(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return url.Values{"stamp": {stamp.String()}}
			},
			expected: expected{status: http.StatusSeeOther, location: "/", check: func(t *testing.T, s *site) {
				feed, err := s.h.Feed.Feed(context.Background())
				if err != nil || len(feed.Items) != 0 {
					t.Errorf("feed after mark seen = %d items, %v", len(feed.Items), err)
				}
			}},
		},
		{
			name:     "an unknown document status",
			path:     "/docs/PRD001/status",
			form:     func(*site) url.Values { return url.Values{"status": {"done"}} },
			expected: expected{status: http.StatusUnprocessableEntity, contains: "allowed: draft"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSite(t)
			w := s.do(t, http.MethodPost, tt.path, tt.form(s), tt.header)
			if w.Code != tt.expected.status {
				t.Fatalf("status = %d, want %d; body %.300s", w.Code, tt.expected.status, w.Body.String())
			}
			if tt.expected.location != "" && w.Header().Get("Location") != tt.expected.location {
				t.Errorf("Location = %q, want %q", w.Header().Get("Location"), tt.expected.location)
			}
			if tt.expected.contains != "" && !strings.Contains(w.Body.String(), tt.expected.contains) {
				t.Errorf("body lacks %q", tt.expected.contains)
			}
			if tt.expected.check != nil {
				tt.expected.check(t, s)
			}
		})
	}
}
