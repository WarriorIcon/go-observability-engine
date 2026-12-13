// Check idle and 404 counts, then verify a saved link survives shortener replacement.

package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
)

// This runs before any traffic in a fresh test project.
func TestControls(t *testing.T) {
	call := labCalls(t)
	read := func() incident.Metrics {
		var r incident.Report
		if err := json.Unmarshal(call("GET", apiBase+"alpha/incident", "alice", "", 200), &r); err != nil {
			t.Fatal(err)
		}
		if r.Partial {
			t.Fatalf("unexpected partial response: %+v", r)
		}
		return r.Metrics
	}
	m := read()
	if m.Total == nil || *m.Total != 0 || m.ErrorFraction != nil {
		t.Fatalf("a quiet window needs zero traffic and no denominator: %+v", m)
	}
	for range 10 {
		call("GET", "http://url-shortener-alpha:8080/r/missing", "", "", 404)
	}
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		m = read()
		if m.Total != nil && *m.Total == 10 && *m.Redirects == 0 && *m.ClientErrors == 10 && m.ErrorFraction != nil && *m.ErrorFraction == 0 {
			return
		}
	}
	t.Fatalf("404s were not classified correctly: %+v", m)
}

// Keep the generated code in this process while the shell replaces the stateless service.
func TestContinuity(t *testing.T) {
	call := labCalls(t)
	var link struct{ Code string }
	b := call("POST", "http://url-shortener-alpha:8080/links", "", `{"destination":"https://example.com/persist"}`, 201)
	if err := json.Unmarshal(b, &link); err != nil || link.Code == "" {
		t.Fatal("no link created")
	}
	check := func() {
		client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Get("http://url-shortener-alpha:8080/r/" + link.Code)
		if err != nil {
			t.Fatal("failed to reach shortener")
		}
		defer res.Body.Close()
		if res.StatusCode != 307 || res.Header.Get("Location") != "https://example.com/persist" {
			t.Fatal("link did not survive replacement")
		}
	}
	check()
	if err := os.WriteFile("/reports/seeded", []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(70 * time.Second); time.Now().Before(deadline); {
		if file, err := os.Stat("/reports/replaced"); err == nil && file.Size() > 0 {
			check()
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("replacement did not complete")
}
