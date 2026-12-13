// Check the local browser experience, redirect telemetry and isolation from workload controls.

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

func TestBrowserShortener(t *testing.T) {
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer sink.Close()
	sender, err := telemetry.NewSender(telemetry.Identity{ProjectID: "alpha", DeploymentID: "blue", ReplicaID: "first"}, sink.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := sender.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	app := shortener{store: &testStore{t: t, destination: "https://www.google.com/"}, sender: sender, faults: true}
	const dashboard = "http://127.0.0.1:18080"
	web := app.browserRoutes("alpha", dashboard)
	check := func(handler http.Handler, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Run-ID", "forged")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Errorf("%s %s: got %d, want %d", method, path, rec.Code, status)
		}
		return rec
	}
	for _, project := range []string{"alpha", "beta"} {
		handler := app.browserRoutes(project, dashboard)
		home := check(handler, "GET", "/", "", 200)
		for _, want := range []string{
			"<form", "Create short link", "Project " + project,
			`value="https://www.google.com/"`, "public HTTPS URL",
			dashboard + "/projects/" + project + "/incident?service=shortener",
		} {
			if !strings.Contains(home.Body.String(), want) {
				t.Errorf("missing %q on %s page", want, project)
			}
		}
	}
	check(web, "GET", "/metrics", "", 404)
	check(web, "GET", "/readyz", "", 404)
	check(web, "GET", "/r/__fault", "", 404)
	check(web, "POST", "/links", `{"destination":"https://other.test/"}`, 400)
	link := check(web, "POST", "/links", `{"destination":"https://www.google.com/"}`, 201)
	if !strings.Contains(link.Body.String(), `"code":"private-code"`) {
		t.Error("no short code returned")
	}
	redirect := check(web, "GET", "/r/private-code", "", 307)
	if redirect.Header().Get("Location") != "https://www.google.com/" || !strings.HasPrefix(redirect.Header().Get("X-Event-ID"), "live-access-") {
		t.Error("wrong redirect or untrusted event ID")
	}
	metrics := check(app.routes(), "GET", "/metrics", "", 200)
	if !strings.Contains(metrics.Body.String(), `redirect_requests_total{status_class="3xx"} 1`) {
		t.Error("browser redirect missing from internal counters")
	}
	check(app.routes(), "GET", "/r/__fault", "", 503)
	cross := httptest.NewRequest("POST", "/links", strings.NewReader(`{"destination":"https://www.google.com/"}`))
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	blocked := httptest.NewRecorder()
	web.ServeHTTP(blocked, cross)
	if blocked.Code != 403 {
		t.Errorf("cross-site creation returned %d", blocked.Code)
	}
}
