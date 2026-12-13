// Package httpserver starts a service's HTTP listeners together and drains them under one deadline.
package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

// Serve binds every port before accepting requests. A listener failure stops the whole service.
func Serve(ctx context.Context, grace time.Duration, servers ...*http.Server) error {
	if len(servers) == 0 {
		return errors.New("at least one HTTP server is required")
	}
	listeners := make([]net.Listener, 0, len(servers))
	for _, server := range servers {
		ln, err := net.Listen("tcp", server.Addr)
		if err != nil {
			for _, bound := range listeners {
				err = errors.Join(err, bound.Close())
			}
			return fmt.Errorf("listen on %s: %w", server.Addr, err)
		}
		listeners = append(listeners, ln)
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	served := make(chan error, len(servers))
	for i, server := range servers {
		log.Printf("HTTP listening on %s", listeners[i].Addr())
		go func() {
			err := server.Serve(listeners[i])
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			served <- err
			stop()
		}()
	}
	<-ctx.Done()

	drain, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	drained := make(chan error, len(servers))
	for _, server := range servers {
		go func() {
			err := server.Shutdown(drain)
			if err != nil {
				err = errors.Join(err, server.Close())
			}
			drained <- err
		}()
	}
	var err error
	for range servers {
		err = errors.Join(err, <-drained, <-served)
	}
	return err
}
