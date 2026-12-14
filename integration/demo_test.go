// Compare the demo client's responses with the recorded incident and stored access events.

package integration

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

var demoID = flag.String("demo-id", "", "completed demo run in /reports")

type demoProject struct {
	Scheduled     int              `json:"scheduled_in_fault_minute"`
	Failures      int              `json:"client_503s"`
	ClientPercent float64          `json:"client_503_percent"`
	Metrics       incident.Metrics `json:"historical_counters"`
	ServerPercent *float64         `json:"historical_5xx_percent"`
	Examples      int              `json:"historical_examples"`
	Live          incident.Metrics `json:"live_counters"`
	LiveURL       string           `json:"live_url"`
	HistoricalURL string           `json:"historical_url"`
	demoStream                     // Keep the primary access stream at the original JSON paths.
	App           *demoStream      `json:"application,omitempty"`
}

type demoStream struct {
	Expected   int `json:"expected_ids"`
	Stored     int `json:"physical_rows"`
	Missing    int `json:"missing_ids"`
	Extra      int `json:"extra_copies"`
	Unexpected int `json:"unexpected_ids"`
	ids        bytes.Buffer
}

var demoEventID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,192}$`)

func (p *demoProject) record(status int, event, app string) error {
	if !demoEventID.MatchString(event) {
		return fmt.Errorf("missing or malformed access-event ID")
	}
	if p.App != nil && status != 503 {
		if !demoEventID.MatchString(app) || app == event {
			return fmt.Errorf("invalid application receipt for forwarded request")
		}
		fmt.Fprintln(&p.App.ids, app)
		p.App.Expected++
	} else if app != "" {
		return fmt.Errorf("unexpected application receipt")
	}
	fmt.Fprintln(&p.ids, event)
	p.Expected++
	return nil
}

func (p *demoProject) streams() map[string]*demoStream {
	streams := map[string]*demoStream{"shortener": &p.demoStream}
	if p.App != nil {
		streams["shortener-app"] = p.App
	}
	return streams
}

func (s *demoStream) reconcile(stored []byte) error {
	var stats trialStats
	stats.Traffic.Sent = s.Expected
	if err := stats.reconcile(s.ids.Bytes(), stored); err != nil {
		return err
	}
	s.Stored, s.Missing, s.Extra, s.Unexpected = stats.Physical, stats.Missing, stats.Duplicates, stats.Unexpected
	return nil
}

// TestDemo keeps client outcomes, sampled counters and access-event delivery
// separate. Only the scheduled client minute should match the exact fault ratio.
func TestDemo(t *testing.T) {
	id := *demoID
	if id == "" {
		t.Skip("run via make traffic")
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9-]{1,48}$`).MatchString(id) {
		t.Fatal("invalid demo ID")
	}
	call := labCalls(t)
	var run struct {
		ID         string `json:"run_id"`
		Start, End time.Time
		FaultEnd   time.Time `json:"fault_end"`
	}
	benchRead(t, id, &run)
	if run.ID != id || run.FaultEnd.Sub(run.Start) != 90*time.Second || run.End.Sub(run.Start) != 150*time.Second {
		t.Fatal("invalid demo schedule")
	}
	start := run.FaultEnd.Add(-time.Minute)
	projects := map[string]*demoProject{"alpha": {}, "beta": {}}
	if os.Getenv("SHARED_WORKLOAD") == "1" {
		for _, p := range projects {
			p.App = &demoStream{}
		}
	}
	f, err := os.Open("/reports/" + id + ".ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw := json.NewDecoder(f)
	var timings []float64
	var capturedFault, capturedReplay bool
	for {
		var event struct {
			Project     string  `json:"project_id"`
			Run         string  `json:"run_id"`
			Event       string  `json:"event_id"`
			AppEvent    string  `json:"app_event_id"`
			Elapsed     float64 `json:"elapsed_ms"`
			Kind, Error string
			Status      int
			Scheduled   time.Time
			Response    incident.Report
		}
		if err := raw.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		p := projects[event.Project]
		if p == nil || event.Run != id || event.Error != "" {
			t.Fatalf("bad client observation for %s: %s", event.Project, event.Error)
		}
		switch event.Kind {
		case "redirect":
			if err := p.record(event.Status, event.Event, event.AppEvent); err != nil {
				t.Fatalf("%s: %v", event.Project, err)
			}
			if !event.Scheduled.Before(start) && event.Scheduled.Before(run.FaultEnd) {
				p.Scheduled++
				if event.Status == 503 {
					p.Failures++
				} else if event.Status != 307 {
					t.Errorf("unexpected response %d", event.Status)
				}
			} else if event.Status != 307 {
				t.Errorf("unexpected status %d outside fault", event.Status)
			}
		case "incident":
			if event.Status != 200 {
				t.Errorf("incident read returned %d", event.Status)
			}
			if event.Project == "beta" {
				timings = append(timings, event.Elapsed)
			} else {
				r := event.Response
				if r.Project != "alpha" || r.Partial {
					t.Error("incomplete Alpha capture")
				}
				if r.Mode == "live" && event.Scheduled.Before(run.FaultEnd) && len(r.Logs.Examples) > 0 {
					capturedFault = true
				}
				if r.Mode == "historical" && r.End.Equal(run.FaultEnd) && len(r.Logs.Examples) > 0 {
					capturedReplay = true
				}
			}
		}
	}
	if !capturedFault || !capturedReplay {
		t.Error("missing Alpha fault or replay capture")
	}
	if len(timings) != 100 {
		t.Fatalf("got %d Beta API requests, expected 100", len(timings))
	}
	slices.Sort(timings)
	p95 := timings[94]
	if p95 > 500 {
		t.Errorf("Beta API p95 %.2f ms exceeds 500 ms", p95)
	}
	end := run.FaultEnd.Format(time.RFC3339Nano)
	base := strings.TrimSuffix(os.Getenv("PUBLIC_URL"), "/")
	for project, p := range projects {
		user, denied, want := "alice", "ben", 120
		if project == "beta" {
			user, denied, want = "ben", "alice", 0
		}
		if p.Expected != 1500 || p.Scheduled != 600 || p.Failures != want {
			t.Errorf("%s: %d requests, %d scheduled during fault, %d 503s", project, p.Expected, p.Scheduled, p.Failures)
		}
		if p.App != nil && p.App.Expected != 1500-want {
			t.Errorf("%s: got %d application receipts, expected %d", project, p.App.Expected, 1500-want)
		}
		if p.Scheduled > 0 {
			p.ClientPercent = 100 * float64(p.Failures) / float64(p.Scheduled)
		}
		path := project + "/incident?service=shortener"
		p.LiveURL = base + "/projects/" + path
		p.HistoricalURL = p.LiveURL + "&end=" + end
		call("GET", apiBase+path+"&end="+end, denied, "", 403)
		for _, mode := range []string{"live", "historical"} {
			route := path
			if mode == "historical" {
				route += "&end=" + end
			}
			var report incident.Report
			if err := json.Unmarshal(call("GET", apiBase+route, user, "", 200), &report); err != nil {
				t.Fatal(err)
			}
			if report.Project != project || report.Mode != mode || report.Partial || report.Database.State != "passed" ||
				report.Metrics.Total == nil || report.Logs.State != "current" {
				t.Errorf("%s %s: incomplete evidence", project, mode)
			}
			if p.App != nil {
				app := report.ApplicationMetrics
				if report.MetricsSource != "edge" || app == nil || app.ServerErrors == nil || *app.ServerErrors != 0 ||
					(mode == "historical" && (app.Total == nil || *app.Total <= 0)) {
					t.Errorf("%s %s: expected separate edge evidence and no app failures", project, mode)
				}
			}
			for _, e := range report.Logs.Examples {
				if e.Project != project || e.RunID != id || e.Status == nil || *e.Status != 503 || e.Reason != "test_fault" || e.AppEventID != "" {
					t.Errorf("%s %s: unexpected error example %s", project, mode, e.EventID)
				}
			}
			if mode == "live" {
				p.Live = report.Metrics
				continue
			}
			p.Metrics, p.Examples = report.Metrics, len(report.Logs.Examples)
			if !report.Start.Equal(start) || !report.End.Equal(run.FaultEnd) ||
				p.Metrics.Total == nil || *p.Metrics.Total <= 0 || p.Metrics.ErrorFraction == nil {
				t.Errorf("%s: historical window or denominator missing", project)
				continue
			}
			pct := 100 * (*p.Metrics.ErrorFraction)
			p.ServerPercent = &pct
			if project == "alpha" && (pct <= 0 || p.Examples == 0) || project == "beta" && (pct != 0 || p.Examples != 0) {
				t.Errorf("%s: unexpected historical 5xx fraction or examples", project)
			}
		}
	}
	// Poll both projects against one deadline. Group physical copies by ID,
	// bypassing customer deduplication and the maximum of ten examples.
	for {
		pending := false
		for project, p := range projects {
			for service, stream := range p.streams() {
				stored := benchSQL(t, `SELECT event_id, count() FROM lab.events
WHERE project_id={project:String} AND service={service:String} AND kind='access' AND run_id={run:String}
GROUP BY event_id FORMAT TabSeparated`, url.Values{"project": {project}, "run": {id}, "service": {service}})
				if err := stream.reconcile(stored); err != nil {
					t.Fatalf("%s/%s: %v", project, service, err)
				}
				pending = pending || stream.Missing > 0
			}
		}
		if !pending || time.Since(run.End) >= 60*time.Second {
			break
		}
		time.Sleep(time.Second)
	}
	for project, p := range projects {
		for service, stream := range p.streams() {
			if stream.Missing != 0 || stream.Unexpected != 0 || (p.App != nil && stream.Extra != 0) {
				t.Errorf("%s/%s missing=%d unexpected=%d extra=%d", project, service, stream.Missing, stream.Unexpected, stream.Extra)
			}
		}
	}
	shared := projects["alpha"].App != nil
	var inserts []byte
	if shared && !t.Failed() {
		// Count all successful writer inserts in the same fixed interval, including heartbeats.
		benchSQL(t, "SYSTEM FLUSH LOGS", nil)
		inserts = benchSQL(t, `SELECT count() FROM system.query_log
WHERE type='QueryFinish' AND query_kind='Insert' AND user='writer' AND is_initial_query=1
  AND query_start_time_microseconds >= fromUnixTimestamp64Micro({lo:Int64})
  AND query_start_time_microseconds < fromUnixTimestamp64Micro({hi:Int64})`, url.Values{
			"lo": {strconv.FormatInt(run.Start.UnixMicro(), 10)}, "hi": {strconv.FormatInt(run.End.UnixMicro(), 10)}})
	}
	verified := map[string]any{
		"run_id": id, "verified_at": time.Now().UTC(), "fault_start": start, "fault_end": run.FaultEnd,
		"beta_api_requests": len(timings), "beta_api_p95_ms": p95, "projects": projects,
		"fault_capture": capturedFault, "replay_capture": capturedReplay,
	}
	count, err := finalizeDemo(verified, !t.Failed(), shared, inserts)
	if err != nil {
		t.Error(err)
	}
	benchSave(t, id+"-verified.json", verified)
	if !t.Failed() {
		if shared {
			fmt.Printf("ClickHouse writer · %d inserts in 150s (%.2f/s, including heartbeats)\n", count, float64(count)/150)
		}
		printReplay(os.Stdout, projects, os.Getenv("GRAFANA_DASHBOARD_URL"), run.Start, run.End)
	}
}

