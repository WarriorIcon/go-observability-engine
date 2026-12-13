// Record event IDs and delivery outcomes locally so tests can reconcile missing logs.

package telemetry

import (
	"encoding/json"
	"os"
	"sync/atomic"
)

// The ledger records delivery attempts independently of the pipeline under test.
// Any dropped records invalidate the reconciliation for that run.
type ledger struct {
	records chan entry
	done    chan struct{}
	dropped atomic.Uint64
}

type entry struct {
	TS        string            `json:"ts"`
	ProjectID string            `json:"project_id"`
	Stage     string            `json:"stage"`
	EventIDs  []string          `json:"event_ids"`
	Events    []json.RawMessage `json:"events,omitempty"`
	Outcome   string            `json:"outcome,omitempty"`
}

func (l *ledger) open(path string) error {
	if path == "" {
		return nil
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	l.records = make(chan entry, 1024)
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		encoder := json.NewEncoder(file)
		for item := range l.records {
			if err := encoder.Encode(item); err != nil {
				l.dropped.Add(1)
			}
		}
		if err := file.Close(); err != nil {
			l.dropped.Add(1)
		}
	}()
	return nil
}

func (l *ledger) record(item entry) {
	if l.records == nil {
		return
	}
	item.TS = timestamp()
	select {
	case l.records <- item:
	default:
		l.dropped.Add(1)
	}
}

func (l *ledger) close() {
	if l.records != nil {
		close(l.records)
		<-l.done
	}
}
