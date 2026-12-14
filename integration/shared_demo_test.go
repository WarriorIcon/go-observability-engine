// Check that the demo accounts separately for proxy failures and forwarded app requests.

package integration

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSharedDemoEvidence(t *testing.T) {
	projects := map[string]*demoProject{"alpha": {App: &demoStream{}}, "beta": {App: &demoStream{}}}
	for project, p := range projects {
		var edgeRows, appRows strings.Builder
		want := 1500
		for i := 1; i <= 1500; i++ {
			edge, app, status := fmt.Sprintf("edge-%d", i), fmt.Sprintf("app-%d", i), 307
			fmt.Fprintf(&edgeRows, "%s\t1\n", edge)
			if project == "alpha" && i > 300 && i <= 900 && i%5 == 0 {
				app, status, want = "", 503, 1380
			} else {
				fmt.Fprintf(&appRows, "%s\t1\n", app)
			}
			if err := p.record(status, edge, app); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.streams()["shortener"].reconcile([]byte(edgeRows.String())); err != nil {
			t.Fatal(err)
		}
		if err := p.streams()["shortener-app"].reconcile([]byte(appRows.String())); err != nil {
			t.Fatal(err)
		}
		if p.Expected != 1500 || p.Stored != 1500 || p.App.Expected != want || p.App.Stored != want {
			t.Errorf("%s incorrect edge or app totals", project)
		}
	}
	var out strings.Builder
	printReplay(&out, projects, "", time.Time{}, time.Time{})
	for _, want := range []string{"Edge 1500/1500 IDs (0 extra copies)", "App 1380/1380 IDs (0 extra copies)", "App 1500/1500 IDs (0 extra copies)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestSharedDemoRejectsIncompleteEvidence(t *testing.T) {
	p := &demoProject{App: &demoStream{}}
	if p.record(503, "edge", "app") == nil || p.record(307, "edge", "") == nil || p.record(307, "edge", "app\nother") == nil {
		t.Fatal("accepted invalid app ID")
	}
	if p.record(307, "edge1", "app1") != nil || p.record(307, "edge2", "app2") != nil {
		t.Fatal("failed to record forwarded requests")
	}
	// The physical row count still equals the expected count despite losing app2.
	if err := p.App.reconcile([]byte("app1\t2\n")); err != nil {
		t.Fatal(err)
	}
	if p.App.Stored != p.App.Expected || p.App.Extra != 1 || p.App.Missing != 1 {
		t.Fatal("duplicate copy hid a missing application event")
	}
	if err := p.App.reconcile([]byte("app1\t1\nedge2\t1\n")); err != nil {
		t.Fatal(err)
	}
	if p.App.Unexpected != 1 || p.App.Missing != 1 || p.App.Extra != 0 {
		t.Fatal("wrong stream accepted or stale counts after polling")
	}
	if err := p.record(307, "edge3", "app1"); err != nil {
		t.Fatal(err)
	}
	if p.App.reconcile(nil) == nil {
		t.Fatal("accepted duplicate client event IDs")
	}
}

func TestDemoLegacyEvidence(t *testing.T) {
	p := &demoProject{}
	if p.record(503, "fault", "") != nil || p.record(307, "forwarded", "") != nil || len(p.streams()) != 1 {
		t.Fatal("legacy demo should have a single access stream")
	}
	b, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(b), `"expected_ids":2`) || strings.Contains(string(b), "application") {
		t.Fatal("legacy report format changed")
	}
}

func TestDemoVerificationRequiresSharedInsertCount(t *testing.T) {
	for _, tc := range []struct {
		name              string
		checked, shared   bool
		raw               string
		wantPass, wantErr bool
		wantCount         int
	}{
		{"legacy", true, false, "", true, false, 0},
		{"shared", true, true, "139\n", true, false, 139},
		{"failed checks", false, true, "", false, false, 0},
		{"missing", true, true, "", false, true, 0},
		{"zero", true, true, "0", false, true, 0},
		{"invalid", true, true, "oops", false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := map[string]any{}
			count, err := finalizeDemo(report, tc.checked, tc.shared, []byte(tc.raw))
			if (err != nil) != tc.wantErr || report["pass"] != tc.wantPass || count != tc.wantCount {
				t.Fatalf("unexpected outcome %v count=%d error=%v", report, count, err)
			}
			got, ok := report["writer_inserts"]
			if ok != (tc.wantCount > 0) || (ok && got != tc.wantCount) {
				t.Fatalf("unexpected writer measurement %v", report)
			}
		})
	}
}
