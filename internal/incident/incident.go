// Package incident combines counters, database probes and log evidence for one minute.
package incident

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

const (
	windowDuration = time.Minute
	ReadTimeout    = time.Second
	LiveDelay      = 10 * time.Second
	MaxAge         = 15 * time.Second
	History        = 24 * time.Hour
)

// Window uses the same clock for both readers, including when one is offline.
type Window struct {
	Mode      string    `json:"mode"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	QueriedAt time.Time `json:"queried_at"`
}

// Validate guards against manually constructed windows that would compare
// different intervals across the log and counter readers.
func (w Window) Validate() error {
	if w.Start.IsZero() || w.End.IsZero() || w.End.Sub(w.Start) != windowDuration {
		return errors.New("invalid incident window")
	}
	return nil
}

func Select(now time.Time, requestedEnd *time.Time) (Window, error) {
	now = now.UTC()
	end, mode := now.Add(-LiveDelay), "live"
	if requestedEnd != nil {
		if requestedEnd.After(end) || requestedEnd.Before(now.Add(-History)) {
			return Window{}, errors.New("end must be between 24 hours and 10 seconds ago")
		}
		end, mode = requestedEnd.UTC(), "historical"
	}
	return Window{Mode: mode, Start: end.Add(-windowDuration), End: end, QueriedAt: now}, nil
}

// ErrorMinute points to a completed minute with a positive 5xx counter increase.
// The full report checks scrape coverage and retrieves the corresponding logs.
type ErrorMinute struct {
	End          time.Time `json:"end"`
	ServerErrors int64     `json:"server_errors"`
}

type Report struct {
	Window
	Project string `json:"project_id"`
	Service string `json:"service"`
	Partial bool   `json:"partial"`
	// Metrics always counts client-visible responses. In shared mode a request
	// can be observed at both hops. Never add the two totals together.
	Metrics            Metrics  `json:"metrics"`
	MetricsSource      string   `json:"metrics_source,omitempty"`
	ApplicationMetrics *Metrics `json:"application_metrics,omitempty"`
	Database           Database `json:"database"`
	Logs               Logs     `json:"logs"`
}

type Metrics struct {
	State         string     `json:"state"`
	Reason        string     `json:"reason,omitempty"`
	LastScrape    *time.Time `json:"last_scrape"`
	Total         *int64     `json:"total"`
	Redirects     *int64     `json:"redirects"`
	ClientErrors  *int64     `json:"client_errors"`
	ServerErrors  *int64     `json:"server_errors"`
	ErrorFraction *float64   `json:"error_fraction"`
}

type Database struct {
	State      string     `json:"state"`
	Reason     string     `json:"reason,omitempty"`
	ObservedAt *time.Time `json:"observed_at"`
	LastScrape *time.Time `json:"last_scrape"`
}

// Logs reports delivery freshness separately from the examples query.
// Examples is nil on failure and an empty slice on a successful search with no matches.
type Logs struct {
	State          string            `json:"state"`
	Reason         string            `json:"reason,omitempty"`
	LastHeartbeat  *time.Time        `json:"last_heartbeat"`
	Examples       []logsearch.Event `json:"examples"`
	ExamplesReason string            `json:"examples_reason,omitempty"`
}

// HasEvidence includes observed failures, a known zero count and historical
// examples even if the latest heartbeat is stale.
func (r Report) HasEvidence() bool {
	return r.Metrics.Total != nil || (r.ApplicationMetrics != nil && r.ApplicationMetrics.Total != nil) ||
		r.Database.State == "passed" || r.Database.State == "failed" ||
		r.Logs.State == "current" || len(r.Logs.Examples) > 0
}

// Counters describes one observation point and its own scrape coverage.
type Counters struct {
	LastScrape                            *time.Time
	CountersReason                        string
	Redirects, ClientErrors, ServerErrors int64
}

// Observations retain each hop and the database probe independently.
type Observations struct {
	Counters
	Application               Counters
	ExporterScrape, ProbeTime *time.Time
	ExporterOK, ProbeOK       bool
}

type LogReader interface {
	Examples(context.Context, logsearch.Query) ([]logsearch.Event, error)
	Heartbeat(context.Context, logsearch.Query) (*time.Time, error)
}

type MetricsReader interface {
	Observe(context.Context, access.Scope, Window) (Observations, error)
}

type Service struct {
	Events         LogReader
	Counters       MetricsReader
	SharedWorkload bool
}

func (s Service) Investigate(ctx context.Context, scope access.Scope, window Window) Report {
	result := Report{Window: window, Project: scope.Project(), Service: "shortener"}
	if s.SharedWorkload {
		result.MetricsSource = "edge"
	}
	if err := window.Validate(); err != nil {
		result.Partial = true
		result.Metrics = Metrics{State: "unavailable", Reason: "invalid_window"}
		if s.SharedWorkload {
			result.ApplicationMetrics = &Metrics{State: "unavailable", Reason: "invalid_window"}
		}
		result.Database = Database{State: "unknown", Reason: "invalid_window"}
		result.Logs = Logs{State: "unavailable", Reason: "invalid_window", ExamplesReason: "invalid_window"}
		return result
	}
	// A slow query must not consume another query's budget. All three reads
	// share a deadline and client cancellation, but each can fail independently.
	read, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	q := logsearch.Query{Scope: scope, Service: result.Service, Start: window.Start, End: window.End}
	var rows []logsearch.Event
	var beat *time.Time
	var rowsErr, beatErr error
	var logs sync.WaitGroup
	logs.Go(func() { rows, rowsErr = s.Events.Examples(read, q) })
	logs.Go(func() { beat, beatErr = s.Events.Heartbeat(read, q) })
	samples, err := s.Counters.Observe(read, scope, window)
	logs.Wait()

	result.Metrics, result.Database = classifyMetrics(window.End, samples, err)
	if s.SharedWorkload {
		app := classifyCounters(window.End, samples.Application, err)
		result.ApplicationMetrics = &app
	}
	result.Logs = classifyLogs(window.End, rows, rowsErr, beat, beatErr)
	result.Partial = result.Metrics.State != "current" || result.Database.State == "unknown" ||
		(result.ApplicationMetrics != nil && result.ApplicationMetrics.State != "current") ||
		result.Logs.State != "current" || result.Logs.Examples == nil
	return result
}

func readReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "read_failed"
}

func fresh(end time.Time, observed *time.Time) bool {
	return observed != nil && !observed.After(end) && end.Sub(*observed) <= MaxAge
}

func classifyLogs(end time.Time, examples []logsearch.Event, examplesErr error, heartbeat *time.Time, heartbeatErr error) Logs {
	var logs Logs
	switch {
	case examplesErr != nil:
		logs.ExamplesReason = readReason(examplesErr)
	case examples == nil:
		logs.Examples = []logsearch.Event{}
	default:
		logs.Examples = examples
	}

	if heartbeatErr != nil {
		logs.State, logs.Reason = "unavailable", readReason(heartbeatErr)
		return logs
	}
	logs.LastHeartbeat = heartbeat
	switch {
	case heartbeat == nil:
		logs.State, logs.Reason = "stale", "heartbeat_missing"
	case !fresh(end, heartbeat):
		logs.State, logs.Reason = "stale", "heartbeat_expired"
	default:
		logs.State = "current"
	}
	return logs
}

func classifyMetrics(end time.Time, o Observations, err error) (Metrics, Database) {
	if err != nil {
		reason := readReason(err)
		return Metrics{State: "unavailable", Reason: reason}, Database{State: "unknown", Reason: reason}
	}
	db := Database{State: "unknown", ObservedAt: o.ProbeTime, LastScrape: o.ExporterScrape}
	switch {
	case !fresh(end, o.ExporterScrape):
		db.Reason = "exporter_stale"
	case !o.ExporterOK:
		db.Reason = "exporter_down"
	case !fresh(end, o.ProbeTime):
		db.Reason = "probe_stale"
	case o.ProbeOK:
		db.State = "passed"
	default:
		db.State = "failed"
	}
	return classifyCounters(end, o.Counters, nil), db
}

func classifyCounters(end time.Time, o Counters, err error) Metrics {
	if err != nil {
		return Metrics{State: "unavailable", Reason: readReason(err)}
	}
	m := Metrics{State: "unknown", LastScrape: o.LastScrape, Reason: o.CountersReason}
	if m.Reason != "" {
		if m.Reason == "timeout" || m.Reason == "read_failed" {
			m.State = "unavailable"
		}
		return m
	}
	if !fresh(end, o.LastScrape) {
		m.Reason = "scrape_stale"
		return m
	}
	total := o.Redirects + o.ClientErrors + o.ServerErrors
	m.State = "current"
	m.Total, m.Redirects, m.ClientErrors, m.ServerErrors = &total, &o.Redirects, &o.ClientErrors, &o.ServerErrors
	if total > 0 {
		fraction := float64(o.ServerErrors) / float64(total)
		m.ErrorFraction = &fraction
	}
	return m
}
