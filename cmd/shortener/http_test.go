// Use a fake link store to check redirect responses, failure reasons and what enters the logs.

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WarriorIcon/go-observability-engine/internal/links"
	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

type testStore struct {
	t           *testing.T
	failure     error
	destination string
}

func (s *testStore) Ready(ctx context.Context) error {
	s.t.Helper()
	if _, ok := ctx.Deadline(); !ok {
		s.t.Error("unbounded database operation")
	}
	return s.failure
}

func (s *testStore) Create(ctx context.Context, destination string) (string, error) {
	if destination != s.destination {
		return "", links.ErrDestination
	}
	return "private-code", s.Ready(ctx)
}

func (s *testStore) Lookup(ctx context.Context, code string) (string, error) {
	if err := s.Ready(ctx); err != nil {
		return "", err
	}
	if code != "private-code" {
		return "", links.ErrNotFound
	}
	return s.destination, nil
}

func TestRedirectEvidenceAndFailureClassification(t *testing.T) {
	events := make(chan []byte, 10)
	vector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scan := bufio.NewScanner(r.Body)
		for scan.Scan() {
			events <- bytes.Clone(scan.Bytes())
		}
	}))
	defer vector.Close()
	sender, err := telemetry.NewSender(telemetry.Identity{
		ProjectID: "alpha", DeploymentID: "blue", ReplicaID: "first",
	}, vector.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	db := &testStore{t: t, destination: "https://example.com/private-destination"}
	serve := func(faults bool, method, target, body, requestID string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("X-Run-ID", "demo")
		req.Header.Set("X-Request-ID", requestID)
		req.Header.Set("X-Project-ID", "beta")
		rec := httptest.NewRecorder()
		handler := shortener{store: db, sender: sender, faults: faults}.routes()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Errorf("%s %s returned %d, expected %d", method, target, rec.Code, status)
		}
		return rec
	}
	metrics := func() string { return serve(true, "GET", "/metrics", "", "", 200).Body.String() }
	initial := metrics()
	if strings.Count(initial, "} 0\n") != 3 {
		t.Errorf("status classes missing on idle replica: %s", initial)
	}
	for _, body := range []string{
		"null", `{"destination":"https://other.test"}`, `{"destination":"a","extra":42}`,
		`{"destination":"https://example.com/private-destination"}{}`,
		strings.Repeat("x", 4097),
	} {
		serve(true, "POST", "/links", body, "", 400)
	}
	link := serve(true, "POST", "/links", `{"destination":"https://example.com/private-destination"}`, "", 201)
	if strings.TrimSpace(link.Body.String()) != `{"code":"private-code"}` {
		t.Errorf("unexpected link response %s", link.Body.String())
	}
	serve(true, "GET", "/readyz", "", "", 200)
	serve(true, "HEAD", "/r/private-code", "", "", 405)
	ok := serve(true, "GET", "/r/private-code?token=secret", "", "req-1", 307)
	if ok.Header().Get("Location") != "https://example.com/private-destination" ||
		ok.Header().Get("X-Event-ID") != "demo-access-req-1" {
		t.Errorf("wrong redirect headers %v", ok.Header())
	}
	serve(true, "GET", "/r/missing", "", "req-2", 404)
	disabled := serve(false, "GET", "/r/__fault", "", "req-3", 404)
	if id := disabled.Header().Get("X-Event-ID"); !strings.HasPrefix(id, "live-access-") || strings.Contains(id, "req-3") {
		t.Errorf("trusted test headers outside test mode: %s", id)
	}
	db.failure = errors.New("secret")
	serve(true, "GET", "/healthz", "", "", 200)
	serve(true, "GET", "/readyz", "", "", 503)
	serve(true, "GET", "/r/__fault", "", "req-4", 503)
	serve(true, "GET", "/r/private-code", "", "req-5", 503)
	final := metrics()
	for _, want := range []string{
		`redirect_requests_total{status_class="3xx"} 1`,
		`redirect_requests_total{status_class="4xx"} 2`,
		`redirect_requests_total{status_class="5xx"} 2`,
	} {
		if !strings.Contains(final, want+"\n") {
			t.Errorf("missing %s in %s", want, final)
		}
	}
	if err := sender.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(events)
	reasons := map[string]int{"redirect": 307, "not_found": 404, "test_fault": 503, "db_lookup_failed": 503}
	if len(events) != 5 {
		t.Errorf("got %d events for 5 redirect attempts", len(events))
	}
	for raw := range events {
		var e struct {
			ProjectID string `json:"project_id"`
			Reason    string `json:"reason"`
			Status    int    `json:"status"`
		}
		if err := json.Unmarshal(raw, &e); err != nil || e.ProjectID != "alpha" || reasons[e.Reason] != e.Status {
			t.Errorf("bad event %s", raw)
		}
		for _, sensitive := range []string{"private-code", "private-destination", "secret", "beta"} {
			if bytes.Contains(raw, []byte(sensitive)) {
				t.Errorf("leaked %q in event %s", sensitive, raw)
			}
		}
		if e.Reason != "not_found" {
			delete(reasons, e.Reason)
		}
	}
	if len(reasons) != 1 {
		t.Errorf("missing a required fault classification %v", reasons)
	}
}

func TestDestinationOutsideListenerPolicy(t *testing.T) {
	s := shortener{store: &testStore{t: t, failure: links.ErrDestination}}
	req := httptest.NewRequest("GET", "/r/private-code", nil)
	req.SetPathValue("code", "private-code")
	rec := httptest.NewRecorder()
	status, reason := s.resolve(rec, req)
	if status != http.StatusNotFound || reason != "not_found" || rec.Header().Get("Location") != "" {
		t.Errorf("unexpected blocked redirect status %d, reason %q, headers %v", status, reason, rec.Header())
	}
}
