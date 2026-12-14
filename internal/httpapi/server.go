// Package httpapi authorizes project requests and serves log searches and incident reports.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/dashboard"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

type LogSearcher interface {
	Search(context.Context, logsearch.Query) ([]logsearch.Event, error)
}

// ErrorHistory locates minutes to investigate independently of the live report.
type ErrorHistory interface {
	ErrorMinutes(context.Context, access.Scope, incident.Window) ([]incident.ErrorMinute, error)
}

type Server struct {
	history   ErrorHistory
	accounts  *access.Accounts
	logs      LogSearcher
	incidents incident.Service
	clock     func() time.Time
	gates     map[string]chan struct{}
	stats     statistics
}

func New(accounts *access.Accounts, logs LogSearcher, service incident.Service, history ErrorHistory) *Server {
	return &Server{accounts: accounts, logs: logs, incidents: service, history: history, clock: time.Now,
		gates: map[string]chan struct{}{"alpha": make(chan struct{}, 4), "beta": make(chan struct{}, 4)},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /assets/live.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(dashboard.LiveJS))
	})
	mux.HandleFunc("GET /v1/projects/{project}/error-minutes", s.secure("history", s.errorMinutes))
	mux.HandleFunc("GET /projects/{project}/incident", s.secure("html", s.summary))
	mux.HandleFunc("GET /v1/projects/{project}/incident", s.secure("incident", s.summary))
	mux.HandleFunc("GET /v1/projects/{project}/logs", s.secure("search", s.search))
	mux.HandleFunc("GET /v1/projects/{project}/logs/{id}", s.secure("lookup", s.search))
	return mux
}

type request struct {
	scope access.Scope
	now   time.Time
	route string
}

type endpoint func(http.ResponseWriter, *http.Request, request) int

func (s *Server) authorize(r *http.Request) (access.Scope, error) {
	user, password, ok := r.BasicAuth()
	if !ok {
		return access.Scope{}, access.ErrUnauthorized
	}
	return s.accounts.Authorize(user, password, r.PathValue("project"))
}

func (s *Server) secure(route string, next endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		began := time.Now()
		now := s.clock().UTC()
		code := http.StatusInternalServerError
		defer func() { s.stats.observe(route, code, time.Since(began)) }()
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		scope, err := s.authorize(r)
		if err != nil {
			if errors.Is(err, access.ErrForbidden) {
				code = fail(w, http.StatusForbidden, "forbidden")
				return
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="Go Observability Engine"`)
			code = fail(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		gate := s.gates[scope.Project()]
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			log.Printf("request rejected project=%s route=%s reason=concurrency_limit", scope.Project(), route)
			w.Header().Set("Retry-After", "1")
			code = fail(w, 429, "concurrency_limit")
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), began.Add(1500*time.Millisecond))
		defer cancel()
		code = next(w, r.WithContext(ctx), request{scope, now, route})
	}
}

// Reject repeated parameters and malformed escapes instead of accepting a partial parse.
func params(r *http.Request, names ...string) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	allowed := map[string]bool{}
	for _, key := range names {
		allowed[key] = true
	}
	for key, values := range q {
		if !allowed[key] || len(values) != 1 || values[0] == "" {
			return nil, false
		}
	}
	return q, true
}

func parseInstant(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, err
	}
	t = t.UTC()
	return &t, nil
}

func (s *Server) summary(w http.ResponseWriter, r *http.Request, req request) int {
	q, ok := params(r, "service", "end")
	if !ok || (q.Get("service") != "" && q.Get("service") != "shortener") {
		return fail(w, 400, "invalid_query")
	}
	end, err := parseInstant(q.Get("end"))
	if err != nil {
		return fail(w, 400, "invalid_end")
	}
	window, err := incident.Select(req.now, end)
	if err != nil {
		return fail(w, 400, "invalid_end")
	}
	report := s.incidents.Investigate(r.Context(), req.scope, window)
	s.stats.evidence(report)
	status := http.StatusOK
	if !report.HasEvidence() {
		status = http.StatusServiceUnavailable
	}
	if req.route == "html" {
		var page bytes.Buffer
		if err := dashboard.Render(&page, report); err != nil {
			return fail(w, 500, "render_failed")
		}
		if report.Mode == "live" {
			w.Header().Set("Content-Security-Policy", w.Header().Get("Content-Security-Policy")+"; script-src 'self'; connect-src 'self'")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = page.WriteTo(w)
		return status
	}
	return respond(w, status, report)
}

// Keep a failed history lookup independent of the one-minute report.
func (s *Server) errorMinutes(w http.ResponseWriter, r *http.Request, req request) int {
	if _, ok := params(r); !ok {
		return fail(w, 400, "invalid_query")
	}
	window, err := incident.Select(req.now, nil)
	if err != nil {
		return fail(w, 500, "invalid_window")
	}
	ctx, cancel := context.WithTimeout(r.Context(), incident.ReadTimeout)
	defer cancel()
	minutes, err := s.history.ErrorMinutes(ctx, req.scope, window)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.stats.timeout("victoriametrics")
		}
		return fail(w, 503, "history_unavailable")
	}
	if minutes == nil {
		minutes = []incident.ErrorMinute{}
	}
	source := ""
	if s.incidents.SharedWorkload {
		source = "edge"
	}
	return respond(w, 200, struct {
		Project       string                 `json:"project_id"`
		MetricsSource string                 `json:"metrics_source,omitempty"`
		Through       time.Time              `json:"through"`
		Minutes       []incident.ErrorMinute `json:"minutes"`
	}{req.scope.Project(), source, window.End.Truncate(time.Minute), minutes})
}

func (s *Server) search(w http.ResponseWriter, r *http.Request, req request) int {
	q, ok := params(r, "service", "deployment", "start", "end")
	if !ok || (req.route == "lookup" && q.Has("deployment")) {
		return fail(w, 400, "invalid_query")
	}
	end, err := parseInstant(q.Get("end"))
	if err != nil {
		return fail(w, 400, "invalid_end")
	}
	if end == nil {
		end = &req.now
	}
	if end.After(req.now) || end.Before(req.now.Add(-incident.History)) {
		return fail(w, 400, "invalid_end")
	}
	start, err := parseInstant(q.Get("start"))
	if err != nil {
		return fail(w, 400, "invalid_start")
	}
	if start == nil {
		v := end.Add(-15 * time.Minute)
		start = &v
	}
	filter := logsearch.Query{Scope: req.scope, Service: q.Get("service"), Start: *start, End: *end,
		Deployment: q.Get("deployment"), EventID: r.PathValue("id")}
	if err := filter.Validate(); err != nil || (filter.Service == "shortener-app" && !s.incidents.SharedWorkload) {
		return fail(w, 400, "invalid_query")
	}
	ctx, cancel := context.WithTimeout(r.Context(), incident.ReadTimeout)
	defer cancel()
	rows, err := s.logs.Search(ctx, filter)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.stats.timeout("clickhouse")
			return fail(w, 503, "timeout")
		}
		return fail(w, 503, "read_failed")
	}
	if filter.EventID != "" {
		if len(rows) == 0 {
			return fail(w, 404, "event_not_found")
		}
		return respond(w, 200, rows[0])
	}
	if rows == nil {
		rows = []logsearch.Event{}
	}
	return respond(w, 200, rows)
}

func fail(w http.ResponseWriter, code int, reason string) int {
	return respond(w, code, map[string]string{"error": reason})
}
func respond(w http.ResponseWriter, code int, v any) int {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
	return code
}
