// Check access limits and verify that HTML and JSON agree when evidence is missing.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/clickhouse"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

var clock = time.Date(2026, 12, 12, 14, 29, 0, 0, time.UTC)

type stores struct {
	calls                             atomic.Int32
	logsErr, heartbeatErr, metricsErr error
	quiet, misses, stale              bool
	appReason                         string
}

func (s *stores) Search(_ context.Context, q logsearch.Query) ([]logsearch.Event, error) {
	s.calls.Add(1)
	if q.EventID == "missing" {
		return nil, nil
	}
	code := 503
	return []logsearch.Event{{Project: q.Scope.Project(), Service: q.Service, EventID: "same", RequestID: "req-1",
		Status: &code, Reason: "test_fault", TS: q.End.Add(-time.Second), Deployment: q.Deployment}}, s.logsErr
}

func (s *stores) Examples(ctx context.Context, q logsearch.Query) ([]logsearch.Event, error) {
	rows, err := s.Search(ctx, q)
	if s.quiet || s.misses {
		rows = nil
	}
	return rows, err
}

func (s *stores) Heartbeat(_ context.Context, q logsearch.Query) (*time.Time, error) {
	beat := q.End.Add(-time.Second)
	if s.stale {
		beat = q.End.Add(-20 * time.Second)
	}
	return &beat, s.heartbeatErr
}

func (s *stores) Observe(_ context.Context, scope access.Scope, w incident.Window) (incident.Observations, error) {
	s.calls.Add(1)
	stamp := w.End.Add(-2 * time.Second)
	o := incident.Observations{Counters: incident.Counters{LastScrape: &stamp}, ExporterScrape: &stamp, ProbeTime: &stamp, ExporterOK: true, ProbeOK: true}
	o.Application = incident.Counters{LastScrape: &stamp, Redirects: 480, CountersReason: s.appReason}
	if s.misses {
		o.ClientErrors = 600
	} else if !s.quiet {
		o.Redirects = 480
		o.ServerErrors = 120
	}
	return o, s.metricsErr
}

func (s *stores) ErrorMinutes(ctx context.Context, scope access.Scope, w incident.Window) ([]incident.ErrorMinute, error) {
	s.calls.Add(1)
	if _, ok := ctx.Deadline(); !ok || w.Mode != "live" || !scope.Valid() {
		return nil, errors.New("unbounded history")
	}
	if s.quiet || scope.Project() == "beta" {
		return nil, s.metricsErr
	}
	return []incident.ErrorMinute{{End: w.End.Truncate(time.Minute), ServerErrors: 12}}, s.metricsErr
}

func newTestAPI(t *testing.T, f *stores) *Server {
	t.Helper()
	users, err := access.New("a-secret", "b-secret")
	if err != nil {
		t.Fatal(err)
	}
	api := New(users, f, incident.Service{Events: f, Counters: f}, f)
	api.clock = func() time.Time { return clock }
	return api
}

func get(h http.Handler, path, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	if user != "" {
		req.SetBasicAuth(user, user[:1]+"-secret")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

const path = "/v1/projects/alpha/incident?service=shortener"
const history = "&end=2026-12-12T14:28:00Z"

func TestTenantGatesEveryPath(t *testing.T) {
	f := new(stores)
	api := newTestAPI(t, f).Handler()
	for _, route := range []string{path, path + history, path[3:] + history,
		"/v1/projects/alpha/logs?service=shortener&deployment=blue",
		"/v1/projects/alpha/logs/same?service=bench"} {
		f.calls.Store(0)
		if w := get(api, route, ""); w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
			t.Fatalf("unauthenticated %s: %d", route, w.Code)
		}
		if w := get(api, route, "ben"); w.Code != 403 {
			t.Fatalf("forbidden %s: %d", route, w.Code)
		}
		if f.calls.Load() != 0 {
			t.Fatal("denied requests touched storage")
		}
		for user, project := range map[string]string{"alice": "alpha", "ben": "beta"} {
			w := get(api, strings.Replace(route, "alpha", project, 1), user)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, project) || !strings.Contains(body, "req-1") ||
				(project == "beta" && strings.Contains(body, "alpha")) || (project == "alpha" && strings.Contains(body, "beta")) {
				t.Fatalf("%s: %d, %s", route, w.Code, body)
			}
			if strings.Contains(body, "ZgotmplZ") {
				t.Fatal("template refused an unsafe value")
			}
		}
	}
}

