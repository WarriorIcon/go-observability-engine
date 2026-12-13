// Verify that log evidence never disappears behind a sampled success or a zero count.

package dashboard

import (
	"strings"
	"testing"

	"github.com/WarriorIcon/go-observability-engine/internal/incident"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

func TestLoggedErrorsAndSampledCounters(t *testing.T) {
	var ten, zero int64 = 10, 0
	var fraction float64
	code := 503
	for _, test := range []struct {
		name                  string
		metrics               incident.Metrics
		headline, rate, badge string
	}{
		{"between scrapes", incident.Metrics{Total: &ten, Redirects: &ten, ClientErrors: &zero, ServerErrors: &zero, ErrorFraction: &fraction},
			"5xx seen in logs · none in sampled counters", "0.0%", "All sources current"},
		{"zero", incident.Metrics{Total: &zero, Redirects: &zero, ClientErrors: &zero, ServerErrors: &zero},
			"5xx seen in logs · no sampled traffic", "—", "All sources current"},
		{"unavailable", incident.Metrics{State: "unavailable"},
			"5xx seen in logs · counters unavailable", "—", "Partial evidence"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := incident.Report{Partial: test.metrics.Total == nil, Metrics: test.metrics,
				Logs: incident.Logs{State: "current", Examples: []logsearch.Event{{Status: &code, RequestID: "logged-failure"}}}}
			var page strings.Builder
			if err := Render(&page, r); err != nil {
				t.Fatal(err)
			}
			body := page.String()
			for _, text := range []string{"<h1>" + test.headline + "</h1>", test.badge, "logged-failure", ">" + test.rate + "</div>", "Sampled 5xx error rate"} {
				if !strings.Contains(body, text) {
					t.Errorf("missing %q", text)
				}
			}
			if test.metrics.Total != nil && !strings.Contains(body, "redirect attempts") {
				t.Error("missing redirect denominator")
			}
			for _, text := range []string{"All responses redirected", "No requests in this minute", "Evidence complete"} {
				if strings.Contains(body, text) {
					t.Errorf("misleading %q alongside a logged failure", text)
				}
			}
		})
	}
}
