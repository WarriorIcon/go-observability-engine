// Check readiness, denied reads and duplicate handling across both projects on the running stack.

// Package integration exercises the service contracts on a Compose network.
package integration

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

func labCalls(t *testing.T) func(string, string, string, string, int) []byte {
	t.Helper()
	if os.Getenv("LAB_CHECK") != "1" {
		t.Skip("requires the Compose check container")
	}
	client := http.Client{Timeout: 2500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(method, address, user, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, address, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if user != "" {
			req.SetBasicAuth(user, os.Getenv(strings.ToUpper(user)+"_PASSWORD"))
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			t.Fatal(err)
		}
		if status != 0 && resp.StatusCode != status {
			t.Fatalf("%s %s: got %d, want %d: %.320s", method, address, resp.StatusCode, status, b)
		}
		return b
	}
}

const apiBase = "http://logapi:8080/v1/projects/"

var latestStart = flag.String("latest-start", "", "latest shortener start in this Compose project")

// TestReady waits for actual coverage instead of assuming healthy containers
// already have a full minute of data.
func TestReady(t *testing.T) {
	call := labCalls(t)
	end := time.Now().Add(125 * time.Second)
	started, err := time.Parse(time.RFC3339Nano, *latestStart)
	if err != nil {
		t.Fatalf("cannot determine newest running shortener: %v", err)
	}
	if remaining := time.Until(started.Add(75*time.Second + incident.LiveDelay)); remaining > 0 {
		if remaining > 90*time.Second {
			t.Fatal("Docker clock is ahead of the test client")
		}
		t.Logf("collecting a full post-start baseline (%s)", remaining.Round(time.Second))
		time.Sleep(remaining)
	}
	for _, p := range []struct{ project, user string }{{"alpha", "alice"}, {"beta", "ben"}} {
		for i := 0; ; i++ {
			b := call("GET", apiBase+p.project+"/incident", p.user, "", 0)
			var r incident.Report
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if r.Project == p.project && !r.Partial && r.Database.State == "passed" && r.Metrics.Total != nil && r.Logs.State == "current" {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("missing telemetry: %.900s", b)
			}
			if i%5 == 0 {
				t.Logf("waiting for %s: counters=%s/%s logs=%s/%s probe=%s/%s", p.project, r.Metrics.State, r.Metrics.Reason, r.Logs.State, r.Logs.Reason, r.Database.State, r.Database.Reason)
			}
			time.Sleep(3 * time.Second)
		}
	}
}

func TestSmoke(t *testing.T) {
	call := labCalls(t)
	for _, service := range []string{"url-shortener-alpha", "url-shortener-beta"} {
		call("GET", "http://"+service+":8080/readyz", "", "", 200)
	}
	call("GET", apiBase+"alpha/incident", "", "", 401)
	call("GET", apiBase+"beta/logs?service=shortener", "alice", "", 403)
	call("GET", "http://logapi:8080/projects/alpha/incident", "ben", "", 403)
	call("GET", apiBase+"alpha/incident?end=2099-01-01T00:00:00Z", "alice", "", 400)
	call("GET", "http://logapi:8080/metrics", "", "", 404)
	call("GET", "http://logapi:9090/metrics", "", "", 200)
	call("GET", "http://url-shortener-alpha:8080/r/no-such-link", "", "", 404)
	call("POST", "http://url-shortener-alpha:8080/links", "", `{"destination":"https://untrusted.invalid/"}`, 400)
	call("GET", "http://url-shortener-alpha:8080/r/__fault", "", "", 503)
	id := fmt.Sprintf("collision-%d", time.Now().UnixNano())
	for i, project := range []string{"alpha", "beta"} {
		// Forge the opposite project's label on the correct trusted input.
		forged := []string{"beta", "alpha"}[i]
		event := fmt.Sprintf(`{"ts":%q,"project_id":%q,"service":"fake","kind":"access","run_id":"scope","request_id":"same","event_id":%q,"status":307,"reason":"redirect","deployment_id":"scope","replica_id":%q}`, time.Now().UTC().Format(time.RFC3339Nano), forged, id, project)
		call("POST", fmt.Sprintf("http://vector:%d", 8081+i), "", event+"\n"+event+"\n", 200)
	}
	for i, project := range []string{"alpha", "beta"} {
		user := []string{"alice", "ben"}[i]
		base := apiBase + project
		lookup := base + "/logs/" + id + "?service=shortener"
		b := call("GET", lookup, user, "", 200)
		var e logsearch.Event
		if err := json.Unmarshal(b, &e); err != nil || e.Project != project || e.Replica != project || e.EventID != id {
			t.Fatalf("wrong event: %s", b)
		}
		call("GET", lookup, []string{"ben", "alice"}[i], "", 403)
		b = call("GET", base+"/logs?service=shortener&deployment=scope", user, "", 200)
		var rows []logsearch.Event
		if err := json.Unmarshal(b, &rows); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, row := range rows {
			if row.Project != project || row.Replica != project {
				t.Fatalf("scope mismatch for %s", project)
			}
			if row.EventID == id {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("expected one logical event, got %d", count)
		}
		html := call("GET", "http://logapi:8080/projects/"+project+"/incident", user, "", 200)
		if !bytes.Contains(bytes.ToLower(html), []byte(project)) {
			t.Error("HTML missing project")
		}
	}
}