func TestAuthenticationChallengePrecedesTenantCheck(t *testing.T) {
	f := new(stores)
	api := newTestAPI(t, f).Handler()
	for _, tt := range []struct {
		name, user, password string
		want                 int
	}{
		{"malformed header", "", "", 401},
		{"unknown user", "other", "a-secret", 401},
		{"wrong password", "alice", "b-secret", 401},
		{"invalid credentials for another project", "ben", "wrong", 401},
		{"authenticated nonmember", "ben", "b-secret", 403},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			if tt.user == "" {
				req.Header.Set("Authorization", "Basic malformed!")
			} else {
				req.SetBasicAuth(tt.user, tt.password)
			}
			w := httptest.NewRecorder()
			api.ServeHTTP(w, req)
			wantChallenge := ""
			if tt.want == 401 {
				wantChallenge = `Basic realm="Go Observability Engine"`
			}
			if w.Code != tt.want || w.Header().Get("WWW-Authenticate") != wantChallenge || f.calls.Load() != 0 {
				t.Errorf("status %d, challenge %q, store calls %d", w.Code, w.Header().Get("WWW-Authenticate"), f.calls.Load())
			}
		})
	}
}

func TestInvalidInputsNeverReachStores(t *testing.T) {
	f := new(stores)
	api := newTestAPI(t, f).Handler()
	search := "/v1/projects/alpha/logs?service=shortener"
	for _, url := range []string{path + "&service=shortener", path + "&project_id=beta", path + "&end=2026-12-12T14:28:51Z", path + "&end=2026-12-11T14:28:00Z", path + "&end=bad",
		path + "&bad=%zz", search + "&start=2026-12-12T14:00:00Z", search + "&end=2026-12-12T14:30:00Z", search + "&deployment=%27",
		search + "&start=2026-12-12T14:29:00Z", search + "&start=2026-12-12T14:29:01Z", "/v1/projects/alpha/logs?service=none"} {
		if w := get(api, url, "alice"); w.Code != 400 {
			t.Errorf("wanted 400 on %s, got %d", url, w.Code)
		}
	}
	if f.calls.Load() != 0 {
		t.Fatal("invalid input reached stores")
	}
}

func TestOneAnswerInBothFormats(t *testing.T) {
	for _, scenario := range []struct {
		name            string
		f               *stores
		status          int
		partial         bool
		headline, match string
	}{
		{"incident", &stores{}, 200, false, "Server errors observed", `"error_fraction":0.2`},
		{"quiet", &stores{quiet: true}, 200, false, "No requests observed", `"error_fraction":null`},
		{"misses", &stores{misses: true}, 200, false, "Client errors observed", `"client_errors":600`},
		{"expired", &stores{stale: true}, 200, true, "Partial evidence", `"state":"stale"`},
		{"examples timeout", &stores{logsErr: context.DeadlineExceeded}, 200, true, "Examples are unavailable", `"examples_reason":"timeout"`},
		{"heartbeat timeout", &stores{heartbeatErr: context.DeadlineExceeded}, 200, true, "req-1", `"last_heartbeat":null`},
		{"no metrics", &stores{metricsErr: errors.New("secret")}, 200, true, "5xx seen in logs · counters unavailable", `"total":null`},
		{"stale examples only", &stores{stale: true, metricsErr: errors.New("secret")}, 200, true, "5xx seen in logs · counters unavailable", `"state":"stale"`},
		{"stale empty logs only", &stores{stale: true, quiet: true, metricsErr: errors.New("secret")}, 503, true, "No usable evidence", `"state":"stale"`},
		{"offline", &stores{logsErr: errors.New("secret"), heartbeatErr: errors.New("secret"), metricsErr: errors.New("secret")}, 503, true, "No usable evidence", `"examples":null`},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			api := newTestAPI(t, scenario.f).Handler()
			w := get(api, path+history, "alice")
			var report incident.Report
			if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if w.Code != scenario.status || report.Partial != scenario.partial || report.Mode != "historical" ||
				!report.End.Equal(clock.Add(-time.Minute)) || !strings.Contains(w.Body.String(), scenario.match) ||
				strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if scenario.f.quiet && report.Logs.Examples == nil {
				t.Error("empty success must be []")
			}
			page := get(api, path[3:]+history, "alice")
			if page.Code != scenario.status || !strings.Contains(page.Body.String(), scenario.headline) ||
				strings.Contains(page.Body.String(), "secret") {
				t.Errorf("%d: %s", page.Code, page.Body.String())
			}
		})
	}
}

