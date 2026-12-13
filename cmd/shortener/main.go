// Command shortener starts one project's URL shortener with PostgreSQL storage and a Vector log sender.
package main

import (
	"context"
	"database/sql"
	"errors"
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
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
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
		return errors.New("expected safe PROJECT_ID, DEPLOYMENT_ID and REPLICA_ID labels")
	}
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

	sender, err := telemetry.NewSender(identity, os.Getenv("VECTOR_URL"), os.Getenv("LEDGER_PATH"))
	if err != nil {
		return err
	}
	app := shortener{
		store:  links.Store{DB: db},
		sender: sender,
		faults: os.Getenv("ENABLE_FAULTS") == "true",
	}
	servers := []*http.Server{listener(":8080", app.routes())}
	if dashboard := os.Getenv("LOCAL_DASHBOARD_URL"); dashboard != "" {
		browser := app
		browser.store = links.Store{DB: db, AllowPublicDomains: true}
		servers = append(servers, listener(":8081", browser.browserRoutes(identity.ProjectID, dashboard)))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go sender.RunHeartbeats(ctx)
	log.Printf("starting shortener project=%s", identity.ProjectID)
	// Share the original eight-second shutdown budget across HTTP and telemetry.
	const grace = 8 * time.Second
	deadline := make(chan time.Time, 1)
	context.AfterFunc(ctx, func() { deadline <- time.Now().Add(grace) })
	err = httpserver.Serve(ctx, grace, servers...)
	stop()

	drain, cancel := context.WithDeadline(context.Background(), <-deadline)
	defer cancel()
	return errors.Join(err, sender.Close(drain))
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
