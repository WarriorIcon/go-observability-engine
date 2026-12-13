// Verify the fault schedule, client reports and timing of log visibility checks.

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFaultSchedule(t *testing.T) {
	var c settings
	for _, project := range []string{"alpha", "beta"} {
		var failures int
		for i := range 1500 {
			offset := time.Duration(i) * 100 * time.Millisecond
			code, status := c.route(project, "ok", i+1, offset, true)
			if status == 503 {
				failures++
				if code != "__fault" || i < 300 || i >= 900 || (i+1)%5 != 0 {
					t.Fatalf("out of schedule: %s %d", project, i)
				}
			}
		}
		if project == "alpha" && failures != 120 || project == "beta" && failures != 0 {
			t.Errorf("%s had %d failures", project, failures)
		}
	}
}

func TestSetupFailureLeavesNoReport(t *testing.T) {
	dir := t.TempDir()
	c := settings{id: "setup", dir: dir, alpha: "://bad-url", rps: 25}
	d, err := drive(c, http.DefaultClient, io.Discard, false)
	if err == nil || d != nil {
		t.Fatalf("drive setup returned report %v, error %v", d, err)
	}
	if err := writeReport(filepath.Join(dir, "drive"), d, io.Discard); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "setup.ids"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	b, err := benchmark(c, http.DefaultClient, io.Discard)
	if err == nil || b != nil {
		t.Fatalf("bench setup returned report %v, error %v", b, err)
	}
	if err := writeReport(filepath.Join(dir, "bench"), b, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"drive.json", "bench.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("expected no %s file, got stat error %v", name, err)
		}
	}
}

func TestDriveEvidence(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /links", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"code":"private-code"}`)
	})
	mux.HandleFunc("GET /r/{code}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Event-ID", r.Header.Get("X-Run-ID")+"-access-"+r.Header.Get("X-Request-ID"))
		if r.PathValue("code") == "__fault" {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Location", "https://example.com/alpha")
		w.WriteHeader(307)
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	var raw bytes.Buffer
	c := settings{id: "drill", alpha: s.URL, rps: 100, fault: 5, duration: 50 * time.Millisecond}
	client := s.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	result, err := drive(c, client, &raw, false)
	if err != nil {
		t.Fatal(err)
	}
	counts := result.Results["alpha_redirect"]
	if counts.Statuses[307] != 4 || counts.Statuses[503] != 1 || counts.Errors != 0 {
		t.Fatalf("unexpected responses %+v", counts)
	}
	if !strings.Contains(raw.String(), "drill-access-req-0005") || strings.Contains(raw.String(), "private-code") || strings.Contains(raw.String(), "example.com") {
		t.Fatal("client evidence missing IDs or exposing private data")
	}
}

func TestIncidentRequiresCompleteResponse(t *testing.T) {
	for _, body := range []string{`{"project_id":"beta","partial":true}`, `{"project_id":"beta"}`, `{"project_id":"alpha","partial":false}`} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, _ := r.BasicAuth()
			if user != "ben" || pass != "secret" {
				t.Error("incorrect credentials")
			}
			io.WriteString(w, body)
		}))
		c := settings{api: s.URL, ben: "secret"}
		o := c.readAPI(s.Client(), observation{Kind: "incident", Project: "beta"}, "/incident", false)
		s.Close()
		if o.Error != "incomplete_incident" {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestSamplingAndNearestRank(t *testing.T) {
	chosen := sampleIDs(7, 60, 1000)
	for s := range 60 {
		n := 0
		for i := range 1000 {
			if chosen[1000*s+i] {
				n++
			}
		}
		if n != 2 {
			t.Fatalf("second %d sampled %d", s, n)
		}
	}
	var values []float64
	for i := 100; i > 0; i-- {
		values = append(values, float64(i))
	}
	if p95(nil) != nil || *p95(values) != 95 {
		t.Fatal("expected nearest rank")
	}
}

func TestBenchPollsBeforeAcknowledgement(t *testing.T) {
	seen := make(chan struct{})
	var once sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		lines := bufio.NewScanner(r.Body)
		count := 0
		for lines.Scan() {
			if len(lines.Bytes()) != 1024 || !json.Valid(lines.Bytes()) {
				t.Error("record length or JSON is invalid")
			}
			count++
		}
		if count != 25 || lines.Err() != nil {
			t.Errorf("expected a complete POST, saw %d records", count)
		}
		select {
		case <-seen:
			w.WriteHeader(200)
		case <-time.After(2 * time.Second):
			t.Error("lookup waited for acknowledgement")
			w.WriteHeader(503)
		}
	})
	mux.HandleFunc("GET /v1/projects/alpha/logs/{id}", func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if user != "alice" || pass != "secret" || r.URL.Query().Get("service") != "bench" || !r.URL.Query().Has("start") {
			t.Error("expected scoped lookup")
		}
		once.Do(func() { close(seen) })
		fmt.Fprintf(w, `{"project_id":"alpha","event_id":%q,"service":"bench"}`, r.PathValue("id"))
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	c := settings{id: "trial", dir: t.TempDir(), vector: s.URL, api: s.URL, alice: "secret", rps: 25, duration: time.Second}
	b, err := benchmark(c, s.Client(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Pass || b.Visible != 2 || b.Sent != 25 || b.Acknowledged != 25 || b.Missed != 0 {
		t.Fatalf("unexpected measurements: %+v", b)
	}
	ids, err := os.ReadFile(filepath.Join(c.dir, "trial.ids"))
	if err != nil || len(strings.Fields(string(ids))) != 25 {
		t.Fatalf("missing reconciliation IDs: %v", err)
	}
}
