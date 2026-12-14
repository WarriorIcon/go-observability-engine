// Check a PostgreSQL-only redirect and replay its container output through the platform.

package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

func TestStandalone(t *testing.T) {
	call := labCalls(t)
	const base = "http://standalone:8080"
	call("GET", base+"/healthz", "", "", 200)
	call("GET", base+"/readyz", "", "", 200)
	call("GET", base+"/", "", "", 404)
	call("POST", base+"/links", "", `{"destination":"https://other.test/"}`, 400)
	var link struct{ Code string }
	raw := call("POST", base+"/links", "", `{"destination":"https://example.com/private-path"}`, 201)
	if json.Unmarshal(raw, &link) != nil || link.Code == "" {
		t.Fatal("standalone link creation failed")
	}
	client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest("GET", base+"/r/"+link.Code+"?token=private-query", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Run-ID", "spoof")
	req.Header.Set("X-Request-ID", "spoof")
	req.Header.Set("X-Project-ID", "beta")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	id := resp.Header.Get("X-Event-ID")
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "https://example.com/private-path" ||
		!strings.HasPrefix(id, "live-access-") || strings.Contains(id, "spoof") {
		t.Fatal("unexpected redirect or caller-controlled identity")
	}
	if !strings.Contains(string(call("GET", base+"/metrics", "", "", 200)), "redirect_requests_total{status_class=\"3xx\"} 1\n") {
		t.Fatal("expected one redirect without a collector")
	}
	// Pass the client's observation to the separate replay check after the app stops.
	if err := os.WriteFile("/reports/standalone.id", []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
}

// The test launcher pipes the stopped container's stdout here. Only the launcher
// knows which project owns that container. The workload has no collector credentials.
func TestStandaloneDelivery(t *testing.T) {
	call := labCalls(t)
	expected, err := os.ReadFile("/reports/standalone.id")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
	if err != nil || len(raw) > 4096 {
		t.Fatal("expected one bounded log line")
	}
	var event logsearch.Event
	if json.Unmarshal(raw, &event) != nil || event.EventID != string(expected) || event.Kind != "access" ||
		event.Status == nil || *event.Status != 307 || event.Reason != "redirect" {
		t.Fatal("stdout did not match the observed redirect")
	}
	for _, forbidden := range []string{"project_id", "deployment_id", "replica_id", "private-path", "private-query", "spoof"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("unexpected %q in workload output", forbidden)
		}
	}
	// Scope at the collector using the Alpha listener, then check customer visibility.
	call("POST", "http://vector:8081/", "", string(raw), 200)
	lookup := "/logs/" + event.EventID + "?service=shortener"
	body := call("GET", apiBase+"alpha"+lookup, "alice", "", 200)
	var stored logsearch.Event
	if json.Unmarshal(body, &stored) != nil || stored.Project != "alpha" || stored.EventID != event.EventID ||
		stored.Status == nil || *stored.Status != 307 {
		t.Fatal("Alpha could not retrieve the captured event")
	}
	call("GET", apiBase+"beta"+lookup, "ben", "", 404)
}
