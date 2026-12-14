// Check listener boundaries, redirect identity, edge faults and failure attribution.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

const validAppID = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

func testGateway(t *testing.T, app http.HandlerFunc, logs io.Writer) gateway {
	t.Helper()
	upstream := httptest.NewServer(app)
	t.Cleanup(upstream.Close)
	origin, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	g := gateway{upstream: origin, project: "alpha", token: "synthetic-test-token", sender: telemetry.NewStdout(logs)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := g.sender.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return g
}

func perform(h http.Handler, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("X-Demo-Token", token)
	r.Header.Set("X-Run-ID", "demo-123")
	r.Header.Set("X-Request-ID", "req-0042")
	r.Header.Set("X-Project-ID", "beta")
	r.Header.Set("X-Edge-Event-ID", "spoof")
	r.Header.Set("X-Event-ID", "spoof")
	r.Header.Set("Authorization", "Bearer fake")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestBrowserRoutes(t *testing.T) {
	var requests atomic.Int32
	const body = `{"url":"https://www.google.com/"}`
	g := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/links" {
			raw, err := io.ReadAll(r.Body)
			if err != nil || string(raw) != body || r.Header.Get("Content-Type") != "application/json" {
				t.Error("link request was changed")
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		if r.URL.Path == "/readyz" {
			w.WriteHeader(503)
		}
	}, io.Discard)
	web := g.browser()
	for _, path := range []string{"/", "/static/app.css", "/static/app.js", "/ui-config"} {
		if w := perform(web, "GET", path, ""); w.Code != 200 {
			t.Errorf("GET %s returned %d", path, w.Code)
		}
	}
	for origin, want := range map[string]int{"http://other.test": 403, "http://example.com": 201} {
		req := httptest.NewRequest("POST", "http://example.com/links", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		web.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("origin %q got %d, want %d", origin, w.Code, want)
		}
	}
	for _, path := range []string{"/metrics", "/app-metrics", "/readyz", "/healthz", "/livez", "/static/private", "/other"} {
		if w := perform(web, "GET", path, ""); w.Code != 404 {
			t.Errorf("unexpected browser route %s returned %d", path, w.Code)
		}
	}
	internal := g.internal()
	if perform(internal, "GET", "/healthz", "").Code != 200 || perform(internal, "GET", "/readyz", "").Code != 503 {
		t.Error("database readiness and edge liveness must be independent")
	}
	if perform(web, "HEAD", "/r/abc", "").Code != 405 || requests.Load() != 6 {
		t.Errorf("unexpected request reached upstream, got %d calls", requests.Load())
	}
}

func TestRedirectIdentityAndFaultBoundary(t *testing.T) {
	const location = "https://example.com/private%20path?q=destination#page"
	var logs bytes.Buffer
	var requests atomic.Int32
	g := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		for _, key := range []string{"X-Demo-Token", "X-Run-ID", "X-Project-ID", "X-Edge-Event-ID", "X-Event-ID", "Authorization"} {
			if r.Header.Get(key) != "" {
				t.Errorf("upstream saw %s", key)
			}
		}
		id := r.Header.Get("X-Request-ID")
		if id == "" || id == "req-0042" || (r.URL.Path == "/r/trial" && id != "demo-123.req-0042") ||
			(r.URL.Path == "/r/browser" && strings.Contains(id, "req-0042")) {
			t.Errorf("wrong correlation ID %q for %s", id, r.URL.Path)
		}
		w.Header().Set("X-Event-ID", validAppID)
		w.Header().Set("X-Edge-Event-ID", "forged-by-upstream")
		switch r.URL.Path {
		case "/r/__fault":
			w.WriteHeader(404)
		case "/r/unavailable":
			w.WriteHeader(503)
		default:
			w.Header().Set("Location", location)
			w.WriteHeader(307)
		}
	}, &logs)

	beta, disabled := g, g
	beta.project = "beta"
	disabled.token = ""
	cases := []struct {
		h           http.Handler
		code, token string
		status      int
		reason      string
	}{
		{g.internal(), "trial", g.token, 307, "redirect"},
		{g.internal(), "trial", g.token, 307, "redirect"},
		{g.browser(), "browser", g.token, 307, "redirect"},
		{g.internal(), "__fault", g.token, 503, "test_fault"},
		{g.internal(), "__fault", "invalid", 404, "not_found"},
		{g.browser(), "__fault", g.token, 404, "not_found"},
		{beta.internal(), "__fault", g.token, 404, "not_found"},
		{disabled.internal(), "__fault", "", 404, "not_found"},
		{g.internal(), "unavailable", g.token, 503, "upstream_5xx"},
	}
	seen := map[string]bool{}
	ids := make([]string, len(cases))
	for i, c := range cases {
		w := perform(c.h, "GET", "/r/"+c.code+"?token=secret-query", c.token)
		id := w.Header().Get("X-Edge-Event-ID")
		if seen[id] || id == "" || len(w.Header().Values("X-Edge-Event-ID")) != 1 || id == "forged-by-upstream" || id == "spoof" {
			t.Errorf("bad edge ID for case %d", i)
		}
		seen[id] = true
		ids[i] = id
		appID := w.Header().Get("X-Event-ID")
		if w.Code != c.status || (c.reason == "test_fault" && appID != "") || (c.reason != "test_fault" && appID != validAppID) {
			t.Errorf("case %d returned %d and app ID %q", i, w.Code, appID)
		}
		if c.status == 307 && w.Header().Get("Location") != location {
			t.Error("redirect location was changed")
		}
		if c.code == "browser" && !strings.HasPrefix(id, "live-access-") {
			t.Error("browser supplied its own run ID")
		}
	}
	if requests.Load() != int32(len(cases)-1) {
		t.Error("the injected fault must not reach the app")
	}
	metrics := perform(g.internal(), "GET", "/metrics", "").Body.String()
	for _, want := range []string{`redirect_requests_total{status_class="3xx"} 3`, `redirect_requests_total{status_class="4xx"} 4`, `redirect_requests_total{status_class="5xx"} 2`} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	if err := g.sender.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"secret-query", "private%20path", g.token, "spoof"} {
		if strings.Contains(logs.String(), text) {
			t.Error("sensitive request data appeared in edge logs")
		}
	}
	decoder := json.NewDecoder(&logs)
	for i, c := range cases {
		var row struct {
			ID      string `json:"event_id"`
			App     string `json:"app_event_id"`
			Request string `json:"request_id"`
			Reason  string `json:"reason"`
			Status  int    `json:"status"`
		}
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(ids[i], "demo-123-access-") {
			if row.Request != "demo-123.req-0042" {
				t.Errorf("wrong trusted correlation ID for case %d", i)
			}
		} else if row.Request == "" || row.Request != strings.TrimPrefix(ids[i], "live-access-") {
			t.Errorf("untrusted request controlled correlation ID for case %d", i)
		}
		if row.ID != ids[i] || row.Status != c.status || row.Reason != c.reason ||
			(row.App == validAppID) != (c.reason != "test_fault") {
			t.Errorf("incorrect attribution for %d: %+v", i, row)
		}
	}
	if decoder.More() {
		t.Error("unrelated edge records appeared")
	}
}

