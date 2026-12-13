// Verify cold redirects without a collector and compare their IDs with new logs after startup.

package integration

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

func startupRedirect(t *testing.T, project, phase string) {
	t.Helper()
	call := labCalls(t)
	base := "http://url-shortener-" + project + ":8080"
	var link struct{ Code string }
	if json.Unmarshal(call("POST", base+"/links", "", `{"destination":"https://example.com/startup"}`, 201), &link) != nil || link.Code == "" {
		t.Fatal("could not create startup link")
	}
	client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest("GET", base+"/r/"+link.Code, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Run-ID", "startup")
	req.Header.Set("X-Request-ID", phase)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "https://example.com/startup" || resp.Header.Get("X-Event-ID") != telemetry.AccessID("startup", phase) {
		t.Fatalf("%s redirect failed during %s", project, phase)
	}
}

func TestColdStart(t *testing.T) {
	call := labCalls(t)
	d := drill{t, "", call}
	for _, project := range []string{"alpha", "beta"} {
		startupRedirect(t, project, "offline")
		// Wait until the batch attempt finishes before starting Vector.
		for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			m := d.senderMetrics(project)
			if m["telemetry_queue_depth"] == 0 && m["telemetry_batches_in_flight"] == 0 && m["telemetry_unknown_total"] > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s sender did not finish its offline attempt", project)
			}
		}
	}
}

func TestLoggingResumed(t *testing.T) {
	call := labCalls(t)
	started := time.Now()
	for project, user := range map[string]string{"alpha": "alice", "beta": "ben"} {
		// A listening Vector port alone cannot establish end-to-end readiness.
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
			var events []logsearch.Event
			body := call("GET", apiBase+project+"/logs?service=shortener", user, "", 0)
			if json.Unmarshal(body, &events) == nil && slices.ContainsFunc(events, func(e logsearch.Event) bool {
				return e.Project == project && e.Kind == "heartbeat" && e.TS.After(started)
			}) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s collector did not deliver a fresh heartbeat", project)
			}
		}
		startupRedirect(t, project, "online")
		lookup := apiBase + project + "/logs/"
		id := telemetry.AccessID("startup", "online")
		for deadline := time.Now().Add(12 * time.Second); ; time.Sleep(250 * time.Millisecond) {
			var event logsearch.Event
			body := call("GET", lookup+id+"?service=shortener", user, "", 0)
			if json.Unmarshal(body, &event) == nil && event.Project == project && event.EventID == id && event.Status != nil && *event.Status == 307 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s fresh redirect did not reach search", project)
			}
		}
		call("GET", lookup+telemetry.AccessID("startup", "offline")+"?service=shortener", user, "", 404)
	}
}
