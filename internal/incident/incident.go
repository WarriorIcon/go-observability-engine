// Package incident combines counters, database probes and log evidence for one minute.
package incident

import (
	"context"
	"errors"
	"time"

	"go-observability-engine/internal/access"
	"go-observability-engine/internal/logsearch"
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
	Project  string   `json:"project_id"`
	Service  string   `json:"service"`
	Partial  bool     `json:"partial"`
	Metrics  Metrics  `json:"metrics"`
	Database Database `json:"database"`
	Logs     Logs     `json:"logs"`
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

type Logs struct {
	State         string            `json:"state"`
	Reason        string            `json:"reason,omitempty"`
	LastHeartbeat *time.Time        `json:"last_heartbeat"`
	Examples      []logsearch.Event `json:"examples"`
}

// HasEvidence includes observed failures, a known zero count and historical
// examples even if the latest heartbeat is stale.
func (r Report) HasEvidence() bool {
	return r.Metrics.Total != nil || r.Database.State == "passed" || r.Database.State == "failed" ||
		r.Logs.State == "current" || len(r.Logs.Examples) > 0
}

// Observations retain a fresh database sample even if the counter query fails.
type Observations struct {
	LastScrape                            *time.Time
	CountersReason                        string
	Redirects, ClientErrors, ServerErrors int64
	ExporterScrape, ProbeTime             *time.Time
	ExporterOK, ProbeOK                   bool
}

type LogReader interface {
	Evidence(context.Context, logsearch.Query) ([]logsearch.Event, *time.Time, error)
}

type MetricsReader interface {
	Observe(context.Context, access.Scope, Window) (Observations, error)
}

type Service struct {
	Events   LogReader
	Counters MetricsReader
}

func (s Service) Investigate(ctx context.Context, scope access.Scope, window Window) Report {
	result := Report{Window: window, Project: scope.Project(), Service: "shortener"}
	if err := window.Validate(); err != nil {
		result.Partial = true
		result.Metrics = Metrics{State: "unavailable", Reason: "invalid_window"}
		result.Database = Database{State: "unknown", Reason: "invalid_window"}
		result.Logs = Logs{State: "unavailable", Reason: "invalid_window"}
		return result
	}
	// Sibling contexts isolate a dependency failure while honoring client cancellation.
	logsReady := make(chan Logs, 1)
	go func() {
		read, cancel := context.WithTimeout(ctx, ReadTimeout)
		defer cancel()
		rows, heartbeat, err := s.Events.Evidence(read, logsearch.Query{
			Scope: scope, Service: "shortener", Start: window.Start, End: window.End,
		})
		logsReady <- classifyLogs(window.End, rows, heartbeat, err)
	}()
	read, cancel := context.WithTimeout(ctx, ReadTimeout)
	samples, err := s.Counters.Observe(read, scope, window)
	cancel()
	result.Metrics, result.Database = classifyMetrics(window.End, samples, err)
	result.Logs = <-logsReady
	result.Partial = result.Metrics.State != "current" || result.Database.State == "unknown" || result.Logs.State != "current"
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

func classifyLogs(end time.Time, examples []logsearch.Event, heartbeat *time.Time, err error) Logs {
	if err != nil {
		return Logs{State: "unavailable", Reason: readReason(err)}
	}
	if examples == nil {
		examples = []logsearch.Event{}
	}
	logs := Logs{State: "current", Examples: examples, LastHeartbeat: heartbeat}
	if !fresh(end, heartbeat) {
		logs.State, logs.Reason = "stale", "heartbeat_expired"
		if heartbeat == nil {
			logs.Reason = "heartbeat_missing"
		}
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
	m := Metrics{State: "unknown", LastScrape: o.LastScrape, Reason: o.CountersReason}
	if m.Reason != "" {
		if m.Reason == "timeout" || m.Reason == "read_failed" {
			m.State = "unavailable"
		}
		return m, db
	}
	if !fresh(end, o.LastScrape) {
		m.Reason = "scrape_stale"
		return m, db
	}
	total := o.Redirects + o.ClientErrors + o.ServerErrors
	m.State = "current"
	m.Total, m.Redirects, m.ClientErrors, m.ServerErrors = &total, &o.Redirects, &o.ClientErrors, &o.ServerErrors
	if total > 0 {
		fraction := float64(o.ServerErrors) / float64(total)
		m.ErrorFraction = &fraction
	}
	return m, db
}
