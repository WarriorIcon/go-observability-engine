// Check that a stalled collector leaves redirects responsive and dropped events countable.

package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func closeSender(t *testing.T, s *Sender) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAccessStatusBoundaries(t *testing.T) {
	var delivered atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows := bufio.NewScanner(r.Body)
		for rows.Scan() {
			var e event
			if err := json.Unmarshal(rows.Bytes(), &e); err != nil || e.Status == nil || *e.Status < 300 || *e.Status >= 600 {
				t.Errorf("unexpected event %s", rows.Bytes())
			}
			delivered.Add(1)
		}
		if err := rows.Err(); err != nil {
			t.Error(err)
		}
	}))
	defer collector.Close()
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := NewSender(Identity{ProjectID: "alpha"}, collector.URL, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{-1, 0, 200, 299, 300, 399, 400, 499, 500, 599, 600} {
		s.Access("trial", fmt.Sprint(status), status, "test")
	}
	closeSender(t, s)
	for i := range s.responses {
		if n := s.responses[i].Load(); n != 2 {
			t.Errorf("counted %d responses for %dxx, want 2", n, i+3)
		}
	}
	if delivered.Load() != 6 || s.rejected.Load() != 5 {
		t.Fatalf("delivered %d, rejected %d, want 6 and 5", delivered.Load(), s.rejected.Load())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rejected []string
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var row entry
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		if row.Stage == "rejected" {
			rejected = append(rejected, row.EventIDs...)
		}
	}
	want := []string{"trial-access--1", "trial-access-0", "trial-access-200", "trial-access-299", "trial-access-600"}
	if !slices.Equal(rejected, want) {
		t.Errorf("rejection ledger %v, want %v", rejected, want)
	}
}

func TestStalledSinkDoesNotBlockOrHideDrops(t *testing.T) {
	var batches, events atomic.Int32
	stalled := make(chan struct{}, 2)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Error("expected an NDJSON POST")
		}
		rows := 0
		scanner := bufio.NewScanner(r.Body)
		for scanner.Scan() {
			rows++
			var e event
			if err := json.Unmarshal(scanner.Bytes(), &e); err != nil || e.ProjectID != "alpha" || e.Kind != "access" {
				t.Errorf("bad access event %s", scanner.Bytes())
			}
		}
		if scanner.Err() != nil || rows < 1 || rows > batchSize {
			t.Errorf("bad batch size %d or scan error %v", rows, scanner.Err())
		}
		events.Add(int32(rows))
		if batches.Add(1) <= 2 {
			stalled <- struct{}{}
			<-release
		}
	}))
	defer collector.Close()
	defer resume()
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := NewSender(Identity{ProjectID: "alpha"}, collector.URL, path)
	if err != nil {
		t.Fatal(err)
	}
	// Put exactly one event in each worker, then block both acknowledgements.
	for i := range 2 {
		s.Access("drill", fmt.Sprint(i), 307, "redirect")
		select {
		case <-stalled:
		case <-time.After(2 * time.Second):
			t.Fatal("a worker did not POST on its flush deadline")
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range queueSize + 1 {
			s.Access("drill", fmt.Sprint(i+2), 307, "redirect")
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("redirect logging waited for an acknowledgement")
	}
	if n, age := s.queueState(); n != queueSize || age <= 0 {
		t.Fatalf("queued %d, age %s", n, age)
	}
	var metrics bytes.Buffer
	s.WriteMetrics(&metrics)
	for _, want := range []string{
		`redirect_requests_total{status_class="3xx"} 53`, "telemetry_batches_in_flight 2",
		"telemetry_rejected_total 1", "telemetry_queue_depth 50",
	} {
		if !strings.Contains(metrics.String(), want+"\n") {
			t.Errorf("missing %s in %s", want, metrics.String())
		}
	}
	resume()
	closeSender(t, s)
	if events.Load() != 52 || s.ledger.dropped.Load() != 0 {
		t.Fatalf("delivered %d, lost ledger records %d", events.Load(), s.ledger.dropped.Load())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var row entry
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		counts[row.Stage] += len(row.EventIDs)
		switch row.Stage {
		case "produced":
			if len(row.Events) != 1 {
				t.Error("missing replay record")
			}
		case "batch":
			if row.Outcome != "acknowledged" {
				t.Errorf("outcome = %q", row.Outcome)
			}
		case "rejected":
			if row.EventIDs[0] != "drill-access-52" {
				t.Errorf("unexpected rejected event %v", row.EventIDs)
			}
		}
	}
	if counts["produced"] != 53 || counts["rejected"] != 1 || counts["batch"] != 52 {
		t.Fatalf("mismatched ledger %v", counts)
	}
}

func TestSenderDoesNotResubmitAnUncertainOrFailedBatch(t *testing.T) {
	for _, outcome := range []string{"unknown", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			var calls atomic.Int32
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if outcome == "unknown" {
					// The sink accepted the request but its response was cut short.
					w.Header().Set("Content-Length", "5")
					w.WriteHeader(200)
					return
				}
				w.WriteHeader(503)
			}))
			defer collector.Close()
			s, err := NewSender(Identity{ProjectID: "alpha"}, collector.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			s.Access("demo", "1", 503, "test_fault")
			s.Access("demo", "2", 307, strings.Repeat("x", maxEventBytes))
			closeSender(t, s)
			if calls.Load() != 1 || s.rejected.Load() != 1 {
				t.Fatalf("wanted one HTTP request and one oversized rejection, got %d and %d", calls.Load(), s.rejected.Load())
			}
			if outcome == "unknown" && s.unknown.Load() != 1 || outcome == "failed" && s.failed.Load() != 1 {
				t.Errorf("unknown=%d failed=%d", s.unknown.Load(), s.failed.Load())
			}
		})
	}
}

func TestHeartbeatSharesSenderAndDoesNotCountAsRedirect(t *testing.T) {
	received := make(chan event, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		received <- e
	}))
	defer collector.Close()
	s, err := NewSender(Identity{ProjectID: "alpha"}, collector.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.RunHeartbeats(ctx)
	select {
	case e := <-received:
		if e.Kind != "heartbeat" || e.Status != nil || e.EventID == "" || e.Service != "shortener" {
			t.Errorf("unexpected heartbeat %+v", e)
		}
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", e.TS); err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no heartbeat")
	}
	cancel()
	closeSender(t, s)
	for i := range s.responses {
		if s.responses[i].Load() != 0 {
			t.Fatalf("heartbeat changed status class %d", i+3)
		}
	}
}
