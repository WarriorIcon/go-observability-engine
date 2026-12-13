// Check which evidence survives outages and account for missing logs after recovery.

package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

var (
	recoveryID    = flag.String("recovery-id", "", "unique disposable recovery run")
	recoveryPhase = flag.String("recovery-phase", "", "fault controlled by zarf/scripts/recovery.sh")
	recoveryQuick = flag.Bool("recovery-quick", false, "use abbreviated waits for local validation")
)

type drill struct {
	*testing.T
	base string
	call func(string, string, string, string, int) []byte
}

func TestRecovery(t *testing.T) {
	if *recoveryPhase == "" || *recoveryID == "" {
		t.Skip("requires zarf/scripts/recovery.sh")
	}
	if !regexp.MustCompile(`^recovery-[0-9]+-[0-9]+(-(3|10)s)?$`).MatchString(*recoveryID) {
		t.Fatal("invalid recovery run ID")
	}
	d := drill{t, "/reports/" + *recoveryID, labCalls(t)}
	switch *recoveryPhase {
	case "database":
		d.database()
	case "probe-on", "probe-off", "reload":
		d.call("POST", "http://victoriametrics:8428/-/reload", "", "", 0)
		if *recoveryPhase != "reload" {
			d.probe(*recoveryPhase == "probe-on")
		}
	case "metrics-down", "both-down":
		d.outage(*recoveryPhase == "both-down")
	case "watch":
		d.watch()
	case "reconcile":
		d.reconcile()
	default:
		t.Fatal("unknown recovery phase")
	}
}

func (d drill) save(suffix string, value any) {
	d.Helper()
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		d.Fatal(err)
	}
	if err := os.WriteFile(d.base+"."+suffix, append(b, '\n'), 0600); err != nil {
		d.Fatal(err)
	}
}

func (d drill) report(project string, want int) incident.Report {
	user := map[string]string{"alpha": "alice", "beta": "ben"}[project]
	b := d.call("GET", apiBase+project+"/incident", user, "", want)
	var r incident.Report
	if err := json.Unmarshal(b, &r); err != nil || r.Project != project {
		d.Fatalf("invalid incident for %s: %.300s", project, b)
	}
	return r
}

// Keep short codes and destinations in memory, out of the saved evidence.
func (d drill) seed(project string) func() int {
	base := "http://url-shortener-" + project + ":8080"
	target := "https://example.com/" + project
	b := d.call("POST", base+"/links", "", fmt.Sprintf(`{"destination":%q}`, target), 201)
	var link struct{ Code string }
	if json.Unmarshal(b, &link) != nil || link.Code == "" {
		d.Fatal("failed to seed test link")
	}
	client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return func() int {
		r, err := client.Get(base + "/r/" + link.Code)
		if err != nil {
			d.Fatal("redirect transport failed")
		}
		defer r.Body.Close()
		if r.StatusCode == 307 && r.Header.Get("Location") != target {
			d.Fatal("destination changed across recovery")
		}
		return r.StatusCode
	}
}

func (d drill) database() {
	alpha, beta := d.seed("alpha"), d.seed("beta")
	if alpha() != 307 || beta() != 307 {
		d.Fatal("unhealthy starting redirects")
	}
	began := time.Now()
	d.save("db-ready", began)
	probes := make(map[time.Time]bool)
	var incidentAt time.Time
	for time.Since(began) < 90*time.Second {
		if beta() != 307 || d.report("beta", 200).Database.State != "passed" {
			d.Fatal("Alpha's database interruption affected Beta")
		}
		status := alpha()
		r := d.report("alpha", 200)
		if r.Database.State == "failed" && r.Database.ObservedAt != nil && status == 503 {
			probes[*r.Database.ObservedAt] = true
		}
		classified := slices.ContainsFunc(r.Logs.Examples, func(e logsearch.Event) bool {
			return e.Reason == "db_lookup_failed" && e.Status != nil && *e.Status == 503
		})
		if incidentAt.IsZero() && len(probes) >= 2 && classified && r.Metrics.State == "current" {
			incidentAt = time.Now()
			d.save("db-failed", r)
		}
		if !incidentAt.IsZero() && status == 307 && r.Database.State == "passed" && !r.Partial {
			d.save("database.json", map[string]any{
				"failed_probe_samples": len(probes), "destination_preserved": true,
				"detection_ms": incidentAt.Sub(began).Milliseconds(), "recovery_ms": time.Since(incidentAt).Milliseconds(),
				"recovered": r,
			})
			return
		}
		time.Sleep(time.Second)
	}
	d.Fatalf("missing classified DB failure or recovery, distinct failed probes=%d", len(probes))
}

