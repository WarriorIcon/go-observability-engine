// Package victoriametrics checks scrape coverage and reads request counts and database probe results.
package victoriametrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

type Reader struct {
	URL            string
	Client         *http.Client
	SharedWorkload bool
}

const counter = "redirect_requests_total"

var classes = [...]string{"3xx", "4xx", "5xx"}

type series struct{ instance, name string }
type point struct {
	at    time.Time
	value float64
}
type samples map[series][]point

func selector(project, service string) string {
	return fmt.Sprintf(`project_id="%s",job="%s",service="%s"`, project, service, service)
}

func (r *Reader) Observe(ctx context.Context, scope access.Scope, w incident.Window) (incident.Observations, error) {
	if !scope.Valid() {
		return incident.Observations{}, access.ErrForbidden
	}
	if err := w.Validate(); err != nil {
		return incident.Observations{}, err
	}
	// A Scope contains a project from the static membership map, never raw query text.
	project := scope.Project()
	short := selector(project, "shortener")
	db := selector(project, "postgres")
	selectors := url.Values{
		"match[]": {"{" + short + `,__name__=~"up|redirect_requests_total"}`, "{" + db + `,__name__=~"up|postgresql_up"}`},
		"start":   {w.Start.Add(-incident.MaxAge).Format(time.RFC3339Nano)},
		"end":     {w.End.Format(time.RFC3339Nano)},
	}
	if r.SharedWorkload {
		selectors.Add("match[]", "{"+selector(project, "shortener-app")+`,__name__=~"up|redirect_requests_total"}`)
	}
	raw, err := r.export(ctx, selectors, project)
	if err != nil {
		return incident.Observations{}, err
	}
	// One export verifies coverage for both hops. Query their increases
	// independently so a timeout or gap at one hop preserves the other.
	result := raw["postgres"].probe()
	var reads sync.WaitGroup
	if r.SharedWorkload {
		reads.Go(func() {
			result.Application = r.counters(ctx, w, project, "shortener-app", raw["shortener-app"])
		})
	}
	result.Counters = r.counters(ctx, w, project, "shortener", raw["shortener"])
	reads.Wait()
	return result, nil
}

func (r *Reader) counters(ctx context.Context, w incident.Window, project, service string, raw samples) incident.Counters {
	targets, stamp, reason := raw.coverage(w)
	result := incident.Counters{LastScrape: stamp, CountersReason: reason}
	if reason != "" {
		return result
	}

	// increase applies to each series separately. Do not sum raw counters across replicas.
	// v1.128 rejects a zero HTTP offset. Its 1ms minimum is below our 10s live lag.
	seconds := w.End.Sub(w.Start) / time.Second
	params := url.Values{"query": {fmt.Sprintf("increase(%s{%s}[%ds])", counter, selector(project, service), seconds)},
		"time": {w.End.Format(time.RFC3339Nano)}, "step": {"5s"}, "latency_offset": {"1ms"}}
	counts, err := r.increases(ctx, params, project, service, targets)
	if err != nil {
		result.CountersReason = "read_failed"
		if errors.Is(err, context.DeadlineExceeded) {
			result.CountersReason = "timeout"
		}
		return result
	}
	result.Redirects, result.ClientErrors, result.ServerErrors = counts["3xx"], counts["4xx"], counts["5xx"]
	return result
}

func (r *Reader) get(ctx context.Context, path string, params url.Values) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.URL, "/")+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, errors.New("metrics query rejected")
	}
	return resp.Body, nil
}

type labels struct {
	Name     string `json:"__name__"`
	Project  string `json:"project_id"`
	Service  string `json:"service"`
	Job      string `json:"job"`
	Instance string `json:"instance"`
	Class    string `json:"status_class"`
}

