// Check that history reads stay within one project and return only valid, positive error minutes.

package victoriametrics

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

func TestErrorMinutes(t *testing.T) {
	a, _ := access.New("a", "b")
	scope, err := a.Authorize("ben", "b", "beta")
	if err != nil {
		t.Fatal(err)
	}
	w, _ := incident.Select(time.Date(2026, 12, 13, 9, 5, 4, 0, time.UTC), nil)
	end := time.Date(2026, 12, 13, 9, 4, 0, 0, time.UTC)
	start := end.Add(-24*time.Hour + time.Minute)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/v1/query_range" || q.Get("step") != "60s" ||
			q.Get("latency_offset") != "1ms" || q.Get("start") != start.Format(time.RFC3339) ||
			q.Get("end") != end.Format(time.RFC3339) {
			t.Errorf("unexpected history query %s", r.URL)
		}
		expr := q.Get("query")
		if strings.Contains(expr, "shortener-app") {
			t.Errorf("application counters leaked into history: %s", expr)
		}
		const scope = `project_id="beta",job="shortener",service="shortener"`
		for _, part := range []string{
			`redirect_requests_total{` + scope + `,status_class="5xx"}`, `up{` + scope + `}`,
			"sum by (project_id) (increase(failures[60s])) > 0",
			"min_over_time(scrapes[60s])", "duration_over_time(failures[75s], 15)", "resets(failures[60s])",
		} {
			if !strings.Contains(expr, part) {
				t.Errorf("missing %q in %s", part, expr)
			}
		}
		fmt.Fprintf(rw, `{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{"project_id":"beta"},"values":[[%d,"3"],[%d,"0"],[%d,"47"]]}
		]}}`, start.Unix(), start.Add(time.Minute).Unix(), end.Unix())
	}))
	defer srv.Close()
	reader := Reader{URL: srv.URL, Client: srv.Client()}
	if _, err := reader.ErrorMinutes(t.Context(), access.Scope{}, w); !errors.Is(err, access.ErrForbidden) {
		t.Errorf("accepted missing scope: %v", err)
	}
	if _, err := reader.ErrorMinutes(t.Context(), scope, incident.Window{}); err == nil {
		t.Error("accepted invalid window")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid query reached VictoriaMetrics")
	}
	reader.SharedWorkload = true
	got, err := reader.ErrorMinutes(t.Context(), scope, w)
	want := []incident.ErrorMinute{{End: end, ServerErrors: 47}}
	if err != nil || calls.Load() != 1 || !slices.Equal(got, want) {
		t.Fatalf("got %v after %d queries, error %v", got, calls.Load(), err)
	}
}

func TestDecodeHistory(t *testing.T) {
	start := time.Unix(60, 0).UTC()
	end := start.Add(incident.History - time.Minute)
	read := func(raw string) ([]incident.ErrorMinute, error) {
		return decodeHistory(strings.NewReader(raw), "alpha", start, end)
	}
	const empty = `{"status":"success","data":{"resultType":"matrix","result":[]}}`
	if got, err := read(empty); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty result returned %v, %v", got, err)
	}
	const series = `{"metric":{"project_id":"alpha"},"values":[[60,"4"]]}`
	valid := strings.Replace(empty, "[]", "["+series+"]", 1)
	replace := func(values string) string { return strings.Replace(valid, `[60,"4"]`, values, 1) }
	for name, raw := range map[string]string{
		"wrong project":   strings.Replace(valid, "alpha", "beta", 1),
		"extra labels":    strings.Replace(valid, `"alpha"`, `"alpha","instance":"one"`, 1),
		"multiple series": strings.Replace(valid, series, series+","+series, 1),
		"partial":         strings.Replace(valid, `"data"`, `"isPartial":true,"data"`, 1),
		"failure":         strings.Replace(valid, "success", "error", 1),
		"wrong type":      strings.Replace(valid, "matrix", "vector", 1),
		"missing result":  strings.Replace(empty, "[]", "null", 1),
		"trailing data":   valid + "{}",
		"oversize":        valid + strings.Repeat(" ", 128<<10),
		"before start":    replace(`[0,"1"]`),
		"after end":       replace(`[86460,"1"]`),
		"unaligned":       replace(`[61,"1"]`),
		"duplicate":       replace(`[60,"1"],[60,"2"]`),
		"out of order":    replace(`[120,"1"],[60,"2"]`),
		"missing count":   replace(`[60]`),
		"negative":        replace(`[60,"-1"]`),
		"fractional":      replace(`[60,"1.5"]`),
		"nonfinite":       replace(`[60,"NaN"]`),
		"overflow":        replace(`[60,"1e30"]`),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := read(raw); err == nil || got != nil {
				t.Fatalf("accepted malformed history %v, %v", got, err)
			}
		})
	}
}

func TestEveryHistoryMinuteIsReplayable(t *testing.T) {
	users, _ := access.New("a", "b")
	scope, err := users.Authorize("alice", "a", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		start, _ := time.Parse(time.RFC3339, q.Get("start"))
		end, _ := time.Parse(time.RFC3339, q.Get("end"))
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{"project_id":"alpha"},"values":[[%d,"2"],[%d,"1"]]}
		]}}`, start.Unix(), end.Unix())
	}))
	defer srv.Close()
	reader := Reader{URL: srv.URL, Client: srv.Client()}
	for _, offset := range []time.Duration{0, time.Nanosecond, 4 * time.Second, incident.LiveDelay - time.Nanosecond, incident.LiveDelay} {
		now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).Add(offset)
		w, _ := incident.Select(now, nil)
		got, err := reader.ErrorMinutes(t.Context(), scope, w)
		want := 2
		if offset > 0 && offset < incident.LiveDelay {
			want = 1
		}
		if err != nil || len(got) != want {
			t.Errorf("%v: got %v, %v, want %d minutes", now, got, err, want)
		}
		for _, minute := range got {
			if _, err := incident.Select(now, &minute.End); err != nil {
				t.Errorf("%v: replay rejected history link %v", now, minute.End)
			}
		}
	}
}
