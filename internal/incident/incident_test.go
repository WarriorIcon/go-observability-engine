// Check when evidence is usable, including zero traffic, stale probes and reader timeouts.

package incident

import (
	"context"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

func TestWindow(t *testing.T) {
	now := time.Date(2026, 12, 12, 14, 29, 0, 0, time.UTC)
	w, err := Select(now, nil)
	if err != nil || w.Mode != "live" || w.End.Sub(w.Start) != time.Minute || now.Sub(w.End) != 10*time.Second {
		t.Fatal(w, err)
	}
	for _, age := range []time.Duration{10 * time.Second, 24 * time.Hour} {
		end := now.Add(-age)
		if got, err := Select(now, &end); err != nil || got.Mode != "historical" || !got.End.Equal(end) {
			t.Fatal(got, err)
		}
	}
}

func TestInvalidWindowDoesNotReachReaders(t *testing.T) {
	end := time.Date(2026, 12, 12, 14, 29, 0, 0, time.UTC)
	for _, duration := range []time.Duration{-time.Minute, 0, time.Minute - time.Nanosecond, 2 * time.Minute} {
		w := Window{Start: end.Add(-duration), End: end}
		if w.Validate() == nil {
			t.Errorf("accepted duration %v", duration)
		}
		// No readers are installed. An invalid window must fail before any read.
		r := (Service{}).Investigate(t.Context(), access.Scope{}, w)
		if r.HasEvidence() || !r.Partial || r.Metrics.Reason != "invalid_window" || r.Logs.Reason != "invalid_window" {
			t.Errorf("duration %v returned %+v", duration, r)
		}
	}
}

func TestHasEvidence(t *testing.T) {
	var zero int64
	for _, tt := range []struct {
		name   string
		report Report
		want   bool
	}{
		{"missing count", Report{Metrics: Metrics{Total: nil}}, false},
		{"application only", Report{ApplicationMetrics: &Metrics{Total: &zero}}, true},
		{"application unknown", Report{ApplicationMetrics: &Metrics{State: "unknown"}}, false},
		{"zero requests", Report{Metrics: Metrics{Total: &zero}}, true},
		{"probe passed", Report{Database: Database{State: "passed"}}, true},
		{"probe failed", Report{Database: Database{State: "failed"}}, true},
		{"probe stale", Report{Database: Database{State: "unknown", Reason: "probe_stale"}}, false},
		{"current empty logs", Report{Logs: Logs{State: "current", Examples: []logsearch.Event{}}}, true},
		{"stale empty logs", Report{Logs: Logs{State: "stale", Examples: []logsearch.Event{}}}, false},
		{"stale logs with example", Report{Logs: Logs{State: "stale", Examples: []logsearch.Event{{EventID: "example"}}}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.report.HasEvidence(); got != tt.want {
				t.Errorf("HasEvidence() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestProbeIsIndependentOfCounters(t *testing.T) {
	end := time.Date(2026, 12, 12, 14, 29, 0, 0, time.UTC)
	fresh, stale := end.Add(-MaxAge), end.Add(-MaxAge-time.Millisecond)
	o := Observations{Counters: Counters{LastScrape: &fresh}, ExporterScrape: &fresh, ProbeTime: &fresh, ExporterOK: true}
	m, db := classifyMetrics(end, o, nil)
	if db.State != "failed" || m.State != "current" || m.ErrorFraction != nil || *m.Total != 0 {
		t.Fatal(m, db)
	}
	o.ProbeOK, o.ProbeTime = true, &stale
	if _, db := classifyMetrics(end, o, nil); db.State != "unknown" || db.Reason != "probe_stale" {
		t.Fatal(db)
	}
	o.ProbeTime, o.ExporterOK = &fresh, false
	if _, db := classifyMetrics(end, o, nil); db.State != "unknown" || db.Reason != "exporter_down" {
		t.Fatal(db)
	}
	o.ExporterOK, o.CountersReason = true, "coverage_gap"
	if m, db := classifyMetrics(end, o, nil); db.State != "passed" || m.Total != nil || m.ErrorFraction != nil {
		t.Fatal(m, db)
	}
}

type synchronizedReaders struct{ arrived chan time.Time }

func (f synchronizedReaders) wait(ctx context.Context) error {
	deadline, _ := ctx.Deadline()
	select {
	case f.arrived <- deadline:
		return context.DeadlineExceeded
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f synchronizedReaders) Examples(ctx context.Context, _ logsearch.Query) ([]logsearch.Event, error) {
	return nil, f.wait(ctx)
}

func (f synchronizedReaders) Heartbeat(ctx context.Context, _ logsearch.Query) (*time.Time, error) {
	return nil, f.wait(ctx)
}

func (f synchronizedReaders) Observe(ctx context.Context, _ access.Scope, w Window) (Observations, error) {
	deadline, ok := ctx.Deadline()
	for range 2 {
		select {
		case other := <-f.arrived:
			if !ok || !other.Equal(deadline) {
				return Observations{}, context.DeadlineExceeded
			}
		case <-ctx.Done():
			return Observations{}, ctx.Err()
		}
	}
	return Observations{Counters: Counters{LastScrape: &w.End, Redirects: 2, ServerErrors: 1}}, nil
}

func TestReadersRunConcurrentlyAndFailIndependently(t *testing.T) {
	f := synchronizedReaders{make(chan time.Time)}
	s := Service{Events: f, Counters: f}
	window, _ := Select(time.Now(), nil)
	r := s.Investigate(t.Context(), access.Scope{}, window)
	if !r.Partial || !r.HasEvidence() || r.Logs.Reason != "timeout" || r.Logs.ExamplesReason != "timeout" ||
		r.Logs.Examples != nil || r.Metrics.Total == nil || *r.Metrics.Total != 3 {
		t.Fatalf("%+v", r)
	}
}
