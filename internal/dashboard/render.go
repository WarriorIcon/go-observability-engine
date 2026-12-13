// Package dashboard renders an incident report as HTML without fetching the evidence again.
package dashboard

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strings"
	"time"

	"go-observability-engine/internal/incident"
	"go-observability-engine/internal/logsearch"
)

// LiveJS refreshes only the live page. A replay freezes its selected minute.
//
//go:embed live.js
var LiveJS string

//go:embed page.html
var source string

var page = template.Must(template.New("incident").Funcs(template.FuncMap{
	"human": func(s string) string { return strings.ReplaceAll(s, "_", " ") },
	"rfc":   func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) },
	"time":  func(t time.Time) string { return t.UTC().Format("15:04:05") },
	"date":  func(t time.Time) string { return t.UTC().Format("02 Jan 2006") },
	"age": func(end time.Time, t *time.Time) string {
		if t == nil {
			return "No observation"
		}
		return fmt.Sprintf("%.1f s old", end.Sub(*t).Seconds())
	},
	"count": func(n *int64) string {
		if n == nil {
			return "—"
		}
		return fmt.Sprintf("%d", *n)
	},
	"percent": func(f *float64) string {
		if f == nil {
			return "—"
		}
		return fmt.Sprintf("%.1f%%", *f*100)
	},
	"size": func(n *int64) int64 {
		if n == nil {
			return 0
		}
		return *n
	},
	"highlight": func(n *int64) bool { return n != nil && *n > 0 },
	"pretty":    func(e logsearch.Event) string { b, _ := json.MarshalIndent(e, "", "  "); return string(b) },
	"headline":  headline,
}).Parse(source))

func headline(r incident.Report) string {
	switch {
	case !r.HasEvidence():
		return "No usable evidence"
	case r.Metrics.Total == nil:
		return "Request volume unknown"
	case *r.Metrics.Total == 0:
		return "No requests observed"
	case *r.Metrics.ServerErrors > 0:
		return "Server errors observed"
	case *r.Metrics.ClientErrors > 0:
		return "Client errors observed"
	default:
		return "All responses redirected"
	}
}

func Render(w io.Writer, r incident.Report) error { return page.Execute(w, r) }
