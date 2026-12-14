// Command shortener serves PostgreSQL-backed links with standalone or demo telemetry.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/lib/pq"

	"github.com/WarriorIcon/go-observability-engine/internal/httpserver"
	"github.com/WarriorIcon/go-observability-engine/internal/links"
	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

func main() {
	standalone := flag.Bool("standalone", false, "write access logs to stdout and disable demo controls")
	flag.Parse()
	if err := run(*standalone); err != nil {
		log.Fatal(err)
	}
}

// Keep the demo strict. A missing Vector endpoint must never silently disable its checks.
func demoSender() (*telemetry.Sender, error) {
	identity := telemetry.Identity{
		ProjectID:    os.Getenv("PROJECT_ID"),
		DeploymentID: os.Getenv("DEPLOYMENT_ID"),
		ReplicaID:    os.Getenv("REPLICA_ID"),
	}
	if identity.DeploymentID == "" {
		identity.DeploymentID = "blue"
	}
	if !identifier.MatchString(identity.ProjectID) || !identifier.MatchString(identity.DeploymentID) ||
		!identifier.MatchString(identity.ReplicaID) {
		return nil, errors.New("expected safe PROJECT_ID, DEPLOYMENT_ID and REPLICA_ID labels")
	}
	return telemetry.NewSender(identity, os.Getenv("VECTOR_URL"), os.Getenv("LEDGER_PATH"))
}

func standaloneSender() *telemetry.Sender {
	// A lost stdout reader should increment the failed-write counter, not kill the server.
	signal.Ignore(syscall.SIGPIPE)
	return telemetry.NewStdout(os.Stdout)
}

func run(standalone bool) error {
	if os.Getenv("DATABASE_URL") == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		return errors.New("invalid PostgreSQL configuration")
	}
	defer db.Close()
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app := shortener{store: links.Store{DB: db}}
	if standalone {
		app.sender = standaloneSender()
	} else {
		app.sender, err = demoSender()
		if err != nil {
			return err
		}
		app.faults = os.Getenv("ENABLE_FAULTS") == "true"
		go app.sender.RunHeartbeats(ctx)
		log.Printf("starting shortener project=%s", os.Getenv("PROJECT_ID"))
	}
	servers := []*http.Server{listener(":8080", app.routes())}
	if dashboard := os.Getenv("LOCAL_DASHBOARD_URL"); !standalone && dashboard != "" {
		browser := app
		browser.store = links.Store{DB: db, AllowPublicDomains: true}
		servers = append(servers, listener(":8081", browser.browserRoutes(os.Getenv("PROJECT_ID"), dashboard)))
	}
	// Share the original eight-second shutdown budget across HTTP and telemetry.
	const grace = 8 * time.Second
	deadline := make(chan time.Time, 1)
	context.AfterFunc(ctx, func() { deadline <- time.Now().Add(grace) })
	err = httpserver.Serve(ctx, grace, servers...)
	stop()

	drain, cancel := context.WithDeadline(context.Background(), <-deadline)
	defer cancel()
	return errors.Join(err, app.sender.Close(drain))
}

func listener(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}
