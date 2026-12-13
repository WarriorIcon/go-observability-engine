// Check for scrape gaps and counter resets, then verify counts across replicas.

package victoriametrics

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

func TestCoverageRejectsGapsAndResets(t *testing.T) {
	w, _ := incident.Select(time.Date(2026, 12, 12, 14, 29, 0, 0, time.UTC), nil)
	p := func(seconds int, n float64) point { return point{w.Start.Add(time.Duration(seconds) * time.Second), n} }
	for _, tt := range []struct {
		points []point
		reason string
	}{
		{nil, "missing_series"},
		{[]point{p(1, 1), p(5, 2)}, "missing_baseline"},
		{[]point{p(-10, 1), p(6, 2)}, "coverage_gap"},
		{[]point{p(-1, 2), p(5, 1)}, "counter_reset"},
		{[]point{p(0, 0), p(15, 0), p(30, 0), p(44, 0)}, "coverage_gap"},
		{[]point{p(-6, 50), p(-1, 0), p(14, 1), p(29, 2), p(43, 3), p(58, 4)}, ""},
	} {
		if got := checkSeries(tt.points, w); got != tt.reason {
			t.Errorf("%v: got %q, expected %q", tt.points, got, tt.reason)
		}
	}
}

func TestRejectInvalidWindowBeforeQuery(t *testing.T) {
	a, _ := access.New("a", "b")
	scope, err := a.Authorize("alice", "a", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	w, _ := incident.Select(time.Now(), nil)
	w.Start = w.Start.Add(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid interval reached VictoriaMetrics")
	}))
	defer srv.Close()
	r := Reader{URL: srv.URL, Client: srv.Client()}
	if _, err := r.Observe(t.Context(), scope, w); err == nil {
		t.Error("accepted a 59-second incident window")
	}
}

func TestRawSamplesAndPerReplicaIncreases(t *testing.T) {
	w, _ := incident.Select(time.Date(2026, 12, 12, 14, 29, 0, 0, time.UTC), nil)
	a, _ := access.New("a", "b")
	scope, err := a.Authorize("alice", "a", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	labelsFor := func(job, instance, name, class string) labels {
		return labels{Name: name, Project: "alpha", Service: job, Job: job, Instance: instance, Class: class}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		enc := json.NewEncoder(rw)
		switch r.URL.Path {
		case "/api/v1/export":
			for _, m := range q["match[]"] {
				if !strings.Contains(m, `project_id="alpha"`) {
					t.Errorf("missing selector: %s", m)
				}
			}
			if len(q["match[]"]) != 2 || q.Get("start") != w.Start.Add(-15*time.Second).Format(time.RFC3339Nano) {
				t.Errorf("bad bounds: %s", q.Encode())
			}
			emit := func(l labels, value int, age int) {
				enc.Encode(map[string]any{"metric": l, "values": []int{value}, "timestamps": []int64{w.End.Add(-time.Duration(age) * time.Second).UnixMilli()}})
			}
			emit(labelsFor("postgres", "db", "postgresql_up", ""), 0, 7)
			emit(labelsFor("postgres", "db", "up", ""), 1, 2)
			for _, replica := range []string{"one", "two"} {
				emit(labelsFor("shortener", replica, "up", ""), 1, 3)
				for _, class := range classes {
					for age := 3; age <= 63; age += 5 {
						emit(labelsFor("shortener", replica, counter, class), 63-age, age)
					}
				}
			}
		case "/api/v1/query":
			if q.Get("time") != w.End.Format(time.RFC3339Nano) || q.Get("latency_offset") != "1ms" ||
				!strings.Contains(q.Get("query"), `project_id="alpha"`) || !strings.Contains(q.Get("query"), "[60s]") {
				t.Errorf("unexpected instant query: %s", q.Encode())
			}
			var results []any
			for _, replica := range []string{"one", "two"} {
				for class, n := range map[string]string{"3xx": "240", "4xx": "0", "5xx": "60"} {
					results = append(results, map[string]any{"metric": labelsFor("shortener", replica, "", class), "value": []any{w.End.Unix(), n}})
				}
			}
			enc.Encode(map[string]any{"status": "success", "data": map[string]any{"result": results}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	reader := Reader{URL: srv.URL, Client: srv.Client()}
	got, err := reader.Observe(t.Context(), scope, w)
	if err != nil || got.CountersReason != "" || got.Redirects != 480 || got.ServerErrors != 120 ||
		got.ProbeOK || !got.ExporterOK || got.ProbeTime == nil || w.End.Sub(*got.ProbeTime) != 7*time.Second {
		t.Fatalf("got %+v, %v", got, err)
	}
}