func (d drill) probe(restored bool) {
	redirect := d.seed("alpha")
	began := time.Now()
	for time.Since(began) < 50*time.Second {
		if redirect() != 307 {
			d.Fatal("probe-only change impaired redirects")
		}
		r := d.report("alpha", 200)
		observed := r.Database.State == "unknown" && r.Partial
		if restored {
			observed = r.Database.State == "passed" && !r.Partial
		}
		if observed && r.Metrics.State == "current" && r.Logs.State == "current" {
			d.save(*recoveryPhase+".json", map[string]any{"elapsed_ms": time.Since(began).Milliseconds(), "incident": r})
			return
		}
		time.Sleep(time.Second)
	}
	d.Fatal("probe did not reach the expected state after reload")
}

func (d drill) outage(both bool) {
	began := time.Now()
	want := 200
	if both {
		want = 503
	}
	r := d.report("alpha", want)
	duration := time.Since(began)
	d.save(*recoveryPhase+".json", map[string]any{"elapsed_ms": duration.Milliseconds(), "status": want, "incident": r})
	if duration > 2*time.Second || !r.Partial || r.Metrics.State != "unavailable" ||
		r.Metrics.Total != nil || r.Database.State != "unknown" ||
		(both && r.Logs.State != "unavailable") || (!both && r.Logs.State != "current") {
		d.Fatal("incorrect evidence or missed deadline during metrics outage")
	}
}

func (d drill) senderMetrics(project string) map[string]float64 {
	raw := d.call("GET", "http://url-shortener-"+project+":8080/metrics", "", "", 200)
	values := make(map[string]float64)
	for line := range strings.Lines(string(raw)) {
		if fields := strings.Fields(line); len(fields) == 2 && strings.HasPrefix(fields[0], "telemetry_") {
			v, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				d.Fatal(err)
			}
			values[fields[0]] = v
		}
	}
	for _, metric := range []string{"telemetry_queue_depth", "telemetry_oldest_event_age_seconds", "telemetry_rejected_total", "telemetry_ledger_dropped_total"} {
		if _, ok := values[metric]; !ok {
			d.Fatalf("missing %s", metric)
		}
	}
	if values["telemetry_ledger_dropped_total"] > 0 {
		d.Fatal("lost recovery records, reconciliation is invalid")
	}
	return values
}