func TestTransportFailure(t *testing.T) {
	var logs bytes.Buffer
	g := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}, &logs)
	w := perform(g.internal(), "GET", "/r/fail", g.token)
	if w.Code != 502 || w.Header().Get("X-Event-ID") != "" || w.Header().Get("X-Edge-Event-ID") == "" {
		t.Fatal("transport failure was attributed to the app")
	}
	if err := g.sender.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `"reason":"proxy_error"`) {
		t.Error("missing transport failure evidence")
	}
}

func TestPrivateAppMetrics(t *testing.T) {
	const payload = "url_shortener_http_requests_total 17\n"
	var upstreamCalls atomic.Int32
	g := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Method != "GET" || r.RequestURI != "/metrics" || r.ContentLength != 0 {
			t.Error("client changed the fixed upstream scrape")
		}
		for _, key := range []string{"Authorization", "X-Demo-Token", "Cookie", "Content-Type"} {
			if r.Header.Get(key) != "" {
				t.Errorf("client header %s appeared in app scrape", key)
			}
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		io.WriteString(w, payload)
	}, io.Discard)
	mux := g.internal()
	r := httptest.NewRequest("GET", "/app-metrics?target=other", strings.NewReader("untrusted"))
	r.Header.Set("Authorization", "Bearer fake")
	r.Header.Set("X-Demo-Token", g.token)
	r.Header.Set("Cookie", "session=example")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != payload || w.Header().Get("Content-Type") != "text/plain; version=0.0.4" {
		t.Fatal("did not relay the app scrape")
	}
	for _, method := range []string{"HEAD", "POST"} {
		if perform(mux, method, "/app-metrics", "").Code != 405 {
			t.Errorf("accepted %s at scrape endpoint", method)
		}
	}
	if perform(g.browser(), "GET", "/app-metrics", g.token).Code != 404 || upstreamCalls.Load() != 1 {
		t.Fatal("unintended request reached app metrics")
	}
}

