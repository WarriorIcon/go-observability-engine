// Keep redirects running across a Vector restart and measure both independent log streams.

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

// TestSharedCollectorLoad runs in an isolated project. After collector-ready,
// the driver marks collector-stopped and collector-resumed on Docker stop/start.
// Lost stdout during the outage is measured, not assumed to be recoverable.
func TestSharedCollectorLoad(t *testing.T) {
	if os.Getenv("SHARED_WORKLOAD") != "1" {
		t.Skip("requires the shared workload")
	}
	call := labCalls(t)
	token := os.Getenv("DEMO_TOKEN")
	if token == "" {
		t.Fatal("missing demo token")
	}
	const prefix = "/reports/collector-"
	marked := func(name string) bool {
		_, err := os.Stat(prefix + name)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	if marked("ready") || marked("stopped") || marked("resumed") {
		t.Fatal("stale collector markers in reports directory")
	}
	const base = "http://url-shortener-alpha:8080"
	const destination = "https://example.com/recovery"
	body := call("POST", base+"/links", "", `{"url":"`+destination+`"}`, 201)
	var link struct{ Code string }
	if err := json.Unmarshal(body, &link); err != nil || link.Code == "" {
		t.Fatal("failed to create recovery link")
	}
	type receipt struct {
		service, phase string
		sent, visible  time.Time
		copies         int
	}
	receipts := make(map[string]*receipt)
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	start := time.Now()
	run := fmt.Sprintf("collector-%d", start.UnixNano())
	send := func(n int, phase string) {
		t.Helper()
		req, err := http.NewRequest("GET", base+"/r/"+url.PathEscape(link.Code), nil)
		if err != nil {
			t.Fatal("invalid redirect request")
		}
		req.Header.Set("X-Demo-Token", token)
		req.Header.Set("X-Run-ID", run)
		req.Header.Set("X-Request-ID", fmt.Sprintf("req-%04d", n))
		now := time.Now()
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("redirect %d failed", n)
		}
		defer res.Body.Close()
		if res.StatusCode != 307 || res.Header.Get("Location") != destination {
			t.Fatalf("unexpected redirect %d (status %d)", n, res.StatusCode)
		}
		for header, service := range map[string]string{"X-Edge-Event-ID": "shortener", "X-Event-ID": "shortener-app"} {
			ids := res.Header.Values(header)
			if len(ids) != 1 || !demoEventID.MatchString(ids[0]) || receipts[ids[0]] != nil {
				t.Fatalf("missing, malformed or repeated %s at redirect %d", header, n)
			}
			receipts[ids[0]] = &receipt{service: service, phase: phase, sent: now}
		}
	}
	// Poll physical rows by returned ID. First observation is an upper bound on
	// delivery delay, including polling cadence and ClickHouse query time.
	poll := func() bool {
		t.Helper()
		rows := benchSQL(t, `SELECT event_id, service, count() AS copies FROM lab.events
WHERE project_id='alpha' AND kind='access' AND run_id={run:String}
GROUP BY event_id, service FORMAT JSONEachRow`, url.Values{"run": {run}})
		dec := json.NewDecoder(bytes.NewReader(rows))
		seen := 0
		for {
			var row struct {
				ID      string `json:"event_id"`
				Service string
				Copies  int
			}
			if err := dec.Decode(&row); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			r := receipts[row.ID]
			if r == nil || r.service != row.Service || row.Copies < 1 {
				t.Fatal("unexpected physical access row")
			}
			if r.visible.IsZero() {
				r.visible = time.Now()
			}
			r.copies = row.Copies
			seen++
		}
		return seen == len(receipts)
	}
	send(0, "before")
	for deadline := time.Now().Add(10 * time.Second); !poll(); {
		if time.Now().After(deadline) {
			t.Fatal("missing baseline access rows")
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err := os.WriteFile(prefix+"ready", []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	trafficStart := time.Now()
	for n := range 200 {
		slot := trafficStart.Add(time.Duration(n) * 100 * time.Millisecond)
		time.Sleep(time.Until(slot))
		if time.Since(slot) > time.Second {
			t.Fatal("cannot sustain 10 redirects/s")
		}
		phase := "before"
		if marked("resumed") {
			phase = "after"
		} else if marked("stopped") {
			phase = "outage"
		}
		send(n+1, phase)
		if n%5 == 4 {
			poll()
		}
	}
	time.Sleep(time.Second)
	for deadline := time.Now().Add(10 * time.Second); !poll() && time.Now().Before(deadline); {
		time.Sleep(500 * time.Millisecond)
	}
	end := time.Now()
	for _, service := range []string{"shortener", "shortener-app"} {
		var latest string
		for _, phase := range []string{"before", "outage", "after"} {
			var issued, visible, extra int
			var delay time.Duration
			for id, r := range receipts {
				if r.service != service || r.phase != phase {
					continue
				}
				issued++
				if r.copies == 0 {
					continue
				}
				visible++
				extra += r.copies - 1
				delay = max(delay, r.visible.Sub(r.sent))
				if phase == "after" && (latest == "" || r.sent.After(receipts[latest].sent)) {
					latest = id
				}
			}
			t.Logf("%s %s: issued=%d observed=%d missing=%d extra=%d max_first_seen_ms=%.1f", service, phase, issued, visible, issued-visible, extra, delay.Seconds()*1000)
			if issued == 0 {
				t.Errorf("no traffic in phase %s; check driver markers", phase)
			}
		}
		if latest == "" {
			t.Errorf("%s: no fresh rows after restart", service)
			continue
		}
		at := time.Now()
		b := call("GET", apiBase+"alpha/logs/"+latest+"?service="+service, "alice", "", 200)
		var e logsearch.Event
		if err := json.Unmarshal(b, &e); err != nil || e.EventID != latest || e.Project != "alpha" || e.Service != service || e.RunID != run {
			t.Errorf("%s: wrong recovery lookup", service)
		}
		t.Logf("%s post-restart lookup_ms=%.1f", service, time.Since(at).Seconds()*1000)
	}
	// Query log counts include heartbeats and all writers' traffic in this stack.
	benchSQL(t, "SYSTEM FLUSH LOGS", nil)
	inserts := benchSQL(t, `SELECT count() FROM system.query_log
WHERE type='QueryFinish' AND query_kind='Insert' AND user='writer' AND is_initial_query=1
  AND query_start_time_microseconds >= fromUnixTimestamp64Micro({lo:Int64})
  AND event_time_microseconds <= fromUnixTimestamp64Micro({hi:Int64})`,
		url.Values{"lo": {strconv.FormatInt(start.UnixMicro(), 10)}, "hi": {strconv.FormatInt(end.UnixMicro(), 10)}})
	t.Logf("writer inserts including heartbeats=%s over %.1fs", strings.TrimSpace(string(inserts)), end.Sub(start).Seconds())
}
