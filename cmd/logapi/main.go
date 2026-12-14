// Command logapi connects both data stores to the incident API and serves operator metrics separately.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/clickhouse"
	"github.com/WarriorIcon/go-observability-engine/internal/httpapi"
	"github.com/WarriorIcon/go-observability-engine/internal/httpserver"
	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/victoriametrics"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func listener(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 4 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	accounts, err := access.New(os.Getenv("ALICE_PASSWORD"), os.Getenv("BEN_PASSWORD"))
	if err != nil {
		return err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	shared := os.Getenv("SHARED_WORKLOAD") == "1"
	logs := &clickhouse.Reader{
		SharedWorkload: shared,
		URL:            env("CLICKHOUSE_URL", "http://clickhouse:8123"),
		User:           env("CLICKHOUSE_USER", "reader"),
		Password:       os.Getenv("CLICKHOUSE_PASSWORD"),
		Client:         client,
	}
	if logs.Password == "" {
		return errors.New("CLICKHOUSE_PASSWORD is required")
	}
	vm := &victoriametrics.Reader{SharedWorkload: shared, URL: env("VICTORIA_URL", "http://victoriametrics:8428"), Client: client}
	api := httpapi.New(accounts, logs, incident.Service{Events: logs, Counters: vm, SharedWorkload: shared}, vm)
	ops := http.NewServeMux()
	ops.HandleFunc("GET /metrics", api.Metrics)
	public, private := listener(":8080", api.Handler()), listener(":9090", ops)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return httpserver.Serve(ctx, 3*time.Second, public, private)
}
