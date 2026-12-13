// Check that the API and metrics servers release both ports and finish shutdown on time.

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/httpserver"
)

const loopback = "127.0.0.1:0"

func TestServeReleasesPublicPortWhenPrivateBindFails(t *testing.T) {
	occupied, err := net.Listen("tcp", loopback)
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	reserved, err := net.Listen("tcp", loopback)
	if err != nil {
		t.Fatal(err)
	}
	addr := reserved.Addr().String()
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = httpserver.Serve(ctx, time.Second, listener(addr, nil), listener(occupied.Addr().String(), nil))
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("private bind error = %v, want address in use", err)
	}
	reused, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("public port still held: %v", err)
	}
	reused.Close()
}

// BaseContext exposes the actual ephemeral ports once Serve owns each listener.
func startPair(t *testing.T, grace time.Duration, handler http.Handler) (context.CancelFunc, []net.Listener, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan net.Listener, 2)
	public, private := listener(loopback, handler), listener(loopback, handler)
	for _, server := range []*http.Server{public, private} {
		server.BaseContext = func(ln net.Listener) context.Context {
			ready <- ln
			return context.Background()
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Serve(ctx, grace, public, private)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		waitForExit(t, done)
	})
	var listeners []net.Listener
	for range 2 {
		select {
		case ln := <-ready:
			listeners = append(listeners, ln)
		case err := <-done:
			t.Fatalf("serve exited before startup: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for server startup")
		}
	}
	return cancel, listeners, done
}

func waitForExit(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for both servers to stop")
		return nil
	}
}

func TestServeCancellation(t *testing.T) {
	cancel, listeners, done := startPair(t, time.Second, http.NotFoundHandler())
	cancel()
	if err := waitForExit(t, done); err != nil {
		t.Fatalf("normal shutdown: %v", err)
	}
	for _, ln := range listeners {
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
		if err == nil {
			conn.Close()
			t.Fatal("listener still accepting connections after shutdown")
		}
	}
}

func TestServeListenerFailure(t *testing.T) {
	_, listeners, done := startPair(t, time.Second, http.NotFoundHandler())
	if err := listeners[0].Close(); err != nil {
		t.Fatal(err)
	}
	if err := waitForExit(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("listener error = %v, want net.ErrClosed", err)
	}
}

func TestServeDeadlineClosesActiveRequest(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(stopped)
	})
	cancel, listeners, done := startPair(t, 50*time.Millisecond, handler)
	client := &http.Client{Timeout: 3 * time.Second}
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		resp, err := client.Get("http://" + listeners[0].Addr().String())
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-requestDone:
		t.Fatal("request failed to reach handler")
	}
	cancel()
	if err := waitForExit(t, done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v, want deadline exceeded", err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("active request survived forced shutdown")
	}
	<-requestDone
}
