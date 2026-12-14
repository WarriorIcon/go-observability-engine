// Command edge fronts one shortener with an internal test port and a browser-facing port.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/httpserver"
	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	upstream, err := url.Parse(os.Getenv("UPSTREAM_URL"))
	if err != nil || (upstream.Scheme != "http" && upstream.Scheme != "https") ||
		upstream.Hostname() == "" || upstream.User != nil || upstream.RawQuery != "" ||
		upstream.Fragment != "" || (upstream.Path != "" && upstream.Path != "/") {
		return errors.New("expected an HTTP origin in UPSTREAM_URL")
	}
	project := os.Getenv("PROJECT_ID")
	if project != "alpha" && project != "beta" {
		return errors.New("expected alpha or beta in PROJECT_ID")
	}
	// Losing the container log reader must not take down the HTTP proxy.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	edge := gateway{
		upstream: upstream, project: project, token: os.Getenv("DEMO_TOKEN"),
		sender: telemetry.NewStdout(os.Stdout),
	}
	go edge.sender.RunHeartbeats(ctx)
	const grace = 8 * time.Second
	deadline := make(chan time.Time, 1)
	context.AfterFunc(ctx, func() { deadline <- time.Now().Add(grace) })
	err = httpserver.Serve(ctx, grace,
		listener(":8080", edge.internal()),
		listener(":8081", edge.browser()),
	)
	stop()
	drain, cancel := context.WithDeadline(context.Background(), <-deadline)
	defer cancel()
	return errors.Join(err, edge.sender.Close(drain))
}

func listener(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: handler, ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 60 * time.Second,
	}
}
