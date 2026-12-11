// Package jobshandler serves the homelab ledger as JSON on the web
// server: the alerts, the container updates, and resolving an alert.
package jobshandler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/Wigata-Intech/w-tools/httpx"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
)

// DefaultActor is who a resolve that names no actor is recorded as.
const DefaultActor = "api"

// maxBody bounds a resolve request.
const maxBody = 16 << 10

// Handler serves the JSON endpoints.
type Handler struct {
	logger   *slog.Logger
	alertSvc alertservice.Service
}

// New returns the handler.
func New(logger *slog.Logger, alertSvc alertservice.Service) *Handler {
	return &Handler{logger: logger, alertSvc: alertSvc}
}

// Routes registers the endpoints on s.
func (h *Handler) Routes(s *httpx.Server) {
	s.Get("/api/homelab/alerts", h.alerts)
	s.Get("/api/homelab/updates", h.updates)
	s.Post("/api/homelab/alerts/resolve", h.resolve)
}

// alerts is GET /api/homelab/alerts?status=&source=&limit=.
func (h *Handler) alerts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "limit "+strconv.Quote(raw)+" is not a number (1 to "+strconv.Itoa(alertmodel.MaxListLimit)+")")
			return
		}
		limit = n
	}
	resp, err := h.alertSvc.List(r.Context(), &alertmodel.ListRequest{Status: q.Get("status"), Source: q.Get("source"), Limit: limit})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// updates is GET /api/homelab/updates.
func (h *Handler) updates(w http.ResponseWriter, r *http.Request) {
	updates, err := h.alertSvc.Updates(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updates": updates})
}

// resolve is POST /api/homelab/alerts/resolve with {"dedupe_key"} or {"id"}, and an optional "actor".
func (h *Handler) resolve(w http.ResponseWriter, r *http.Request) {
	var req alertmodel.ResolveRequest
	if err := httpx.Bind(r, &req, httpx.MaxBody(maxBody)); err != nil {
		httpx.Error(w, http.StatusBadRequest, "the body is not a JSON object with dedupe_key or id: "+err.Error())
		return
	}
	if req.Actor == "" {
		req.Actor = DefaultActor
	}
	resp, err := h.alertSvc.Resolve(r.Context(), &req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// fail answers a service error: a refusal with its status, anything else a logged 500.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, alertmodel.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, err.Error())
	case errors.Is(err, alertmodel.ErrInvalid):
		httpx.Error(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, alertmodel.ErrStale):
		httpx.Error(w, http.StatusConflict, err.Error())
	default:
		h.logger.ErrorContext(r.Context(), "homelab request failed", "error", err)
		httpx.Error(w, http.StatusInternalServerError, "the request failed; the details are in the server log")
	}
}

// writeJSON writes v, never cached.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, status, v)
}