func TestLookupAndOperationalMetrics(t *testing.T) {
	f := new(stores)
	s := newTestAPI(t, f)
	api := s.Handler()
	if w := get(api, "/metrics", "alice"); w.Code != 404 {
		t.Fatal("operator endpoint exposed on customer listener")
	}
	lookup := "/v1/projects/alpha/logs/missing?service=bench&start=2026-12-12T14:28:59.999999Z"
	if w := get(api, lookup, "alice"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	for _, timeouts := range []struct{ examples, heartbeat error }{
		{context.DeadlineExceeded, nil},
		{nil, context.DeadlineExceeded},
		{context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		f.logsErr, f.heartbeatErr = timeouts.examples, timeouts.heartbeat
		if w := get(api, path, "alice"); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if w := get(api, "/v1/projects/alpha/logs?service=shortener", "alice"); w.Code != 503 {
		t.Fatal(w.Code)
	}
	w := httptest.NewRecorder()
	s.Metrics(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{"logapi_partial_responses_total 3", `logapi_store_timeouts_total{store="clickhouse"} 4`, `logapi_request_duration_seconds_count{route="search",status="503"} 1`} {
		if !strings.Contains(w.Body.String(), sample) {
			t.Errorf("missing %q", sample)
		}
	}
}

func TestConcurrencyLimitIsPerProject(t *testing.T) {
	f := new(stores)
	s := newTestAPI(t, f)
	api := s.Handler()
	for range 4 {
		s.gates["alpha"] <- struct{}{}
	}
	if got := get(api, path, "alice"); got.Code != 429 || f.calls.Load() != 0 {
		t.Fatal("fifth request should be shed")
	}
	if got := get(api, strings.Replace(path, "alpha", "beta", 1), "ben"); got.Code != 200 {
		t.Fatal("blocked unrelated project")
	}
}

func TestProjectErrorMinutes(t *testing.T) {
	f := new(stores)
	api := newTestAPI(t, f).Handler()
	const route = "/v1/projects/alpha/error-minutes"
	for _, test := range []struct {
		url, user string
		code      int
	}{
		{route, "", 401}, {route, "ben", 403}, {route + "?project_id=beta", "alice", 400}, {route + "?start=yesterday", "alice", 400},
	} {
		if w := get(api, test.url, test.user); w.Code != test.code || f.calls.Load() != 0 {
			t.Fatalf("history authorization or validation failed: %d", w.Code)
		}
	}
	for _, test := range []struct{ project, user, expected string }{
		{"alpha", "alice", `"minutes":[{"end":"2026-12-12T14:28:00Z","server_errors":12}]`},
		{"beta", "ben", `"minutes":[]`},
	} {
		w := get(api, strings.Replace(route, "alpha", test.project, 1), test.user)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, test.expected) || !strings.Contains(body, `"project_id":"`+test.project+`"`) || !strings.Contains(body, `"through":"2026-12-12T14:28:00Z"`) || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("history: %d %s", w.Code, body)
		}
	}
	if f.calls.Load() != 2 {
		t.Fatal("history must use one metrics read per project")
	}
	f.metricsErr = context.DeadlineExceeded
	if w := get(api, route, "alice"); w.Code != 503 || !strings.Contains(w.Body.String(), "history_unavailable") {
		t.Fatalf("unavailable history: %d", w.Code)
	}
	if w := get(api, path[3:], "alice"); w.Code != 200 || !strings.Contains(w.Body.String(), "Partial evidence") {
		t.Fatal("metrics failure lost the log evidence")
	}
}

func TestOnlyLivePagesPoll(t *testing.T) {
	api := newTestAPI(t, new(stores)).Handler()
	live := get(api, path[3:], "alice")
	replay := get(api, path[3:]+history, "alice")
	for _, fragment := range []string{"/assets/live.js", "Pause updates", "Pin this minute", "Minutes with 5xx errors"} {
		if !strings.Contains(live.Body.String(), fragment) || strings.Contains(replay.Body.String(), fragment) {
			t.Errorf("wrong page for %q", fragment)
		}
	}
	for _, fragment := range []string{"Back to live", "Reload this minute"} {
		if !strings.Contains(replay.Body.String(), fragment) || strings.Contains(live.Body.String(), fragment) {
			t.Errorf("wrong page for %q", fragment)
		}
	}
	for _, directive := range []string{"script-src 'self'", "connect-src 'self'"} {
		if !strings.Contains(live.Header().Get("Content-Security-Policy"), directive) || strings.Contains(replay.Header().Get("Content-Security-Policy"), directive) {
			t.Fatalf("unexpected scope for %q", directive)
		}
	}
	if js := get(api, "/assets/live.js", ""); js.Code != 200 || !strings.HasPrefix(js.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(js.Body.String(), "/error-minutes") {
		t.Fatal("missing dashboard script")
	}
}

func TestIndependentLogEvidenceWithoutMetrics(t *testing.T) {
	end := clock.Add(-incident.LiveDelay)
	for _, test := range []struct {
		name                               string
		failExamples, failHeartbeat, empty bool
		status                             int
		state, examples, message           string
	}{
		{"logged error", false, true, false, 200, "unavailable", `"examples":[{`, "5xx seen in logs"},
		{"heartbeat only", true, false, false, 200, "current", `"examples":null`, "Examples are unavailable"},
		{"empty examples only", false, true, true, 503, "unavailable", `"examples":[]`, "No matching 5xx records"},
		{"neither", true, true, false, 503, "unavailable", `"examples":null`, "Examples are unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query, _ := io.ReadAll(r.Body)
				beat := strings.Contains(string(query), "kind = 'heartbeat'")
				switch {
				case beat && test.failHeartbeat, !beat && test.failExamples:
					http.Error(w, "private failure details", http.StatusServiceUnavailable)
				case beat:
					fmt.Fprintf(w, `{"kind":"heartbeat","project_id":"alpha","service":"shortener","unix_ms":%d}`, end.UnixMilli()-1000)
				case !test.empty:
					fmt.Fprintf(w, `{"kind":"access","status":503,"project_id":"alpha","service":"shortener","event_id":"kept","unix_ms":%d}`, end.UnixMilli()-1000)
				}
			}))
			defer ch.Close()
			api := newTestAPI(t, &stores{metricsErr: context.DeadlineExceeded})
			api.incidents.Events = &clickhouse.Reader{URL: ch.URL, Client: ch.Client()}
			h := api.Handler()
			response := get(h, path, "alice")
			var report incident.Report
			if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			body := response.Body.String()
			if response.Code != test.status || !report.Partial || report.Logs.State != test.state ||
				(report.Logs.LastHeartbeat == nil) != test.failHeartbeat || (report.Logs.Reason == "read_failed") != test.failHeartbeat ||
				strings.Contains(body, `"examples_reason":"read_failed"`) != test.failExamples || !strings.Contains(body, test.examples) ||
				strings.Contains(body, "private failure details") {
				t.Errorf("unexpected incident %d %s", response.Code, body)
			}
			page := get(h, path[3:], "alice")
			if page.Code != test.status || !strings.Contains(page.Body.String(), test.message) {
				t.Errorf("got HTML status %d, expected %d and %q", page.Code, test.status, test.message)
			}
		})
	}
}

