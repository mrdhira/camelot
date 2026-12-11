// Package webhookhandler receives the homelab's alert webhooks on their own
// loopback listener: POST /webhooks/{route}, each delivery signed with the
// route's secret (V2: HMAC-SHA256 of "<unix-seconds>.<raw body>", bare
// lowercase hex), recorded in the alert ledger.
package webhookhandler

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wigata-Intech/w-tools/httpx"
	"github.com/Wigata-Intech/w-tools/httpx/middleware"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
)

// The signature headers.
const (
	TimestampHeader       = "X-Webhook-Timestamp"
	SignatureHeader       = "X-Webhook-Signature-V2"
	LegacySignatureHeader = "X-Webhook-Signature"
)

// MaxSkew is how far a delivery's timestamp may be from the receiver's clock.
const MaxSkew = 300 * time.Second

// maxBody bounds one delivery.
const maxBody = 1 << 20

// Route is one webhook route and its secret.
type Route struct {
	// Name is the path segment: POST /webhooks/{Name}.
	Name string
	// Secret signs the deliveries; never logged.
	Secret []byte
	// Header carries the signature; empty means SignatureHeader.
	Header string
}

// Handler receives the deliveries.
type Handler struct {
	logger   *slog.Logger
	routes   map[string]Route
	alertSvc alertservice.Service
}

// New returns the handler; it refuses a route without a secret or signed with the V1 header.
func New(routes []Route, logger *slog.Logger, alertSvc alertservice.Service) (*Handler, error) {
	h := &Handler{logger: logger, routes: map[string]Route{}, alertSvc: alertSvc}
	for _, r := range routes {
		if r.Header == "" {
			r.Header = SignatureHeader
		}
		switch {
		case r.Name == "":
			return nil, errors.New("webhook route: empty name")
		case len(r.Secret) == 0:
			return nil, fmt.Errorf("webhook route %q: no secret", r.Name)
		case strings.EqualFold(r.Header, LegacySignatureHeader):
			return nil, fmt.Errorf("webhook route %q: %s (V1) is refused", r.Name, LegacySignatureHeader)
		}
		if _, dup := h.routes[r.Name]; dup {
			return nil, fmt.Errorf("webhook route %q twice", r.Name)
		}
		h.routes[r.Name] = r
	}
	return h, nil
}

// NewServer returns the receiver's HTTP server on addr: recovery, request
// IDs, access logs and a body limit; errors are JSON problems.
func NewServer(addr string, logger *slog.Logger) *httpx.Server {
	s := httpx.New(httpx.Config{
		Addr:         addr,
		WriteTimeout: 30 * time.Second,
		ErrorWriter: func(w http.ResponseWriter, _ *http.Request, status int, msg string) {
			httpx.Error(w, status, msg)
		},
	})
	s.Use(
		middleware.Recover(middleware.RecoverConfig{Log: logger}),
		middleware.RequestID(middleware.RequestIDConfig{}),
		middleware.Logger(middleware.LoggerConfig{Log: logger}),
		middleware.BodyLimit(middleware.BodyLimitConfig{Max: maxBody}),
	)
	return s
}

// Routes registers the receiver on s.
func (h *Handler) Routes(s *httpx.Server) {
	s.Post("/webhooks/{route}", h.receive)
}

