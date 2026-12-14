// Verify bounded stdout logging when the container runtime stops consuming logs.

package telemetry

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"
)

func TestStdoutBackpressure(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	sender := NewStdout(writer)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range queueSize + batchSize + 1 {
			sender.Access("live", fmt.Sprint(i), 307, "redirect")
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a blocked log pipe blocked the producer")
	}
	if sender.rejected.Load() == 0 || sender.responses[0].Load() != queueSize+batchSize+1 {
		t.Fatal("backpressure must reject logs and still count all redirects")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sender.Close(ctx); err != context.Canceled {
		t.Fatalf("expected bounded shutdown with a stalled pipe, got %v", err)
	}
	reader.Close()
	closeSender(t, sender)
	if sender.failed.Load() == 0 || sender.failed.Load()+sender.rejected.Load() != sender.responses[0].Load() {
		t.Fatal("write failures and rejected logs must account for every attempt")
	}
}

type shortWriter struct{ calls int }

func (w *shortWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == 1 {
		return len(p) / 2, io.ErrShortWrite
	}
	return len(p), nil
}

func TestStdoutPartialWriteIsUncertain(t *testing.T) {
	var w shortWriter
	s := NewStdout(&w)
	s.Access("live", "first", 307, "redirect")
	s.Access("live", "second", 307, "redirect")
	closeSender(t, s)
	if w.calls != 2 || s.unknown.Load() != 1 || s.failed.Load() != 0 {
		t.Fatal("a partial write should affect only the record in progress")
	}
}
