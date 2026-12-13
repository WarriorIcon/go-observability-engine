// Compare Vector batch sizes using ClickHouse insert counts, missing IDs and time to visibility.

package integration

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	benchID    = flag.String("bench-id", "", "trial or comparison ID in /reports")
	benchBatch = flag.Int("bench-batch", 0, "trial batch size, zero compares the four completed trials")
	benchQuick = flag.Bool("bench-quick", false, "short verification run")
)

func TestBench(t *testing.T) {
	if *benchID == "" {
		t.Skip("run via make bench")
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9-]{1,48}$`).MatchString(*benchID) {
		t.Fatal("invalid benchmark ID")
	}
	switch *benchBatch {
	case 50, 500:
		measureTrial(t, *benchID, *benchBatch)
	case 0:
		compareTrials(t, *benchID)
	default:
		t.Fatal("expected 50 or 500")
	}
}

func benchRead(t *testing.T, name string, result any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("/reports", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, result); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

func benchSave(t *testing.T, name string, result any) {
	t.Helper()
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("/reports", name), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s\n%s", name, data)
}

func benchSQL(t *testing.T, query string, params url.Values) []byte {
	t.Helper()
	q := url.Values{"output_format_json_quote_64bit_integers": {"0"}, "wait_end_of_query": {"1"}}
	for k, v := range params {
		q["param_"+k] = v
	}
	req, err := http.NewRequest("POST", "http://clickhouse:8123/?"+q.Encode(), strings.NewReader(query))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("operator", os.Getenv("CH_ADMIN"))
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("ClickHouse HTTP %d: %.500s", resp.StatusCode, body)
	}
	return body
}

type trialTraffic struct {
	ID         string    `json:"run_id"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Sent       int       `json:"sent"`
	Missed     int       `json:"missed"`
	Offered    float64   `json:"offered_eps"`
	Unknown    int       `json:"unknown"`
	Samples    int       `json:"samples"`
	Visible    int       `json:"visible_by_2s"`
	Visibility bool      `json:"visibility_pass"`
	P95        *float64  `json:"p95_ms"`
}

type trialStats struct {
	Traffic    trialTraffic `json:"traffic"`
	Quick      bool         `json:"practice"`
	Batch      int          `json:"batch_max_events"`
	Through    time.Time    `json:"measured_through"`
	Inserts    int          `json:"inserts"`
	Written    int          `json:"written_rows"`
	InsertMS   int          `json:"sum_insert_ms"`
	MaxMS      int          `json:"max_insert_ms"`
	Parts      int          `json:"active_parts_after_drain"`
	Merges     int          `json:"completed_merges"`
	PerInsert  float64      `json:"rows_per_insert"`
	PerSecond  float64      `json:"inserts_per_second_including_drain"`
	Physical   int          `json:"physical_rows"`
	Duplicates int          `json:"extra_copies"`
	Missing    int          `json:"missing_ids"`
	Unexpected int          `json:"unexpected_ids"`
	Pass       bool         `json:"pass"`
}

func measureTrial(t *testing.T, id string, batch int) {
	var result trialStats
	benchRead(t, id, &result.Traffic)
	client := result.Traffic
	if client.ID != id || !client.End.After(client.Start) {
		t.Fatal("missing or invalid client report")
	}
	result.Batch, result.Quick, result.Through = batch, *benchQuick, time.Now().UTC()
	benchSQL(t, "SYSTEM FLUSH LOGS", nil)
	// This trial has one writer restricted to INSERT on lab.events. No application
	// traffic runs. The warm-up completed before the lower time bound.
	const sql = `SELECT count() AS inserts, sum(written_rows) AS written_rows,
  sum(query_duration_ms) AS sum_insert_ms, max(query_duration_ms) AS max_insert_ms,
  (SELECT count() FROM system.parts WHERE active AND database = 'lab' AND table = 'events') AS active_parts_after_drain,
  (SELECT count() FROM system.part_log WHERE database = 'lab' AND table = 'events'
    AND event_type = 'MergeParts' AND error = 0
    AND event_time_microseconds BETWEEN fromUnixTimestamp64Micro({lo:Int64}) AND fromUnixTimestamp64Micro({hi:Int64})) AS completed_merges
FROM system.query_log
WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND user = 'writer' AND is_initial_query = 1
  AND query_start_time_microseconds >= fromUnixTimestamp64Micro({lo:Int64})
  AND event_time_microseconds <= fromUnixTimestamp64Micro({hi:Int64})
FORMAT JSONEachRow`
	stats := benchSQL(t, sql, url.Values{
		"lo": {strconv.FormatInt(client.Start.UnixMicro(), 10)},
		"hi": {strconv.FormatInt(result.Through.UnixMicro(), 10)},
	})
	if err := json.Unmarshal(stats, &result); err != nil {
		t.Fatal(err)
	}
	if result.Inserts > 0 {
		result.PerInsert = float64(result.Written) / float64(result.Inserts)
		result.PerSecond = float64(result.Inserts) / result.Through.Sub(client.Start).Seconds()
	}
	expected, err := os.ReadFile(filepath.Join("/reports", id+".ids"))
	if err != nil {
		t.Fatal(err)
	}
	stored := benchSQL(t, `SELECT event_id, count() FROM lab.events
WHERE project_id='alpha' AND service='bench' AND run_id={run:String}
GROUP BY event_id FORMAT TabSeparated`, url.Values{"run": {id}})
	if err := os.WriteFile(filepath.Join("/reports", id+"-stored.tsv"), stored, 0600); err != nil {
		t.Fatal(err)
	}
	if err := result.reconcile(expected, stored); err != nil {
		t.Fatal(err)
	}
	// Transport timeouts remain visible even when all affected IDs reached storage.
	result.Pass = client.Visibility && client.Missed == 0 && result.Missing == 0 && result.Unexpected == 0 &&
		client.Sent > 0 && result.Inserts > 0 && result.Written == result.Physical
	benchSave(t, id+"-measured.json", result)
}