// Payload is a delivery's body: one firing or recovered condition.
type Payload struct {
	// Source defaults to the route's name.
	Source    string `json:"source"`
	Service   string `json:"service"`
	Severity  string `json:"severity"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	DedupeKey string `json:"dedupe_key"`
	// Status is firing (the default) or resolved.
	Status string `json:"status"`
}

// Response is the answer to an accepted delivery.
type Response struct {
	Status  string `json:"status"`
	AlertID int64  `json:"alert_id"`
}

// receive is POST /webhooks/{route}.
func (h *Handler) receive(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routes[r.PathValue("route")]
	if !ok {
		httpx.Error(w, http.StatusNotFound, "no such webhook route")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpx.Error(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the body is over %d bytes", maxBody))
			return
		}
		httpx.Error(w, http.StatusBadRequest, "the body could not be read")
		return
	}
	if !Verify(route.Secret, r.Header.Get(route.Header), r.Header.Get(TimestampHeader), body, time.Now()) {
		h.logger.WarnContext(r.Context(), "webhook signature refused", "route", route.Name,
			"has_signature", r.Header.Get(route.Header) != "", "has_timestamp", r.Header.Get(TimestampHeader) != "", "has_v1_only", r.Header.Get(LegacySignatureHeader) != "" && r.Header.Get(route.Header) == "")
		httpx.Error(w, http.StatusUnauthorized, "signature refused: send "+route.Header+" (hex HMAC-SHA256 of \"<unix-seconds>.<body>\") and "+TimestampHeader+" within 300 s")
		return
	}
	var p Payload
	if err := json.Unmarshal(body, &p); err != nil {
		httpx.Error(w, http.StatusBadRequest, "the body is not a JSON object: "+err.Error())
		return
	}
	source := strings.TrimSpace(p.Source)
	if source == "" {
		source = route.Name
	}
	actor := "webhook:" + route.Name
	switch strings.ToLower(strings.TrimSpace(p.Status)) {
	case "", "firing":
		resp, err := h.alertSvc.OpenOrIncrement(r.Context(), &alertmodel.OpenRequest{Source: source, Service: p.Service, Severity: p.Severity, Title: p.Title,
			Message: p.Message, DedupeKey: p.DedupeKey, Actor: actor})
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, Response{Status: resp.Outcome, AlertID: resp.Alert.ID})
	case "resolved":
		resp, err := h.alertSvc.Resolve(r.Context(), &alertmodel.ResolveRequest{DedupeKey: p.DedupeKey, Actor: actor})
		if errors.Is(err, alertmodel.ErrNotFound) {
			httpx.JSON(w, http.StatusAccepted, Response{Status: alertmodel.OutcomeNoOpenAlert})
			return
		}
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, Response{Status: alertmodel.OutcomeResolved, AlertID: resp.Closed[0].ID})
	default:
		httpx.Error(w, http.StatusBadRequest, fmt.Sprintf("status %q (firing or resolved)", p.Status))
	}
}

// refuse answers a service error: 400 for a payload the ledger refuses, else a logged 500.
func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, alertmodel.ErrInvalid) {
		httpx.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	h.logger.ErrorContext(r.Context(), "webhook failed", "error", err)
	httpx.Error(w, http.StatusInternalServerError, "the alert could not be recorded")
}

// Sign returns the V2 signature of body at ts: bare lowercase hex HMAC-SHA256 of "<ts>.<body>".
func Sign(secret []byte, ts string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify reports whether signature is body's V2 signature at ts and ts is
// within MaxSkew of now. It computes the MAC and every check before deciding,
// so the time taken does not tell which check failed.
func Verify(secret []byte, signature, ts string, body []byte, now time.Time) bool {
	expected := Sign(secret, ts, body)
	match := boolInt(hmac.Equal([]byte(signature), []byte(expected)))
	sec, err := strconv.ParseInt(ts, 10, 64)
	parsed := subtle.ConstantTimeEq(boolInt(err == nil && ts != ""), 1)
	skew := now.Unix() - sec
	fresh := subtle.ConstantTimeEq(boolInt(skew <= int64(MaxSkew/time.Second) && skew >= -int64(MaxSkew/time.Second)), 1)
	present := subtle.ConstantTimeEq(boolInt(signature != ""), 1)
	return subtle.ConstantTimeEq(match, 1)&parsed&fresh&present == 1
}

// boolInt is 1 for true, 0 for false.
func boolInt(b bool) int32 {
	if b {
		return 1
	}
	return 0
}
