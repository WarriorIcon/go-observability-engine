// Handle link creation and redirects, and record why each redirect succeeded or failed.

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/links"
	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

const databaseTimeout = 750 * time.Millisecond

var identifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type linkStore interface {
	Ready(context.Context) error
	Create(context.Context, string) (string, error)
	Lookup(context.Context, string) (string, error)
}

type shortener struct {
	store  linkStore
	sender *telemetry.Sender
	faults bool
}

func (s shortener) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), databaseTimeout)
		defer cancel()
		if err := s.store.Ready(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.sender.WriteMetrics(w)
	})
	s.registerLinks(mux)
	return mux
}

func (s shortener) registerLinks(mux *http.ServeMux) {
	mux.HandleFunc("POST /links", s.create)
	mux.HandleFunc("GET /r/{code}", s.redirect)
}

func (s shortener) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Destination string `json:"destination"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF || in.Destination == "" {
		http.Error(w, "expected a single destination", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), databaseTimeout)
	defer cancel()
	code, err := s.store.Create(ctx, in.Destination)
	if errors.Is(err, links.ErrDestination) {
		http.Error(w, links.ErrDestination.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "link creation unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"code": code})
}

func (s shortener) redirect(w http.ResponseWriter, r *http.Request) {
	// Go's GET route also accepts HEAD. Keep the experiment strictly GET-only.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "use GET", http.StatusMethodNotAllowed)
		return
	}
	runID, requestID := "live", rand.Text()
	if s.faults {
		if id := r.Header.Get("X-Run-ID"); identifier.MatchString(id) {
			runID = id
		}
		if id := r.Header.Get("X-Request-ID"); identifier.MatchString(id) {
			requestID = id
		}
	}
	w.Header().Set("X-Event-ID", telemetry.AccessID(runID, requestID))
	w.Header().Set("Cache-Control", "no-store")
	status, reason := s.resolve(w, r)
	w.WriteHeader(status)
	s.sender.Access(runID, requestID, status, reason)
}

func (s shortener) resolve(w http.ResponseWriter, r *http.Request) (int, string) {
	code := r.PathValue("code")
	if code == "__fault" && s.faults {
		return http.StatusServiceUnavailable, "test_fault"
	}
	if !identifier.MatchString(code) {
		return http.StatusNotFound, "not_found"
	}
	ctx, cancel := context.WithTimeout(r.Context(), databaseTimeout)
	defer cancel()
	destination, err := s.store.Lookup(ctx, code)
	switch {
	// A link created through the local form may be unavailable on the workload listener.
	case errors.Is(err, links.ErrNotFound), errors.Is(err, links.ErrDestination):
		return http.StatusNotFound, "not_found"
	case err != nil:
		return http.StatusServiceUnavailable, "db_lookup_failed"
	default:
		w.Header().Set("Location", destination)
		return http.StatusTemporaryRedirect, "redirect"
	}
}
