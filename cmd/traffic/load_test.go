// Check exact two-project traffic totals, pacing and fault selection without a Docker stack.

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLoadPlan(t *testing.T) {
	for _, tc := range []struct {
		count     string
		rps, want int
		duration  time.Duration
	}{
		{"600", 100, 600, 6 * time.Second},
		{"100000", 200, 100000, 500 * time.Second},
		{"", 25, 1500, time.Minute},
		{"599", 30, 599, 599 * time.Second / 30},
		{"1", 1, 1, time.Second},
		{"0", 100, 0, 0}, {"-2", 100, 0, 0}, {"3.5", 10, 0, 0}, {"100,000", 100, 0, 0},
		{"1", 0, 0, 0}, {"1", 1001, 0, 0}, {"3601", 1, 0, 0}, {"9999999999999999999", 1, 0, 0},
	} {
		c := settings{rps: tc.rps}
		err := c.planLoad(tc.count)
		if (err != nil) != (tc.want == 0) || (err == nil && (c.requests != tc.want || c.duration != tc.duration)) {
			t.Errorf("count=%q rps=%d got %d in %v, err=%v", tc.count, tc.rps, c.requests, c.duration, err)
		}
	}
}

func TestLoadSplitsExactTotal(t *testing.T) {
	app := func(project string) *httptest.Server {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /links", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(201)
			io.WriteString(w, `{"code":"test"}`)
		})
		mux.HandleFunc("GET /r/{code}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Event-ID", r.Header.Get("X-Run-ID")+"-access-"+r.Header.Get("X-Request-ID"))
			if r.PathValue("code") == "__fault" {
				w.WriteHeader(503)
				return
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
	for _, tc := range []struct {
		total                        string
		fault, alpha, beta, failures int
	}{
		{"11", 5, 6, 5, 1}, {"12", 0, 6, 6, 0}, {"1", 0, 1, 0, 0},
	} {
		c := settings{id: "load", alpha: a.URL, beta: b.URL, rps: 100, fault: tc.fault}
		if err := c.planLoad(tc.total); err != nil {
			t.Fatal(err)
		}
		results, err := drive(c, client, io.Discard, false)
		if err != nil {
			t.Fatal(err)
		}
		alpha, beta := results.Results["alpha_redirect"], results.Results["beta_redirect"]
		if alpha == nil || alpha.Requests != tc.alpha || alpha.Statuses[503] != tc.failures {
			t.Errorf("Alpha %v", alpha)
		}
		if tc.beta == 0 && beta != nil || tc.beta > 0 && (beta == nil || beta.Requests != tc.beta || beta.Statuses[307] != tc.beta) {
			t.Errorf("Beta %v", beta)
		}
	}
}
