// Find completed minutes with observed shortener errors for the incident history links.

package victoriametrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

// ErrorMinutes returns navigation hints, newest first. Missing minutes can mean
// missing evidence. Opening a minute still runs the full incident checks.
func (r *Reader) ErrorMinutes(ctx context.Context, scope access.Scope, w incident.Window) ([]incident.ErrorMinute, error) {
	if !scope.Valid() {
		return nil, access.ErrForbidden
	}
	if err := w.Validate(); err != nil {
		return nil, err
	}
	// query_range includes both ends. Each timestamp closes one complete minute.
	end := w.End.UTC().Truncate(time.Minute)
	start := end.Add(-incident.History + time.Minute)
	params := url.Values{
		"query":          {historyQuery(scope.Project())},
		"start":          {start.Format(time.RFC3339)},
		"end":            {end.Format(time.RFC3339)},
		"step":           {"60s"},
		"latency_offset": {"1ms"},
	}
	body, err := r.get(ctx, "/api/v1/query_range", params)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	minutes, err := decodeHistory(body, scope.Project(), start, end)
	if err != nil {
		return nil, err
	}
	// The live delay and rounding can put the oldest end just outside
	// the replay window. Check against the exact same clock as the report.
	return slices.DeleteFunc(minutes, func(m incident.ErrorMinute) bool {
		_, err := incident.Select(w.QueriedAt, &m.End)
		return err != nil
	}), nil
}

func historyQuery(project string) string {
	// Only customer-facing responses drive history. A forwarded request
	// can also appear in shortener-app, but it is still one attempt.
	short := selector(project, "shortener")
	// Apply increase before summing replicas. Require a minute of coverage
	// including the baseline allowance. duration_over_time skips gaps over MaxAge.
	return fmt.Sprintf(`WITH (
  failures = %s{%s,status_class="5xx"},
  scrapes = up{%s}
)
(sum by (project_id) (increase(failures[60s])) > 0)
  and (min by (project_id) (min_over_time(scrapes[60s])) == 1)
  and (min by (project_id) (duration_over_time(failures[%ds], %d)) >= 60)
  and (max by (project_id) (resets(failures[60s])) == 0)`,
		counter, short, short, (time.Minute+incident.MaxAge)/time.Second, incident.MaxAge/time.Second)
}

func decodeHistory(body io.Reader, project string, start, end time.Time) ([]incident.ErrorMinute, error) {
	// One aggregated project series of at most 1,440 timestamp/count pairs.
	const maxBytes = 128 << 10
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	var reply struct {
		Status  string `json:"status"`
		Partial bool   `json:"isPartial"`
		Data    struct {
			Type   string `json:"resultType"`
			Result []struct {
				Metric map[string]string   `json:"metric"`
				Values [][]json.RawMessage `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	invalid := errors.New("invalid error history")
	if len(raw) > maxBytes || json.Unmarshal(raw, &reply) != nil || reply.Status != "success" ||
		reply.Partial || reply.Data.Type != "matrix" || reply.Data.Result == nil || len(reply.Data.Result) > 1 {
		return nil, invalid
	}
	minutes := []incident.ErrorMinute{}
	if len(reply.Data.Result) == 0 {
		return minutes, nil
	}
	item := reply.Data.Result[0]
	if len(item.Metric) != 1 || item.Metric["project_id"] != project || item.Values == nil ||
		len(item.Values) > int(incident.History/time.Minute) {
		return nil, invalid
	}
	previous := start.Unix() - 60
	for _, pair := range item.Values {
		var ts int64
		var value string
		if len(pair) != 2 || json.Unmarshal(pair[0], &ts) != nil || json.Unmarshal(pair[1], &value) != nil ||
			ts%60 != 0 || ts <= previous || ts > end.Unix() {
			return nil, invalid
		}
		previous = ts
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 || n > 1<<53 || math.Trunc(n) != n {
			return nil, invalid
		}
		if n > 0 {
			minutes = append(minutes, incident.ErrorMinute{End: time.Unix(ts, 0).UTC(), ServerErrors: int64(n)})
		}
	}
	slices.Reverse(minutes)
	return minutes, nil
}