// Only publish a passing report after all required measurements are available.
func finalizeDemo(report map[string]any, checksPassed, shared bool, inserts []byte) (int, error) {
	report["pass"] = false
	if !checksPassed {
		return 0, nil
	}
	var count int
	if shared {
		n, err := strconv.Atoi(strings.TrimSpace(string(inserts)))
		if err != nil || n < 1 {
			return 0, fmt.Errorf("missing ClickHouse insert measurement")
		}
		count = n
		report["writer_inserts"] = n
	}
	report["pass"] = true
	return count, nil
}

// Show comparable windows only after the incident and both event streams have been verified.
func printReplay(out io.Writer, projects map[string]*demoProject, grafana string, start, end time.Time) {
	fmt.Fprintln(out, "\nVerified incident · replay the same minute in each dashboard")
	for _, project := range []string{"alpha", "beta"} {
		p := projects[project]
		fmt.Fprintf(out, "  %-6s %d of %d requests returned 503\n         %s\n", project, p.Failures, p.Scheduled, p.HistoricalURL)
		if p.App != nil {
			fmt.Fprintf(out, "         Edge %d/%d IDs (%d extra copies) · App %d/%d IDs (%d extra copies)\n",
				p.Expected-p.Missing, p.Expected, p.Extra, p.App.Expected-p.App.Missing, p.App.Expected, p.App.Extra)
		}
	}
	if grafana != "" {
		fmt.Fprintf(out, "  Grafana · full traffic run\n         %s?from=%d&to=%d\n", grafana, start.UnixMilli(), end.UnixMilli())
	}
	fmt.Fprintln(out, "\nOpen Alpha and expand a 503. Compare Beta in a private window. Replay links last 24 hours.")
}

func TestReplayLinks(t *testing.T) {
	start := time.Unix(100, 0)
	end := start.Add(150 * time.Second)
	projects := map[string]*demoProject{
		"alpha": {HistoricalURL: "/alpha?end=123", Failures: 120, Scheduled: 600},
		"beta":  {HistoricalURL: "/beta?end=123", Scheduled: 600},
	}
	var out strings.Builder
	printReplay(&out, projects, "http://127.0.0.1:13000/d/engine/engine", start, end)
	for _, want := range []string{"120 of 600", "0 of 600", "/alpha?end=123", "/beta?end=123", "/d/engine/engine?from=100000&to=250000"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q from replay links", want)
		}
	}
	out.Reset()
	printReplay(&out, projects, "", start, end)
	if strings.Contains(out.String(), "Grafana") {
		t.Error("advertised local Grafana outside the local stack")
	}
}
