// Route requests to one fixed upstream and count the redirects visible to clients.

package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/telemetry"
)

type gateway struct {
	upstream *url.URL
	project  string
	token    string
	sender   *telemetry.Sender
}

func (g gateway) internal() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", g.proxy)
	mux.HandleFunc("GET /app-metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		// A fresh request keeps caller headers, body and query out of the scrape.
		scrape := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/metrics"}}
		g.proxy(w, scrape.WithContext(r.Context()))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		g.sender.WriteMetrics(w)
	})
	mux.HandleFunc("POST /links", g.proxy)
	mux.HandleFunc("GET /r/{code}", g.redirect)
	return mux
}

func (g gateway) browser() http.Handler {
	// Drop the capability itself before registering any browser handler.
	g.token = ""
	mux := http.NewServeMux()
	for _, route := range []string{"GET /{$}", "GET /ui-config", "GET /static/app.css", "GET /static/app.js", "POST /links"} {
		mux.HandleFunc(route, g.proxy)
	}
	mux.HandleFunc("GET /r/{code}", g.redirect)
	return http.NewCrossOriginProtection().Handler(mux)
}

func (g gateway) proxy(w http.ResponseWriter, r *http.Request) {
	g.forward(w, r, rand.Text())
}

var runID = regexp.MustCompile("^[A-Za-z0-9-]{1,48}$")
var requestID = regexp.MustCompile("^[A-Za-z0-9_.-]{1,64}$")
var appEventID = regexp.MustCompile("^[A-Z2-7]{26,64}$")

func (g gateway) redirect(w http.ResponseWriter, r *http.Request) {
	// GET routes match HEAD too. Only count attempted GET redirects.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "use GET", http.StatusMethodNotAllowed)
		return
	}
	nonce := rand.Text()
	run, correlation := "live", nonce
	trusted := g.token != "" && subtle.ConstantTimeCompare([]byte(g.token), []byte(r.Header.Get("X-Demo-Token"))) == 1
	if trusted {
		trial, id := r.Header.Get("X-Run-ID"), r.Header.Get("X-Request-ID")
		if runID.MatchString(trial) && requestID.MatchString(id) && len(trial)+1+len(id) <= 64 {
			run, correlation = trial, trial+"."+id
		}
	}
	// A retry can share a correlation ID. Every edge response needs a fresh event ID.
	w.Header().Set("X-Edge-Event-ID", telemetry.AccessID(run, nonce))
	w.Header().Set("Cache-Control", "no-store")
	if trusted && g.project == "alpha" && r.PathValue("code") == "__fault" {
		w.WriteHeader(http.StatusServiceUnavailable)
		g.sender.EdgeAccess(run, nonce, correlation, http.StatusServiceUnavailable, "test_fault", "")
		return
	}
	// ReverseProxy aborts a broken body transfer with http.ErrAbortHandler.
	// Record any final status already sent and let the abort reach net/http.
	out := &redirectWriter{ResponseWriter: w}
	reason := "response_interrupted"
	defer func() {
		if out.status != 0 {
			g.sender.EdgeAccess(run, nonce, correlation, out.status, reason, out.appID)
		}
	}()
	reason = g.forward(out, r, correlation)
}

type redirectWriter struct {
	http.ResponseWriter
	status int
	appID  string
}

func (w *redirectWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *redirectWriter) WriteHeader(status int) {
	id := w.Header().Get("X-Event-ID")
	w.ResponseWriter.WriteHeader(status)
	if status >= 200 && w.status == 0 {
		w.status, w.appID = status, id
	}
}

// ReverseProxy forwards the original Location and never follows redirects.
func (g gateway) forward(w http.ResponseWriter, r *http.Request, id string) string {
	var reason string
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(g.upstream)
			// Never relay credentials, project labels, test controls or caller-supplied IDs.
			p.Out.Header = make(http.Header)
			p.Out.Trailer = nil
			p.Out.Header.Set("X-Request-ID", id)
			if content := p.In.Header.Get("Content-Type"); content != "" {
				p.Out.Header.Set("Content-Type", content)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("X-Edge-Event-ID")
			status := resp.StatusCode
			if ids := resp.Header.Values("X-Event-ID"); len(ids) != 1 || !appEventID.MatchString(ids[0]) {
				resp.Header.Del("X-Event-ID")
			}
			switch {
			case status >= 500:
				reason = "upstream_5xx"
			case status == 404:
				reason = "not_found"
			case status >= 400:
				reason = "upstream_4xx"
			default:
				reason = "redirect"
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			reason = "proxy_error"
			http.Error(w, "shortener unavailable", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
	return reason
}