func (r *trialStats) reconcile(expected, stored []byte) error {
	missing := map[string]bool{}
	for _, id := range strings.Fields(string(expected)) {
		missing[id] = true
	}
	if len(missing) != r.Traffic.Sent {
		return fmt.Errorf("expected %d distinct submitted IDs, read %d", r.Traffic.Sent, len(missing))
	}
	for _, line := range bytes.Split(bytes.TrimSpace(stored), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		id, copies, ok := strings.Cut(string(line), "\t")
		n, err := strconv.Atoi(copies)
		if !ok || err != nil || n < 1 {
			return fmt.Errorf("invalid stored event count")
		}
		r.Physical += n
		r.Duplicates += n - 1
		if !missing[id] {
			r.Unexpected++
		}
		delete(missing, id)
	}
	r.Missing = len(missing)
	return nil
}

type trialPair struct {
	Batch   int `json:"batch_max_events"`
	Passed  int `json:"trials_passed"`
	Inserts int `json:"total_inserts"`
}

func chooseTrial(a, b trialPair) string {
	switch {
	case a.Passed != 2 && b.Passed != 2:
		return "Neither setting passed both trials. Check offered load, ID reconciliation and visibility."
	case a.Passed == 2 && b.Passed == 2 && a.Inserts == b.Inserts:
		return "Both passed with the same insert count. Compare actual rows per insert and flush timing."
	case a.Passed != 2 || b.Passed == 2 && b.Inserts < a.Inserts:
		a = b
	}
	return fmt.Sprintf("Prefer batch.max_events=%d. It passed twice and minimizes inserts among qualifying settings.", a.Batch)
}

func compareTrials(t *testing.T, id string) {
	pairs := []trialPair{{Batch: 50}, {Batch: 500}}
	for i := range pairs {
		for round := 1; round <= 2; round++ {
			testID := fmt.Sprintf("%s-%d-%d", id, round, pairs[i].Batch)
			var r trialStats
			benchRead(t, testID+"-measured", &r)
			if r.Traffic.ID != testID || r.Quick != *benchQuick || r.Batch != pairs[i].Batch {
				t.Fatalf("invalid report for trial %s", testID)
			}
			pairs[i].Inserts += r.Inserts
			if r.Pass {
				pairs[i].Passed++
			}
		}
	}
	var comparison []map[string]any
	for _, rate := range []int{10, 100} {
		var drive struct {
			Results map[string]json.RawMessage `json:"results"`
		}
		benchRead(t, fmt.Sprintf("%s-alpha-%d", id, rate), &drive)
		if drive.Results["beta_search"] == nil || drive.Results["alpha_redirect"] == nil {
			t.Fatal("missing workload evidence")
		}
		comparison = append(comparison, map[string]any{"alpha_target_rps": rate, "beta_search_rps": 2, "results": drive.Results})
	}
	decision := chooseTrial(pairs[0], pairs[1])
	if *benchQuick {
		decision = "Short run only. Repeat at full duration before choosing a setting."
	}
	benchSave(t, id+"-comparison.json", map[string]any{
		"series": id, "practice": *benchQuick, "settings": pairs, "decision": decision, "isolation": comparison,
	})
}

func TestTrialAccounting(t *testing.T) {
	r := trialStats{Traffic: trialTraffic{Sent: 2}}
	if err := r.reconcile([]byte("id1\nid2\n"), []byte("id2\t2\n")); err != nil {
		t.Fatal(err)
	}
	if r.Missing != 1 || r.Duplicates != 1 || r.Physical != 2 {
		t.Errorf("duplicate masked missing ID: %+v", r)
	}
	a, b := trialPair{50, 2, 100}, trialPair{500, 1, 10}
	if !strings.Contains(chooseTrial(a, b), "=50.") {
		t.Error("a lower insert count cannot excuse a failed trial")
	}
}
