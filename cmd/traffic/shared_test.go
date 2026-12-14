// Verify the shared workload's two independent event IDs using a local HTTP server.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSharedRequiresDemoToken(t *testing.T) {
	t.Setenv("SHARED_WORKLOAD", "1")
	t.Setenv("DEMO_TOKEN", "")
	if err := run([]string{"load", "-reports", t.TempDir(), "-requests", "1"}); err == nil || !strings.Contains(err.Error(), "DEMO_TOKEN") {
		t.Fatalf("expected missing token error, got %v", err)
	}
}

func TestSharedTraffic(t *testing.T) {
	const token = "demo-private-token"
	for _, duplicate := range []string{"", "X-Edge-Event-ID", "X-Event-ID"} {
		t.Run("repeat_"+duplicate, func(t *testing.T) {
			app := func(project string) *httptest.Server {
				mux := http.NewServeMux()
				mux.HandleFunc("POST /links", func(w http.ResponseWriter, r *http.Request) {
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["url"] != "https://example.com/"+project {
						t.Error("wrong link payload")
					}
					if r.Header.Get("X-Demo-Token") != "" {
						t.Error("token sent during link creation")
					}
					w.WriteHeader(201)
					io.WriteString(w, `{"code":"private-code"}`)
				})
				mux.HandleFunc("GET /r/{code}", func(w http.ResponseWriter, r *http.Request) {
					req := r.Header.Get("X-Request-ID")
					if r.Header.Get("X-Demo-Token") != token || r.Header.Get("X-Run-ID") != "test" || req == "" {
						t.Error("missing redirect headers")
					}
					w.Header().Set("X-Edge-Event-ID", "edge-"+req)
					if r.PathValue("code") == "__fault" {
						w.WriteHeader(503)
						return
					}
					w.Header().Set("X-Event-ID", "app-"+req)
					if duplicate != "" {
						w.Header().Set(duplicate, "repeated")
					}
					w.Header().Set("Location", "https://example.com/"+project)
					w.WriteHeader(307)
				})
				s := httptest.NewServer(mux)
				t.Cleanup(s.Close)
				return s
			}
			a, b := app("alpha"), app("beta")
			client := a.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			c := settings{id: "test", alpha: a.URL, beta: b.URL, rps: 1000, fault: 5, demoToken: token}
			if err := c.planLoad("10"); err != nil {
				t.Fatal(err)
			}
			var raw bytes.Buffer
			_, err := drive(c, client, &raw, false)
			if duplicate != "" {
				if err == nil || !strings.Contains(raw.String(), "duplicate_event_id") {
					t.Errorf("accepted repeated %s", duplicate)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(raw.String(), token) || strings.Contains(raw.String(), "private-code") || strings.Contains(raw.String(), "example.com") {
				t.Fatal("client evidence exposed private input")
			}
			dec := json.NewDecoder(&raw)
			faults := 0
			for range 10 {
				var o observation
				if err := dec.Decode(&o); err != nil {
					t.Fatal(err)
				}
				if o.Event != "edge-"+o.Request {
					t.Error("wrong edge ID")
				}
				if o.Status == 503 {
					faults++
					if o.Project != "alpha" || o.Request != "req-0005" || o.AppEvent != "" {
						t.Error("wrong fault evidence")
					}
				} else if o.AppEvent != "app-"+o.Request {
					t.Error("wrong app ID")
				}
			}
			if faults != 1 {
				t.Fatalf("got %d faults", faults)
			}
		})
	}
}

func TestSharedRejectsBadReceipts(t *testing.T) {
	for _, tc := range []struct {
		edge, app []string
		fault     bool
	}{
		{nil, []string{"ok"}, false},
		{[]string{"a b"}, nil, true},
		{[]string{"a", "b"}, nil, true},
		{[]string{"a"}, nil, false},
		{[]string{"a"}, []string{"b"}, true},
		{[]string{"a"}, []string{"b", "c"}, false},
		{[]string{"a"}, []string{"b,c"}, false},
		{[]string{"a"}, []string{strings.Repeat("x", 193)}, false},
		{[]string{"a"}, []string{"a"}, false},
	} {
		headers := http.Header{}
		for _, id := range tc.edge {
			headers.Add("X-Edge-Event-ID", id)
		}
		for _, id := range tc.app {
			headers.Add("X-Event-ID", id)
		}
		var o observation
		o.receipts(headers, tc.fault)
		if o.Error == "" || o.Event != "" || o.AppEvent != "" {
			t.Errorf("accepted invalid receipts %+v", tc)
		}
	}
}
