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

func TestSharedEdgeExplainsWhereErrorsOccurred(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	r := incident.Report{Project: "alpha", MetricsSource: "edge", ApplicationMetrics: &incident.Metrics{}, Logs: incident.Logs{Examples: []logsearch.Event{
		{Reason: "upstream_5xx", AppEventID: id, Replica: strings.Repeat("a", 64)}, {Reason: "proxy_error"}, {Reason: "test_fault"},
	}}}
	var page strings.Builder
	if err := Render(&page, r); err != nil {
		t.Fatal(err)
	}
	body := page.String()
	for _, fragment := range []string{" / aaaaaaaaaaaa</small>", strings.Repeat("a", 64), "App returned 5xx", "No response from app", "Injected at edge", "/v1/projects/alpha/logs/" + id + "?service=shortener-app&amp;end="} {
		if !strings.Contains(body, fragment) {
			t.Errorf("missing %s", fragment)
		}
	}
	if strings.Count(body, "Look up app event") != 1 {
		t.Fatal("only actual upstream IDs should link to the app event")
	}
}

func TestSharedAppErrorBetweenEdgeScrapes(t *testing.T) {
	zero, one, total := int64(0), int64(1), int64(6000)
	rate := 1.0 / float64(total)
	r := incident.Report{
		Metrics:            incident.Metrics{Total: &total, ServerErrors: &zero},
		ApplicationMetrics: &incident.Metrics{Total: &total, ServerErrors: &one, ErrorFraction: &rate},
		Logs:               incident.Logs{Examples: []logsearch.Event{{Reason: "upstream_5xx"}}},
	}
	var page strings.Builder
	if err := Render(&page, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "<h1>App counters recorded 5xx responses</h1>") {
		t.Error("headline ignored app errors when edge counters lagged")
	}
	if !strings.Contains(page.String(), "&lt;0.1% 5xx") {
		t.Error("small positive app rate was rounded to zero")
	}
}

func TestRatePrecision(t *testing.T) {
	for _, tc := range []struct {
		rate float64
		want string
	}{{0, "0.0%"}, {1.0 / 6000, "&lt;0.1%"}, {0.001, "0.1%"}, {0.125, "12.5%"}} {
		r := incident.Report{Metrics: incident.Metrics{ErrorFraction: &tc.rate}}
		var page strings.Builder
		if err := Render(&page, r); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(page.String(), ">"+tc.want+"</div>") {
			t.Errorf("unexpected display for rate %g, want %s", tc.rate, tc.want)
		}
	}
}
