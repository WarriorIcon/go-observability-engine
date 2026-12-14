// Exercise the shared shortener through its edge with PostgreSQL or Vector offline.

package integration

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

const (
	alphaWeb          = "http://url-shortener-alpha:8081"
	betaWeb           = "http://url-shortener-beta:8081"
	alphaPrivate      = "http://url-shortener-alpha:8080"
	betaPrivate       = "http://url-shortener-beta:8080"
	sharedDestination = "https://example.com/shared%20link?check=1"
)

func sharedCalls(t *testing.T) func(string, string, string, string, int) []byte {
	t.Helper()
	if os.Getenv("SHARED_WORKLOAD") != "1" {
		t.Skip("requires the shared shortener stack")
	}
	return labCalls(t) // Also requires LAB_CHECK.
}

func sharedPath(t *testing.T, web string) string {
	t.Helper()
	call := sharedCalls(t)
	raw := call("POST", web+"/links", "", `{"url":"`+sharedDestination+`"}`, 201)
	var link struct {
		Code string
		URL  string
		Path string `json:"redirect_path"`
	}
	if json.Unmarshal(raw, &link) != nil || link.Code == "" || link.URL != sharedDestination || link.Path != "/r/"+url.PathEscape(link.Code) {
		t.Fatal("unexpected shared link response")
	}
	return link.Path
}

// Read the response at the edge. Never visit the destination or send a token there.
func sharedRedirect(t *testing.T, address string, headers http.Header, want int, injected bool) http.Header {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), "GET", address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("redirect at %s returned %d, want %d", req.URL.Host, resp.StatusCode, want)
	}
	h := resp.Header
	edge, app := h.Get("X-Edge-Event-ID"), h.Get("X-Event-ID")
	if edge == "" || len(h.Values("X-Edge-Event-ID")) != 1 {
		t.Fatal("expected one edge event ID")
	}
	if injected {
		if len(h.Values("X-Event-ID")) != 0 {
			t.Fatal("edge-only fault returned an app event ID")
		}
	} else if app == "" || edge == app || len(h.Values("X-Event-ID")) != 1 {
		t.Fatal("forwarded request needs a distinct app event ID")
	}
	if want == 307 && (h.Get("Location") != sharedDestination || h.Get("X-Lookup-Source") != "postgres") {
		t.Fatal("expected the original destination from PostgreSQL")
	}
	return h
}

func TestSharedSmoke(t *testing.T) {
	call := sharedCalls(t)
	token := os.Getenv("DEMO_TOKEN")
	if token == "" {
		t.Fatal("shared check needs DEMO_TOKEN")
	}
	for _, web := range []string{alphaWeb, betaWeb} {
		for _, path := range []string{"/", "/static/app.js", "/static/app.css", "/ui-config"} {
			call("GET", web+path, "", "", 200)
		}
		for _, path := range []string{"/metrics", "/app-metrics", "/healthz", "/readyz", "/livez"} {
			call("GET", web+path, "", "", 404)
		}
		sharedRedirect(t, web+sharedPath(t, web), nil, 307, false)
	}
	for _, private := range []string{alphaPrivate, betaPrivate} {
		call("GET", private+"/readyz", "", "", 200)
		if !strings.Contains(string(call("GET", private+"/app-metrics", "", "", 200)), "url_shortener_http_requests_total") {
			t.Fatal("private app scrape did not reach the upstream metrics endpoint")
		}
		if !strings.Contains(string(call("GET", private+"/metrics", "", "", 200)), "redirect_requests_total") {
			t.Fatal("missing edge counters")
		}
	}
	call("GET", apiBase+"alpha/incident", "", "", 401)
	call("GET", apiBase+"beta/logs?service=shortener", "alice", "", 403)
	call("GET", "http://logapi:8080/projects/alpha/incident", "ben", "", 403)

	// Only the private Alpha listener may inject faults, even with the correct token.
	run := "smoke-" + rand.Text()
	headers := make(http.Header)
	headers.Set("X-Demo-Token", token)
	headers.Set("X-Run-ID", run)
	headers.Set("X-Request-ID", "spoof.browser")
	h := sharedRedirect(t, alphaWeb+"/r/__fault", headers, 404, false)
	if !strings.HasPrefix(h.Get("X-Edge-Event-ID"), "live-access-") || strings.Contains(h.Get("X-Request-ID"), "spoof.browser") {
		t.Fatal("browser caller controlled the request identity")
	}
	sharedRedirect(t, alphaPrivate+"/r/__fault", nil, 404, false)
	sharedRedirect(t, betaPrivate+"/r/__fault", headers, 404, false)

	// Mirror a single five-request demo cycle without relying on a clock or a scrape.
	path := sharedPath(t, alphaPrivate)
	seen := make(map[string]bool)
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("req-%04d", i)
		headers.Set("X-Request-ID", id)
		target, want := path, 307
		if i == 5 {
			target, want = "/r/__fault", 503
		}
		h := sharedRedirect(t, alphaPrivate+target, headers, want, i == 5)
		if !strings.HasPrefix(h.Get("X-Edge-Event-ID"), run+"-access-") {
			t.Fatal("edge did not recognize the authenticated run")
		}
		if i != 5 && h.Get("X-Request-ID") != run+"."+id {
			t.Fatal("app did not receive the authenticated correlation ID")
		}
		for _, name := range []string{"X-Edge-Event-ID", "X-Event-ID"} {
			if value := h.Get(name); value != "" {
				if seen[value] {
					t.Fatalf("repeated %s in demo cycle", name)
				}
				seen[value] = true
			}
		}
	}
}

