// Measure complete redirect traffic independently from the synthetic Vector load test.

package integration

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	deliveryRate    = flag.Int("delivery-rate", 0, "offered Alpha redirects per second")
	deliverySeconds = flag.Int("delivery-seconds", 0, "duration of the redirect trial")
	deliveryFlush   = flag.Int("delivery-flush", 0, "configured Vector timeout in milliseconds")
)

type deliveryClient struct {
	Outside    int       `json:"dispatches_outside_window"`
	MaxDelayMS float64   `json:"max_dispatch_delay_ms"`
	ID         string    `json:"run_id"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Results    map[string]struct {
		Requests int         `json:"requests"`
		Errors   int         `json:"errors"`
		P95      *float64    `json:"p95_ms"`
		Status   map[int]int `json:"status_counts"`
	} `json:"results"`
}

func (c *deliveryClient) recordDispatch(slot, actual time.Time) {
	if actual.Before(c.Start) || !actual.Before(c.End) {
		c.Outside++
	}
	c.MaxDelayMS = max(c.MaxDelayMS, float64(actual.Sub(slot))/float64(time.Millisecond))
}

func (c deliveryClient) healthy(rate, seconds int) bool {
	if c.Outside != 0 {
		return false
	}
	for name, rps := range map[string]int{"alpha_redirect": rate, "beta_redirect": 10, "beta_search": 2} {
		status := 307
		if name == "beta_search" {
			status = 200
		}
		r := c.Results[name]
		if r.Requests != rps*seconds || r.Status[status] != r.Requests || r.Errors != 0 || r.P95 == nil {
			return false
		}
	}
	return *c.Results["beta_search"].P95 <= 500
}

type deliveryEvidence struct {
	accessCounts
	Samples int             `json:"samples"`
	Timely  int             `json:"visible_within_2s"`
	Wrong   int             `json:"wrong_scope"`
	IDs     map[string]bool `json:"-"`
}

func (e deliveryEvidence) passes(seconds int) bool {
	return e.Complete() && e.Wrong == 0 && e.Samples == seconds*2 && e.Timely*100 >= 95*e.Samples
}

func clientEvidence(t *testing.T, c *deliveryClient) map[string]*deliveryEvidence {
	id := c.ID
	t.Helper()
	f, err := os.Open("/reports/" + id + ".ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	clients := map[string]*deliveryEvidence{"alpha": {IDs: map[string]bool{}}, "beta": {IDs: map[string]bool{}}}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var item struct {
			Scheduled time.Time `json:"scheduled"`
			Time      time.Time `json:"ts"`
			Kind      string    `json:"kind"`
			ID        string    `json:"event_id"`
			Project   string    `json:"project_id"`
			Run       string    `json:"run_id"`
			Probe     *struct {
				ID       string         `json:"event_id"`
				Hit      *float64       `json:"hit_ms"`
				Outcomes map[string]int `json:"outcomes"`
			} `json:"visibility"`
		}
		if json.Unmarshal(scan.Bytes(), &item) != nil || item.Run != id {
			t.Fatal("invalid client observation")
		}
		c.recordDispatch(item.Scheduled, item.Time)
		if item.Kind == "search" {
			continue
		}
		p := clients[item.Project]
		if p == nil || item.Kind != "redirect" || !strings.HasPrefix(item.ID, id+"-access-") || p.IDs[item.ID] {
			t.Fatal("invalid project or duplicate client ID")
		}
		p.IDs[item.ID] = true
		if probe := item.Probe; probe != nil {
			if probe.ID != item.ID {
				t.Fatal("wrong visibility probe")
			}
			p.Samples++
			p.Wrong += probe.Outcomes["wrong_event"]
			if probe.Hit != nil && *probe.Hit <= 2000 {
				p.Timely++
			}
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return clients
}

func readOutcomes(t *testing.T, project, id string) map[string]string {
	t.Helper()
	f, err := os.Open("/reports/" + project + "-sender.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	prefix := id + "-access-"
	outcomes := map[string]string{}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		if !strings.Contains(scan.Text(), prefix) {
			continue
		}
		var rec struct {
			Project string   `json:"project_id"`
			IDs     []string `json:"event_ids"`
			Stage   string   `json:"stage"`
			Outcome string   `json:"outcome"`
		}
		if json.Unmarshal(scan.Bytes(), &rec) != nil || rec.Project != project {
			t.Fatal("invalid sender entry")
		}
		for _, key := range rec.IDs {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			if rec.Stage == "produced" {
				if _, exists := outcomes[key]; exists {
					t.Fatal("repeated producer identity")
				}
				outcomes[key] = "pending"
				continue
			}
			if outcomes[key] != "pending" {
				t.Fatal("sender ledger missing production or duplicate terminal outcome")
			}
			switch rec.Stage {
			case "rejected":
				outcomes[key] = "rejected"
			case "batch":
				outcomes[key] = rec.Outcome
			default:
				t.Fatal("unknown sender record")
			}
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return outcomes
}

// Resource deltas cover the client process, including final visibility polls.
// Inserts and merges below use the narrower scheduled load interval.
type sinkUsage struct {
	CPUSeconds    float64  `json:"client_cpu_seconds"`
	MemoryAfter   int64    `json:"memory_after_bytes"`
	CPUPerMillion *float64 `json:"cpu_seconds_per_million_stored_ids"`
}

func usageFor(before, after string, stored int) (*sinkUsage, error) {
	if strings.TrimSpace(before) == "unavailable" || strings.TrimSpace(after) == "unavailable" {
		return nil, nil
	}
	var start, end, memStart, memEnd int64
	if _, err := fmt.Sscan(before, &start, &memStart); err != nil {
		return nil, err
	}
	if _, err := fmt.Sscan(after, &end, &memEnd); err != nil {
		return nil, err
	}
	if start < 0 || end < start || memStart < 0 || memEnd < 0 {
		return nil, fmt.Errorf("invalid ClickHouse cgroup samples")
	}
	usage := &sinkUsage{CPUSeconds: float64(end-start) / 1e6, MemoryAfter: memEnd}
	if stored > 0 {
		perMillion := usage.CPUSeconds * 1e6 / float64(stored)
		usage.CPUPerMillion = &perMillion
	}
	return usage, nil
}

type sinkCost struct {
	Usage   *sinkUsage `json:"cgroup"`
	Inserts int        `json:"inserts"`
	Parts   int        `json:"active_parts"`
	Merges  int        `json:"merges"`
}

func deliveryCost(t *testing.T, c deliveryClient, stored int) sinkCost {
	benchSQL(t, "SYSTEM FLUSH LOGS", nil)
	const sql = `SELECT count() AS inserts,
 (SELECT count() FROM system.parts WHERE active AND database='lab' AND table='events') AS active_parts,
 (SELECT count() FROM system.part_log WHERE database='lab' AND table='events' AND event_type='MergeParts' AND error=0 AND
 event_time_microseconds >= fromUnixTimestamp64Micro({lo:Int64}) AND event_time_microseconds < fromUnixTimestamp64Micro({hi:Int64})) AS merges
 FROM system.query_log WHERE type='QueryFinish' AND query_kind='Insert' AND user='writer' AND is_initial_query=1
 AND query_start_time_microseconds >= fromUnixTimestamp64Micro({lo:Int64}) AND query_start_time_microseconds < fromUnixTimestamp64Micro({hi:Int64})
 FORMAT JSONEachRow`
	var cost sinkCost
	raw := benchSQL(t, sql, url.Values{"lo": {strconv.FormatInt(c.Start.UnixMicro(), 10)}, "hi": {strconv.FormatInt(c.End.UnixMicro(), 10)}})
	if err := json.Unmarshal(raw, &cost); err != nil {
		t.Fatal(err)
	}
	sample := func(when string) string {
		data, err := os.ReadFile("/reports/" + c.ID + "-usage-" + when + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	usage, err := usageFor(sample("before"), sample("after"), stored)
	if err != nil {
		t.Fatal(err)
	}
	cost.Usage = usage
	return cost
}

func latency(p *float64) string {
	if p == nil {
		return "unknown"
	}
	return fmt.Sprintf("%.2f", *p)
}

// This is a diagnostic. Report overloaded profiles instead of passing them as supported rates.
func TestDelivery(t *testing.T) {
	if *deliveryRate == 0 {
		t.Skip("run via make delivery")
	}
	id := *benchID
	if !regexp.MustCompile("^[a-zA-Z0-9-]{1,48}$").MatchString(id) || *deliveryRate < 2 || *deliverySeconds <= 0 || *deliveryFlush <= 0 {
		t.Fatal("invalid delivery trial")
	}
	d := drill{T: t, call: labCalls(t)}
	var client deliveryClient
	benchRead(t, id, &client)
	if client.ID != id || client.End.Sub(client.Start) != time.Duration(*deliverySeconds)*time.Second {
		t.Fatal("missing or invalid trial")
	}
	data := clientEvidence(t, &client)
	healthy := client.healthy(*deliveryRate, *deliverySeconds)
	for _, project := range []string{"alpha", "beta"} {
		// A ledger overflow invalidates attribution. Raw rejection counters also include heartbeats.
		d.senderMetrics(project)
		stored := map[string]int{}
		const sql = `SELECT event_id,count(),countIf(replica_id != {replica:String} OR deployment_id != 'blue') FROM lab.events WHERE project_id={project:String} AND run_id={run:String}
    AND service='shortener' AND kind='access' GROUP BY event_id FORMAT TabSeparated`
		body := benchSQL(t, sql, url.Values{"project": {project}, "run": {id}, "replica": {project + "-1"}})
		e := data[project]
		for line := range strings.Lines(string(body)) {
			key, raw, ok := strings.Cut(strings.TrimSpace(line), "\t")
			raw, n, ok2 := strings.Cut(raw, "\t")
			wrong, err2 := strconv.Atoi(n)
			if !ok2 || err2 != nil || wrong < 0 {
				t.Fatal("invalid replica count")
			}
			e.Wrong += wrong
			count, err := strconv.Atoi(raw)
			if !ok || err != nil || count < 1 {
				t.Fatal("invalid stored count")
			}
			stored[key] = count
		}
		e.accessCounts = matchAccess(e.IDs, stored, readOutcomes(t, project, id))
		if e.Expected != client.Results[project+"_redirect"].Requests {
			t.Fatal("client report and redirect IDs disagree")
		}
		healthy = healthy && e.passes(*deliverySeconds)
		fmt.Printf("%s %d/%d IDs, %d rejected, %d extra, %d unexplained, %d/%d visible within 2s\n", project, e.Stored, e.Expected, e.Rejected, e.Duplicates, e.Unexplained, e.Timely, e.Samples)
	}
	sink := deliveryCost(t, client, data["alpha"].Stored+data["beta"].Stored)
	fmt.Printf("Dispatch max lag %.2f ms, %d outside window, Beta search p95 %v ms\n", client.MaxDelayMS, client.Outside, latency(client.Results["beta_search"].P95))
	healthy = healthy && sink.Inserts > 0
	benchSave(t, id+"-delivery.json", map[string]any{
		"client": client, "projects": data, "clickhouse": sink, "alpha_rps": *deliveryRate, "flush_ms": *deliveryFlush,
		"meets_targets": healthy, "full_trial": *deliverySeconds >= 60,
	})
	fmt.Printf("%d inserts, %d merges, %d active parts, meets targets: %t\n", sink.Inserts, sink.Merges, sink.Parts, healthy)
}
