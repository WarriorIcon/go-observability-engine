// Package clickhouse reads project logs, recent errors and delivery heartbeats over HTTP.
package clickhouse

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

type Reader struct {
	URL, User, Password string
	Client              *http.Client
	SharedWorkload      bool
}

const appIDPattern = `^[A-Z2-7]{26,64}$`

var appID = regexp.MustCompile(appIDPattern)

const columns = `SELECT toUnixTimestamp64Milli(ts) AS unix_ms, project_id, service, run_id,
event_id, request_id, deployment_id, replica_id, kind, status, reason`

const scope = `
FROM lab.events
WHERE project_id = {project:String} AND service = {service:String}
AND ts >= {start:DateTime64(3, 'UTC')} AND ts < {end:DateTime64(3, 'UTC')}`

type mode int

const (
	search mode = iota
	examples
	heartbeat
)

func (r *Reader) Search(ctx context.Context, q logsearch.Query) ([]logsearch.Event, error) {
	return r.query(ctx, q, search)
}

func (r *Reader) Examples(ctx context.Context, q logsearch.Query) ([]logsearch.Event, error) {
	return r.query(ctx, q, examples)
}

func (r *Reader) Heartbeat(ctx context.Context, q logsearch.Query) (*time.Time, error) {
	beats, err := r.query(ctx, q, heartbeat)
	if err != nil || len(beats) == 0 {
		return nil, err
	}
	return &beats[0].TS, nil
}

// ClickHouse stores millisecond timestamps. Rounding both boundaries up keeps
// [start,end) correct for RFC3339 input with sub-millisecond precision.
func bound(t time.Time) string {
	return t.UTC().Add(time.Millisecond - time.Nanosecond).Truncate(time.Millisecond).Format("2006-01-02 15:04:05.000")
}

func (r *Reader) query(ctx context.Context, q logsearch.Query, m mode) ([]logsearch.Event, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	params := url.Values{
		"param_project": {q.Scope.Project()}, "param_service": {q.Service},
		"param_start": {bound(q.Start)}, "param_end": {bound(q.End)},
		"max_bytes_to_read": {"67108864"}, "read_overflow_mode": {"throw"},
		"max_execution_time": {"1"}, "wait_end_of_query": {"1"},
	}
	// Only edge access events use payload for the upstream response ID.
	// Never select an opaque payload, especially on benchmark searches.
	withAppID := r.SharedWorkload && q.Service == "shortener" && m != heartbeat
	stmt, limit := columns, 100
	if withAppID {
		stmt += `, if(kind = 'access', extract(payload, '` + appIDPattern + `'), '') AS app_event_id`
	}
	stmt += scope
	switch m {
	case examples:
		stmt += " AND status >= 500 AND status < 600"
		limit = 10
	case heartbeat:
		stmt += " AND kind = 'heartbeat'"
		limit = 1
	case search:
		if q.Deployment != "" {
			stmt += " AND deployment_id = {deployment:String}"
			params.Set("param_deployment", q.Deployment)
		}
		if q.EventID != "" {
			stmt += " AND event_id = {event:String}"
			params.Set("param_event", q.EventID)
			limit = 1
		}
	}
	stmt += " ORDER BY ts DESC, event_id DESC LIMIT 1 BY project_id, event_id LIMIT " + strconv.Itoa(limit) + " FORMAT JSONEachRow"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(r.URL, "/")+"/?"+params.Encode(), strings.NewReader(stmt))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", r.User)
	req.Header.Set("X-ClickHouse-Key", r.Password)
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, errors.New("log query rejected")
	}
	body := &io.LimitedReader{R: resp.Body, N: 2 << 20}
	decoder := json.NewDecoder(body)
	rows := make([]logsearch.Event, 0, limit)
	for {
		var row struct {
			logsearch.Event
			Millis json.Number `json:"unix_ms"`
		}
		if err := decoder.Decode(&row); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		ms, err := row.Millis.Int64()
		if err != nil {
			return nil, err
		}
		row.TS = time.UnixMilli(ms).UTC()
		if row.Project != q.Scope.Project() || row.Service != q.Service ||
			row.TS.Before(q.Start) || !row.TS.Before(q.End) || len(rows) >= limit ||
			(q.EventID != "" && row.EventID != q.EventID) || (q.Deployment != "" && row.Deployment != q.Deployment) {
			return nil, errors.New("out-of-scope event")
		}
		if !withAppID || row.Kind != "access" || !appID.MatchString(row.AppEventID) {
			row.AppEventID = ""
		}
		rows = append(rows, row.Event)
	}
	if body.N == 0 {
		return nil, errors.New("log response too large")
	}
	return rows, nil
}
