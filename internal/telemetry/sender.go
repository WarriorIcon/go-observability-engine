// Queue and batch access logs without making redirects wait for a collector or stdout.

package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

const (
	queueSize     = 50
	maxEventBytes = 4 << 10
	batchSize     = 10
	flushAfter    = 100 * time.Millisecond
)

type packet struct {
	id     string
	data   json.RawMessage
	queued time.Time
}

type Sender struct {
	identity Identity
	ledger   ledger

	// Protect admission, shutdown and queue age only. No I/O under this lock.
	mu      sync.Mutex
	queue   chan *packet
	waiting map[*packet]struct{}
	closed  bool
	workers sync.WaitGroup
	cancel  context.CancelFunc
	done    chan struct{}

	responses [3]atomic.Uint64
	inFlight  atomic.Int64
	rejected  atomic.Uint64
	unknown   atomic.Uint64
	failed    atomic.Uint64
}

func newSender(identity Identity) *Sender {
	return &Sender{
		identity: identity,
		queue:    make(chan *packet, queueSize),
		waiting:  make(map[*packet]struct{}),
		done:     make(chan struct{}),
	}
}

// NewStdout serializes newline-delimited JSON through one bounded worker.
// A local write has no downstream acknowledgement or delivery ledger.
func NewStdout(w io.Writer) *Sender {
	s := newSender(Identity{})
	s.start(1, 1, func(_ context.Context, body *bytes.Buffer) string {
		n, err := w.Write(body.Bytes())
		if n > 0 && (err != nil || n != body.Len()) {
			return "unknown"
		}
		if n == 0 {
			return "failed"
		}
		return "written"
	})
	return s
}

func NewSender(identity Identity, endpoint, ledgerPath string) (*Sender, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("invalid Vector endpoint")
	}
	s := newSender(identity)
	if err := s.ledger.open(ledgerPath); err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: 35 * time.Second,
		// A redirect must never replay the POST to a different collector.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	s.start(2, batchSize, func(ctx context.Context, body *bytes.Buffer) string {
		return post(ctx, client, endpoint, body)
	})
	return s, nil
}

type sendBatch func(context.Context, *bytes.Buffer) string

func (s *Sender) start(workers, limit int, send sendBatch) {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	for range workers {
		s.workers.Go(func() { s.run(ctx, limit, send) })
	}
}

func (s *Sender) enqueue(e event) {
	data, err := json.Marshal(e)
	if err != nil || len(data) > maxEventBytes {
		data = nil
	}
	s.admit(e.EventID, data)
}

// A nil payload records a rejection without queuing invalid data for delivery.
func (s *Sender) admit(id string, data json.RawMessage) {
	p := &packet{id: id, data: data, queued: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		s.rejected.Add(1)
		return
	}
	ids := []string{p.id}
	produced := entry{Stage: "produced", ProjectID: s.identity.ProjectID, EventIDs: ids}
	if data != nil {
		produced.Events = []json.RawMessage{data}
	}
	s.ledger.record(produced)
	if data != nil {
		select {
		case s.queue <- p:
			s.waiting[p] = struct{}{}
			return
		default:
		}
	}
	s.rejected.Add(1)
	s.ledger.record(entry{Stage: "rejected", ProjectID: s.identity.ProjectID, EventIDs: ids})
}

func (s *Sender) queueState() (int, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var age time.Duration
	for p := range s.waiting {
		age = max(age, time.Since(p.queued))
	}
	return len(s.waiting), age
}

func (s *Sender) run(ctx context.Context, limit int, send sendBatch) {
	for first := range s.queue {
		var body bytes.Buffer
		ids := make([]string, 0, limit)
		appendPacket := func(p *packet) {
			s.mu.Lock()
			delete(s.waiting, p)
			s.mu.Unlock()
			ids = append(ids, p.id)
			body.Write(p.data)
			body.WriteByte('\n')
		}
		appendPacket(first)
		if limit > 1 {
			timer := time.NewTimer(flushAfter)
		collect:
			for len(ids) < limit {
				select {
				case p, ok := <-s.queue:
					if !ok {
						break collect
					}
					appendPacket(p)
				case <-timer.C:
					break collect
				}
			}
			timer.Stop()
		}
		s.inFlight.Add(1)
		outcome := send(ctx, &body)
		if outcome == "unknown" {
			s.unknown.Add(uint64(len(ids)))
		} else if outcome == "failed" {
			s.failed.Add(uint64(len(ids)))
		}
		s.ledger.record(entry{Stage: "batch", ProjectID: s.identity.ProjectID, EventIDs: ids, Outcome: outcome})
		s.inFlight.Add(-1)
	}
}

// Vector owns retries. The HTTP outcome alone cannot prove per-row visibility.
func post(ctx context.Context, client *http.Client, endpoint string, body *bytes.Buffer) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return "failed"
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	res, err := client.Do(req)
	if err != nil {
		return "unknown"
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return "unknown"
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "failed"
	}
	return "acknowledged"
}

// Close stops admission and drains queued events up to the shutdown deadline.
func (s *Sender) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.queue)
		go func() {
			s.workers.Wait()
			s.cancel()
			s.ledger.close()
			close(s.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		s.cancel()
		return ctx.Err()
	}
}