func (d drill) watch() {
	initial := d.senderMetrics("alpha")
	d.save("watch-ready", time.Now())
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(d.base + ".paused"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			d.Fatal("no ClickHouse pause detected")
		}
	}
	start := time.Now()
	r := d.report("alpha", 200)
	incidentDuration := time.Since(start)
	search := time.Now()
	d.call("GET", apiBase+"alpha/logs?service=shortener", "alice", "", 503)
	searchDuration := time.Since(search)
	if !r.Partial || r.Metrics.Total == nil || r.Logs.State != "unavailable" || r.Logs.Examples != nil ||
		incidentDuration > 2*time.Second || searchDuration > 2*time.Second {
		d.Fatalf("missing metrics, incorrect log evidence, or deadline missed: %+v", r)
	}
	var resumed time.Time
	var depth, age float64
	for time.Since(start) < time.Minute {
		m := d.senderMetrics("alpha")
		depth = max(depth, m["telemetry_queue_depth"])
		age = max(age, m["telemetry_oldest_event_age_seconds"])
		if resumed.IsZero() {
			if _, err := os.Stat(d.base + ".resumed"); err == nil {
				resumed = time.Now()
			}
		}
		if !resumed.IsZero() && m["telemetry_queue_depth"] == 0 {
			drops := m["telemetry_rejected_total"] - initial["telemetry_rejected_total"]
			d.save("stall.json", map[string]any{
				"incident": r, "incident_ms": incidentDuration.Milliseconds(), "log_search_ms": searchDuration.Milliseconds(),
				"pause_ms": resumed.Sub(start).Milliseconds(), "queue_empty_after_ms": time.Since(resumed).Milliseconds(),
				"peak_sampled_depth": depth, "oldest_sampled_seconds": age, "rejected_events": drops,
			})
			if (drops > 0) != strings.HasSuffix(*recoveryID, "-10s") {
				d.Fatalf("unexpected number of rejected events: %.0f", drops)
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	d.Fatal("sender did not drain after the fault")
}

type deliveryReport struct {
	Project      string         `json:"project_id"`
	Scheduled    int            `json:"scheduled"`
	Produced     int            `json:"produced"`
	Acknowledged int            `json:"acknowledged"`
	Searchable   int            `json:"searchable_at_deadline"`
	Rejected     []string       `json:"rejected,omitempty"`
	Unknown      []string       `json:"unknown,omitempty"`
	Failed       []string       `json:"failed,omitempty"`
	Missing      []string       `json:"missing_at_deadline,omitempty"`
	Late         []string       `json:"late,omitempty"`
	StillMissing []string       `json:"still_missing,omitempty"`
	Extra        map[string]int `json:"extra_copies,omitempty"`
}

func (d drill) stored() map[string]map[string]int {
	data := benchSQL(d.T, `SELECT project_id, event_id, count() AS copies FROM lab.events
		WHERE service = 'shortener' AND run_id = {run:String}
		GROUP BY project_id, event_id FORMAT JSONEachRow`, url.Values{"run": {*recoveryID}})
	counts := map[string]map[string]int{"alpha": {}, "beta": {}}
	for line := range bytes.Lines(data) {
		var row struct {
			Project string `json:"project_id"`
			ID      string `json:"event_id"`
			Copies  int    `json:"copies"`
		}
		if err := json.Unmarshal(line, &row); err != nil || counts[row.Project] == nil {
			d.Fatalf("invalid row in operator reconciliation: %.200s", line)
		}
		counts[row.Project][row.ID] = row.Copies
	}
	return counts
}

// The operator sees the full ID set, including events excluded by the
// customer's result limit. A replay is deliberately last, after both snapshots.
func (d drill) reconcile() {
	delay := 60 * time.Second
	if *recoveryQuick {
		delay = 5 * time.Second
	}
	client, err := os.ReadFile(d.base + ".ndjson")
	if err != nil {
		d.Fatal(err)
	}
	expected := map[string]map[string]bool{"alpha": {}, "beta": {}}
	for line := range bytes.Lines(client) {
		var row struct {
			Project string `json:"project_id"`
			ID      string `json:"event_id"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(line, &row); err != nil || expected[row.Project] == nil || row.ID == "" || row.Error != "" {
			d.Fatalf("invalid or failed client observation: %.200s", line)
		}
		expected[row.Project][row.ID] = true
	}
	started := time.Now()
	time.Sleep(delay)
	first := d.stored()
	time.Sleep(time.Until(started.Add(2 * delay)))
	last := d.stored()
	reports := []deliveryReport{}
	var replay []json.RawMessage
	for _, project := range []string{"alpha", "beta"} {
		d.senderMetrics(project)
		ledger, err := os.Open("/reports/" + project + "-sender.ndjson")
		if err != nil {
			d.Fatal(err)
		}
		defer ledger.Close()
		events := make(map[string]json.RawMessage)
		outcomes := make(map[string]string)
		scanner := bufio.NewScanner(ledger)
		for scanner.Scan() {
			if !bytes.Contains(scanner.Bytes(), []byte(*recoveryID+"-access-")) {
				continue
			}
			var row struct {
				Stage   string            `json:"stage"`
				IDs     []string          `json:"event_ids"`
				Events  []json.RawMessage `json:"events"`
				Outcome string            `json:"outcome"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
				d.Fatal(err)
			}
			batch := []json.RawMessage{}
			hasFault := false
			for _, id := range row.IDs {
				if !expected[project][id] {
					continue // Heartbeats may share an access batch.
				}
				switch row.Stage {
				case "produced":
					if len(row.Events) != 1 || events[id] != nil {
						d.Fatalf("expected a single produced record for %s", id)
					}
					events[id] = row.Events[0]
				case "rejected":
					outcomes[id] = "rejected"
				case "batch":
					outcomes[id] = row.Outcome
					batch = append(batch, events[id])
					hasFault = hasFault || bytes.Contains(events[id], []byte(`"status":503`))
				}
			}
			if project == "alpha" && hasFault && row.Outcome == "acknowledged" && len(batch) == len(row.IDs) {
				replay = batch
			}
		}
		if err := scanner.Err(); err != nil {
			d.Fatal(err)
		}
		r := deliveryReport{Project: project, Scheduled: len(expected[project]), Produced: len(events),
			Searchable: len(first[project]), Extra: map[string]int{}}
		for id := range expected[project] {
			switch outcomes[id] {
			case "rejected":
				r.Rejected = append(r.Rejected, id)
			case "unknown":
				r.Unknown = append(r.Unknown, id)
			case "failed":
				r.Failed = append(r.Failed, id)
			case "acknowledged":
				r.Acknowledged++
			default:
				d.Errorf("missing batch outcome for %s", id)
			}
			if first[project][id] == 0 {
				r.Missing = append(r.Missing, id)
				if last[project][id] == 0 {
					r.StillMissing = append(r.StillMissing, id)
				} else {
					r.Late = append(r.Late, id)
				}
			}
			if last[project][id] > 1 {
				r.Extra[id] = last[project][id] - 1
			}
			if (outcomes[id] == "rejected") != (first[project][id] == 0) {
				d.Errorf("%s: %s inconsistent with observed storage outcome", id, outcomes[id])
			}
		}
		if r.Scheduled == 0 || r.Produced != r.Scheduled || len(r.Unknown)+len(r.Failed) != 0 ||
			(len(r.Rejected) > 0) != strings.HasSuffix(*recoveryID, "-10s") {
			d.Errorf("unexplained delivery outcomes for %s", project)
		}
		reports = append(reports, r)
	}
	d.save("delivery.json", map[string]any{"run_id": *recoveryID, "practice": *recoveryQuick,
		"drain_seconds": delay.Seconds(), "recheck_seconds": 2 * delay.Seconds(), "projects": reports})
	d.replay(replay)
}

func (d drill) replay(batch []json.RawMessage) {
	var body bytes.Buffer
	var fault logsearch.Event
	for _, data := range batch {
		var event logsearch.Event
		if err := json.Unmarshal(data, &event); err != nil {
			d.Fatal(err)
		}
		if event.Status != nil && *event.Status == 503 {
			fault = event
		}
		body.Write(data)
		body.WriteByte('\n')
	}
	if fault.EventID == "" {
		d.Fatal("no complete acknowledged batch containing a 503")
	}
	d.call("POST", "http://vector:8081", "", body.String(), 200)
	filter := url.Values{"service": {"shortener"},
		"start": {fault.TS.Add(-time.Second).Format(time.RFC3339Nano)},
		"end":   {fault.TS.Add(time.Second).Format(time.RFC3339Nano)}}
	b := d.call("GET", apiBase+"alpha/logs?"+filter.Encode(), "alice", "", 200)
	var events []logsearch.Event
	if err := json.Unmarshal(b, &events); err != nil {
		d.Fatal(err)
	}
	copies := 0
	for _, e := range events {
		if e.EventID == fault.EventID {
			copies++
		}
	}
	d.save("replay.json", map[string]any{"event_id": fault.EventID, "customer_copies": copies,
		"physical_copies": d.stored()["alpha"][fault.EventID]})
	if copies != 1 {
		d.Fatalf("expected exactly one customer event after replay, got %d", copies)
	}
}
