// Expose API latency, partial responses and storage timeouts on the operator metrics endpoint.

package httpapi

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

var bounds = [...]float64{.01, .025, .05, .1, .25, .5, 1, 1.5, 2}

type key struct {
	route  string
	status int
}

type distribution struct {
	count   uint64
	sum     float64
	buckets [len(bounds)]uint64
}

type statistics struct {
	mu                                           sync.Mutex
	requests                                     map[key]*distribution
	partial, clickhouseTimeouts, metricsTimeouts uint64
}

func (s *statistics) observe(route string, code int, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.requests == nil {
		s.requests = make(map[key]*distribution)
	}
	k := key{route, code}
	h := s.requests[k]
	if h == nil {
		h = &distribution{}
		s.requests[k] = h
	}
	h.count++
	h.sum += d.Seconds()
	for i, b := range bounds {
		if d.Seconds() <= b {
			h.buckets[i]++
		}
	}
}

func (s *statistics) timeout(store string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if store == "clickhouse" {
		s.clickhouseTimeouts++
	} else {
		s.metricsTimeouts++
	}
}

func (s *statistics) evidence(r incident.Report) {
	// Count each affected store once per request, even if both log reads timed out.
	if r.Logs.Reason == "timeout" || r.Logs.ExamplesReason == "timeout" {
		s.timeout("clickhouse")
	}
	if r.Metrics.Reason == "timeout" || (r.ApplicationMetrics != nil && r.ApplicationMetrics.Reason == "timeout") {
		s.timeout("victoriametrics")
	}
	if r.Partial && r.HasEvidence() {
		s.mu.Lock()
		s.partial++
		s.mu.Unlock()
	}
}

// Metrics belongs on the private operator listener only.
func (s *Server) Metrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	s.stats.mu.Lock()
	counts := make(map[key]distribution, len(s.stats.requests))
	for k, v := range s.stats.requests {
		counts[k] = *v
	}
	p, c, m := s.stats.partial, s.stats.clickhouseTimeouts, s.stats.metricsTimeouts
	s.stats.mu.Unlock()
	fmt.Fprintln(w, "# TYPE logapi_partial_responses_total counter")
	fmt.Fprintf(w, "logapi_partial_responses_total %d\n", p)
	fmt.Fprintln(w, "# TYPE logapi_store_timeouts_total counter")
	fmt.Fprintf(w, "logapi_store_timeouts_total{store=\"clickhouse\"} %d\nlogapi_store_timeouts_total{store=\"victoriametrics\"} %d\n", c, m)
	fmt.Fprintln(w, "# TYPE logapi_requests_total counter")
	for k, h := range counts {
		fmt.Fprintf(w, "logapi_requests_total{route=%q,status=\"%d\"} %d\n", k.route, k.status, h.count)
	}
	fmt.Fprintln(w, "# TYPE logapi_request_duration_seconds histogram")
	for k, h := range counts {
		labels := fmt.Sprintf("route=%q,status=\"%d\"", k.route, k.status)
		for i, b := range bounds {
			fmt.Fprintf(w, "logapi_request_duration_seconds_bucket{%s,le=\"%g\"} %d\n", labels, b, h.buckets[i])
		}
		fmt.Fprintf(w, "logapi_request_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", labels, h.count)
		fmt.Fprintf(w, "logapi_request_duration_seconds_sum{%s} %g\nlogapi_request_duration_seconds_count{%s} %d\n", labels, h.sum, labels, h.count)
	}
}