// The launcher stops only postgres-alpha. A well-formed code forces a real lookup.
func TestSharedDatabaseDown(t *testing.T) {
	call := sharedCalls(t)
	call("GET", alphaPrivate+"/healthz", "", "", 200)
	call("GET", alphaPrivate+"/readyz", "", "", 503)
	h := sharedRedirect(t, alphaWeb+"/r/AbCdEf012345", nil, 503, false)
	edge, app := h.Get("X-Edge-Event-ID"), h.Get("X-Event-ID")
	// Poll physical IDs before testing the customer API. A heartbeat alone proves neither row arrived.
	until := time.Now().Add(12 * time.Second)
	for {
		rows := benchSQL(t, `SELECT uniqExact(event_id) FROM lab.events
WHERE project_id='alpha' AND event_id IN ({edge:String}, {app:String})`,
			url.Values{"edge": {edge}, "app": {app}})
		if strings.TrimSpace(string(rows)) == "2" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("missing edge or app log for the real database failure")
		}
		time.Sleep(250 * time.Millisecond)
	}
	var correlation string
	for _, want := range []struct{ service, id, reason, link string }{
		{"shortener", edge, "upstream_5xx", app},
		{"shortener-app", app, "db_lookup_failed", ""},
	} {
		path := apiBase + "alpha/logs/" + want.id + "?service=" + want.service
		call("GET", path, "ben", "", 403)
		var event logsearch.Event
		if json.Unmarshal(call("GET", path, "alice", "", 200), &event) != nil ||
			event.Project != "alpha" || event.Service != want.service || event.EventID != want.id ||
			event.Status == nil || *event.Status != 503 || event.Reason != want.reason || event.AppEventID != want.link {
			t.Fatalf("%s: database failure was attributed incorrectly", want.service)
		}
		if event.RequestID == "" || (correlation != "" && correlation != event.RequestID) {
			t.Fatal("the same request must be identifiable on both hops")
		}
		correlation = event.RequestID
	}
	call("GET", betaPrivate+"/readyz", "", "", 200)
	sharedRedirect(t, betaWeb+sharedPath(t, betaWeb), nil, 307, false)
	waitSharedProbe(t, "failed")
}

func TestSharedDatabaseRecovered(t *testing.T) {
	call := sharedCalls(t)
	call("GET", alphaPrivate+"/readyz", "", "", 200)
	sharedRedirect(t, alphaWeb+sharedPath(t, alphaWeb), nil, 307, false)
	waitSharedProbe(t, "passed")
}

// Wait for the independent five-second probe, scrape and ten-second live offset.
func waitSharedProbe(t *testing.T, state string) {
	t.Helper()
	call := sharedCalls(t)
	until := time.Now().Add(40 * time.Second)
	for {
		var alpha, beta incident.Report
		for _, target := range []struct {
			project, user string
			report        *incident.Report
		}{
			{"alpha", "alice", &alpha}, {"beta", "ben", &beta},
		} {
			body := call("GET", apiBase+target.project+"/incident?service=shortener", target.user, "", 200)
			if err := json.Unmarshal(body, target.report); err != nil {
				t.Fatal(err)
			}
		}
		if beta.Database.State != "passed" {
			t.Fatal("Beta database probe was affected by the Alpha outage")
		}
		if alpha.Database.State == state {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("Alpha database probe: got %s, want %s", alpha.Database.State, state)
		}
		time.Sleep(time.Second)
	}
}

// The launcher stops only Vector. IDs prove the request passed both handlers,
// not that the corresponding output reached storage.
func TestSharedCollectorDown(t *testing.T) {
	call := sharedCalls(t)
	call("GET", alphaPrivate+"/readyz", "", "", 200)
	sharedRedirect(t, alphaWeb+sharedPath(t, alphaWeb), nil, 307, false)
}