func TestInvalidAppEventID(t *testing.T) {
	for _, values := range [][]string{
		nil, {"malformed"}, {strings.Repeat("A", 25)}, {strings.Repeat("B", 65)},
		{strings.Repeat("9", 26)}, {strings.ToLower(validAppID)}, {validAppID, validAppID},
		{validAppID + ", " + validAppID},
	} {
		var logs bytes.Buffer
		g := testGateway(t, func(w http.ResponseWriter, _ *http.Request) {
			for _, id := range values {
				w.Header().Add("X-Event-ID", id)
			}
			w.WriteHeader(307)
		}, &logs)
		w := perform(g.internal(), "GET", "/r/trial", g.token)
		if w.Code != 307 || len(w.Header().Values("X-Event-ID")) != 0 || w.Header().Get("X-Edge-Event-ID") == "" {
			t.Errorf("unexpected response for app IDs %q", values)
		}
		if err := g.sender.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		var event struct {
			AppID string `json:"app_event_id"`
		}
		if err := json.Unmarshal(logs.Bytes(), &event); err != nil || event.AppID != "" {
			t.Errorf("invalid app IDs %q leaked into evidence", values)
		}
	}
}

type abortBeforeHeaders struct{ http.ResponseWriter }

func (abortBeforeHeaders) WriteHeader(int) { panic(http.ErrAbortHandler) }

func TestInterruptedProxyResponse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed bool
	}{{"before headers", false}, {"truncated upstream body", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			g := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Event-ID", validAppID)
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(503)
				io.WriteString(w, "short")
			}, &logs)
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if !tc.committed {
				w = abortBeforeHeaders{rec}
			}
			// ReverseProxy aborts a failed body copy only under a server context.
			ctx := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{})
			r := httptest.NewRequestWithContext(ctx, "GET", "/r/trial", nil)
			func() {
				defer func() {
					if p := recover(); p != http.ErrAbortHandler {
						t.Fatalf("expected the original HTTP abort, got %v", p)
					}
				}()
				g.browser().ServeHTTP(w, r)
			}()
			if err := g.sender.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			metrics := perform(g.internal(), "GET", "/metrics", "").Body.String()
			if !tc.committed {
				if logs.Len() != 0 || !strings.Contains(metrics, `redirect_requests_total{status_class="5xx"} 0`) {
					t.Fatal("recorded a response before headers were committed")
				}
				return
			}
			var row struct {
				ID     string `json:"event_id"`
				App    string `json:"app_event_id"`
				Status int    `json:"status"`
				Reason string `json:"reason"`
			}
			if json.Unmarshal(logs.Bytes(), &row) != nil || row.Status != 503 || row.App != validAppID ||
				row.ID != rec.Header().Get("X-Edge-Event-ID") || row.Reason != "response_interrupted" ||
				!strings.Contains(metrics, `redirect_requests_total{status_class="5xx"} 1`) {
				t.Fatal("missing committed status or event IDs for interrupted response")
			}
		})
	}
}
