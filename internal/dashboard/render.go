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

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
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
		if *f > 0 && *f < 0.001 {
			return "<0.1%"
		}
		return fmt.Sprintf("%.1f%%", *f*100)
	},
	"size": func(n *int64) int64 {
		if n == nil {
			return 0
		}
		return *n
	},
	"highlight":  positive,
	"pretty":     func(e logsearch.Event) string { b, _ := json.MarshalIndent(e, "", "  "); return string(b) },
	"headline":   headline,
	"edgeReason": edgeReason,
	"replica": func(id string) string {
		// Keep Docker IDs readable in the row. The full ID stays in the expanded event.
		if len(id) > 12 {
			return id[:12]
		}
		return id
	},
}).Parse(source))

func positive(n *int64) bool { return n != nil && *n > 0 }

func edgeReason(reason string) string {
	switch reason {
	case "test_fault":
		return "Injected at edge"
	case "proxy_error":
		return "No response from app"
	case "response_interrupted":
		return "Response interrupted after headers"
	case "upstream_5xx":
		return "App returned 5xx"
	default:
		return strings.ReplaceAll(reason, "_", " ")
	}
}

func headline(r incident.Report) string {
	// A logged failure can fall between the last scrape and the window end.
	// Leave the sampled rate intact and identify where we saw the error.
	logged := len(r.Logs.Examples) > 0
	switch {
	case !r.HasEvidence():
		return "No usable evidence"
	case r.ApplicationMetrics != nil && positive(r.Metrics.ServerErrors):
		return "Edge returned 5xx responses"
	case r.ApplicationMetrics != nil && positive(r.ApplicationMetrics.ServerErrors):
		return "App counters recorded 5xx responses"
	case r.Metrics.Total == nil:
		if logged {
			return "5xx seen in logs · counters unavailable"
		}
		if r.ApplicationMetrics != nil {
			return "Edge request volume unknown"
		}
		return "Request volume unknown"
	case *r.Metrics.Total == 0:
		if logged {
			return "5xx seen in logs · no sampled traffic"
		}
		if r.ApplicationMetrics != nil {
			return "No requests in edge samples"
		}
		return "No requests observed"
	case positive(r.Metrics.ServerErrors):
		return "Server errors observed"
	case logged:
		return "5xx seen in logs · none in sampled counters"
	case positive(r.Metrics.ClientErrors):
		return "Client errors observed"
	default:
		return "All sampled attempts redirected"
	}
}

func Render(w io.Writer, r incident.Report) error { return page.Execute(w, r) }
