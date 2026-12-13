// Serve the local shortener form and real link operations without exposing the workload controls.

package main

import (
	_ "embed"
	"html/template"
	"log"
	"net/http"
)

//go:embed page.html
var pageHTML string

var page = template.Must(template.New("shortener").Parse(pageHTML))

func (s shortener) browserRoutes(project, dashboard string) http.Handler {
	// The receiver is a copy. Only internal traffic may inject faults or choose event IDs.
	s.faults = false
	data := struct {
		Project     string
		IncidentURL string
	}{project, dashboard + "/projects/" + project + "/incident?service=shortener"}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if err := page.Execute(w, data); err != nil {
			log.Printf("render shortener: %v", err)
		}
	})
	s.registerLinks(mux)
	return http.NewCrossOriginProtection().Handler(mux)
}