func (r *Reader) export(ctx context.Context, params url.Values, project string) (map[string]samples, error) {
	body, err := r.get(ctx, "/api/v1/export", params)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	limit := &io.LimitedReader{R: body, N: 1 << 20}
	decoder := json.NewDecoder(limit)
	// Instance labels can coincide across services.
	data := map[string]samples{"shortener": {}, "postgres": {}}
	if r.SharedWorkload {
		data["shortener-app"] = samples{}
	}
	for {
		var line struct {
			Metric     labels     `json:"metric"`
			Values     []*float64 `json:"values"`
			Timestamps []int64    `json:"timestamps"`
		}
		if err := decoder.Decode(&line); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		l := line.Metric
		if l.Project != project || l.Job != l.Service || data[l.Job] == nil || len(line.Values) != len(line.Timestamps) {
			return nil, errors.New("invalid metrics export")
		}
		key := series{l.Instance, l.Name}
		switch {
		case l.Job == "postgres" && (l.Name == "up" || l.Name == "postgresql_up"):
			// The scrape configuration uses one database exporter per project.
			key.instance = ""
		case l.Job != "postgres" && l.Name == counter && slices.Contains(classes[:], l.Class):
			key.name = l.Class
		case l.Job != "postgres" && l.Name == "up":
		default:
			return nil, errors.New("unexpected metric")
		}
		for i, n := range line.Values {
			if n == nil {
				continue
			}
			data[l.Job][key] = append(data[l.Job][key], point{time.UnixMilli(line.Timestamps[i]).UTC(), *n})
		}
	}
	if limit.N == 0 {
		return nil, errors.New("metrics export too large")
	}
	for _, job := range data {
		for _, points := range job {
			// The export endpoint may split a series over multiple rows.
			sort.SliceStable(points, func(i, j int) bool { return points[i].at.Before(points[j].at) })
		}
	}
	return data, nil
}

func (s samples) probe() incident.Observations {
	var o incident.Observations
	if p := s[series{"", "up"}]; len(p) > 0 {
		latest := p[len(p)-1]
		o.ExporterScrape, o.ExporterOK = &latest.at, latest.value == 1
	}
	if p := s[series{"", "postgresql_up"}]; len(p) > 0 {
		latest := p[len(p)-1]
		if latest.value == 0 || latest.value == 1 {
			o.ProbeTime, o.ProbeOK = &latest.at, latest.value == 1
		}
	}
	return o
}

// A single incomplete replica makes the aggregate unreliable.
func (s samples) coverage(w incident.Window) (map[string]bool, *time.Time, string) {
	targets := map[string]bool{}
	for k := range s {
		targets[k.instance] = true
	}
	if len(targets) == 0 {
		return nil, nil, "missing_series"
	}
	var oldest *time.Time
	for instance := range targets {
		up := s[series{instance, "up"}]
		if len(up) == 0 {
			return nil, nil, "missing_scrape"
		}
		last := up[len(up)-1]
		if oldest == nil || last.at.Before(*oldest) {
			oldest = &last.at
		}
		if last.value != 1 {
			return nil, oldest, "scrape_failed"
		}
		if w.End.Sub(last.at) > incident.MaxAge {
			return nil, oldest, "scrape_stale"
		}
		for _, class := range classes {
			if reason := checkSeries(s[series{instance, class}], w); reason != "" {
				return nil, oldest, reason
			}
		}
	}
	return targets, oldest, ""
}

func checkSeries(points []point, w incident.Window) string {
	if len(points) == 0 {
		return "missing_series"
	}
	i := sort.Search(len(points), func(i int) bool { return points[i].at.After(w.Start) }) - 1
	if i < 0 || w.Start.Sub(points[i].at) > incident.MaxAge {
		return "missing_baseline"
	}
	previous := points[i]
	for _, p := range points[i+1:] {
		if p.at.Sub(previous.at) > incident.MaxAge {
			return "coverage_gap"
		}
		if p.value < previous.value {
			return "counter_reset"
		}
		previous = p
	}
	if w.End.Sub(previous.at) > incident.MaxAge {
		return "coverage_gap"
	}
	return ""
}

func (r *Reader) increases(ctx context.Context, params url.Values, project, service string, targets map[string]bool) (map[string]int64, error) {
	body, err := r.get(ctx, "/api/v1/query", params)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var reply struct {
		Status  string `json:"status"`
		Partial bool   `json:"isPartial"`
		Data    struct {
			Result []struct {
				Metric labels            `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&reply); err != nil {
		return nil, err
	}
	invalid := errors.New("incomplete counter result")
	if reply.Status != "success" || reply.Partial {
		return nil, invalid
	}
	counts := map[string]int64{"3xx": 0, "4xx": 0, "5xx": 0}
	seen := map[series]bool{}
	for _, item := range reply.Data.Result {
		l := item.Metric
		key := series{l.Instance, l.Class}
		_, known := counts[l.Class]
		if l.Project != project || l.Job != service || l.Service != service ||
			!targets[l.Instance] || !known || seen[key] || len(item.Value) != 2 {
			return nil, invalid
		}
		var value string
		if json.Unmarshal(item.Value[1], &value) != nil {
			return nil, invalid
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 || n > 1<<53 || math.Trunc(n) != n {
			return nil, invalid
		}
		counts[l.Class] += int64(n)
		seen[key] = true
	}
	if len(seen) != len(targets)*len(classes) {
		return nil, invalid
	}
	return counts, nil
}
