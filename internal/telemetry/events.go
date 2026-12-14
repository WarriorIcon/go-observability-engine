// Package telemetry counts redirect outcomes and emits access logs to stdout or Vector.
package telemetry

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"time"
)

// Identity comes from deployment configuration, never from an HTTP caller.
type Identity struct {
	ProjectID    string `json:"project_id,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`
	ReplicaID    string `json:"replica_id,omitempty"`
}

type event struct {
	Identity
	TS         string `json:"ts"`
	Service    string `json:"service"`
	RunID      string `json:"run_id"`
	EventID    string `json:"event_id"`
	RequestID  string `json:"request_id"`
	Kind       string `json:"kind"`
	Reason     string `json:"reason"`
	Status     *int   `json:"status"`
	AppEventID string `json:"app_event_id,omitempty"`
}

func timestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func AccessID(runID, requestID string) string {
	return runID + "-access-" + requestID
}

// Access counts a completed redirect even when no logging capacity remains.
func (s *Sender) Access(runID, requestID string, status int, reason string) {
	s.EdgeAccess(runID, requestID, requestID, status, reason, "")
}

// EdgeAccess keeps event identity distinct from a request ID shared across hops.
func (s *Sender) EdgeAccess(runID, nonce, requestID string, status int, reason, appEventID string) {
	id := AccessID(runID, nonce)
	class := status/100 - 3
	if class < 0 || class >= len(s.responses) {
		// This endpoint only records 3xx, 4xx and 5xx responses.
		s.admit(id, nil)
		return
	}
	s.responses[class].Add(1)
	s.enqueue(event{
		Identity: s.identity, TS: timestamp(), Service: "shortener",
		RunID: runID, RequestID: requestID, EventID: id,
		Kind: "access", Status: &status, Reason: reason, AppEventID: appEventID,
	})
}

// RunHeartbeats uses the same admission and delivery path as access events.
func (s *Sender) RunHeartbeats(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		s.enqueue(event{
			Identity: s.identity, TS: timestamp(), Service: "shortener",
			RunID: "heartbeat", EventID: "heartbeat-" + rand.Text(), Kind: "heartbeat",
		})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// WriteMetrics always exposes all three initialized series, including on idle replicas.
func (s *Sender) WriteMetrics(w io.Writer) {
	fmt.Fprintln(w, "# TYPE redirect_requests_total counter")
	for i := range s.responses {
		fmt.Fprintf(w, "redirect_requests_total{status_class=\"%dxx\"} %d\n", i+3, s.responses[i].Load())
	}
	depth, age := s.queueState()
	gauge := func(name string, value any) {
		fmt.Fprintf(w, "# TYPE %s gauge\n%s %v\n", name, name, value)
	}
	counter := func(name string, value uint64) {
		fmt.Fprintf(w, "# TYPE %s counter\n%s %d\n", name, name, value)
	}
	gauge("telemetry_queue_depth", depth)
	gauge("telemetry_oldest_event_age_seconds", age.Seconds())
	gauge("telemetry_batches_in_flight", s.inFlight.Load())
	counter("telemetry_rejected_total", s.rejected.Load())
	counter("telemetry_unknown_total", s.unknown.Load())
	counter("telemetry_failed_total", s.failed.Load())
	counter("telemetry_ledger_dropped_total", s.ledger.dropped.Load())
}