func TestSharedIncidentReportsAndHistory(t *testing.T) {
	stores := new(stores)
	api := newTestAPI(t, stores)
	h := api.Handler()
	legacy := get(h, path, "alice").Body.String()
	if strings.Contains(legacy, "application_metrics") || strings.Contains(legacy, "metrics_source") {
		t.Fatalf("shared fields in original report %s", legacy)
	}
	api.incidents.SharedWorkload = true
	for _, query := range []string{"", history} {
		body := get(h, path+query, "alice")
		var report incident.Report
		if err := json.Unmarshal(body.Body.Bytes(), &report); err != nil || body.Code != 200 || report.Partial ||
			report.MetricsSource != "edge" || report.ApplicationMetrics == nil || !strings.Contains(body.Body.String(), `"application_metrics"`) ||
			*report.Metrics.Total != 600 || *report.Metrics.ServerErrors != 120 || *report.ApplicationMetrics.Total != 480 ||
			*report.ApplicationMetrics.ServerErrors != 0 || *report.ApplicationMetrics.ErrorFraction != 0 {
			t.Fatalf("bad shared response %d %s", body.Code, body.Body.String())
		}
		html := get(h, path[3:]+query, "alice")
		for _, fragment := range []string{`data-source="edge"`, "Edge · 5xx error rate", "600 redirect attempts", "480 attempts handled",
			"Edge log heartbeat", "App logs have no heartbeat", "Injected at edge", "/v1/projects/alpha/logs?service=shortener-app",
			"Edge 5xx examples"} {
			if !strings.Contains(html.Body.String(), fragment) {
				t.Errorf("missing %q", fragment)
			}
		}
	}
	if w := get(h, "/v1/projects/alpha/error-minutes", "alice"); w.Code != 200 || !strings.Contains(w.Body.String(), `"metrics_source":"edge"`) {
		t.Fatal("missing history source")
	}
	stores.appReason = "coverage_gap"
	w := get(h, path, "alice")
	var report incident.Report
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || w.Code != 200 || !report.Partial ||
		report.ApplicationMetrics == nil || report.ApplicationMetrics.Total != nil || report.ApplicationMetrics.Reason != "coverage_gap" ||
		*report.Metrics.ServerErrors != 120 || report.Database.State != "passed" || len(report.Logs.Examples) != 1 {
		t.Fatalf("gap not preserved %s", w.Body.String())
	}
	html := get(h, path[3:], "alice").Body.String()
	if !strings.Contains(html, "Partial evidence") || !strings.Contains(html, "Count unknown · coverage gap") {
		t.Error("missing app data should stay visible")
	}
	stores.appReason = "timeout"
	get(h, path, "alice")
	stores.metricsErr = context.DeadlineExceeded
	get(h, path, "alice")
	if api.stats.metricsTimeouts != 2 {
		t.Errorf("got %d timeouts for two affected requests", api.stats.metricsTimeouts)
	}
}

func TestAppLogsUseProjectAndQueryGuards(t *testing.T) {
	stores := new(stores)
	api := newTestAPI(t, stores)
	h := api.Handler()
	const logs = "/v1/projects/alpha/logs?service=shortener-app"
	const lookup = "/v1/projects/alpha/logs/same?service=shortener-app"
	if got := get(h, logs, "alice"); got.Code != 400 {
		t.Error("app logs available without shared workload")
	}
	api.incidents.SharedWorkload = true
	for _, route := range []string{logs, lookup} {
		if got := get(h, route, "ben"); got.Code != 403 {
			t.Errorf("foreign read for %s", route)
		}
		if got := get(h, route+"&start=2026-12-12T14:00:00Z", "alice"); got.Code != 400 {
			t.Errorf("unbounded read for %s", route)
		}
	}
	if stores.calls.Load() != 0 {
		t.Fatal("denied requests reached storage")
	}
	for _, route := range []string{logs, lookup} {
		if got := get(h, route, "alice"); got.Code != 200 || !strings.Contains(got.Body.String(), `"service":"shortener-app"`) {
			t.Errorf("failed %s", route)
		}
	}
}
