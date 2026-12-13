// Exercise real-path acceptance rules without starting Docker or reading private reports.

package integration

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDeliveryRequiresMatchingIDs(t *testing.T) {
	ids := map[string]bool{"a": true, "b": true}
	for _, tt := range []struct {
		name       string
		stored     map[string]int
		outcomes   map[string]string
		wantPass   bool
		mismatches int
	}{
		{"complete", map[string]int{"a": 1, "b": 1}, map[string]string{"a": "acknowledged", "b": "acknowledged"}, true, 0},
		{"rejection explains loss", map[string]int{"a": 1}, map[string]string{"a": "acknowledged", "b": "rejected"}, false, 0},
		{"same total hides duplicate", map[string]int{"a": 2}, map[string]string{"a": "acknowledged", "b": "acknowledged"}, false, 1},
		{"wrong rejection identity", map[string]int{"b": 1}, map[string]string{"a": "acknowledged", "b": "rejected"}, false, 2},
		{"pending despite stored row", map[string]int{"a": 1, "b": 1}, map[string]string{"a": "acknowledged", "b": "pending"}, false, 1},
		{"unknown outcome", map[string]int{"a": 1}, map[string]string{"a": "acknowledged", "b": "unknown"}, false, 1},
		{"missing outcome", map[string]int{"a": 1, "b": 1}, map[string]string{"a": "acknowledged"}, false, 1},
		{"extra ID", map[string]int{"a": 1, "b": 1, "z": 1}, map[string]string{"a": "acknowledged", "b": "acknowledged"}, false, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := matchAccess(ids, tt.stored, tt.outcomes)
			if got.Complete() != tt.wantPass || got.Unexplained != tt.mismatches {
				t.Fatalf("unexpected reconciliation %+v", got)
			}
		})
	}
}

func TestDeliveryVisibilityTargets(t *testing.T) {
	for _, tc := range []struct {
		n, hits, wrong int
		ok             bool
	}{
		{120, 114, 0, true}, {120, 113, 0, false}, {119, 119, 0, false}, {120, 120, 1, false},
	} {
		e := deliveryEvidence{accessCounts: accessCounts{Expected: 600, Stored: 600}, Samples: tc.n, Timely: tc.hits, Wrong: tc.wrong}
		if e.passes(60) != tc.ok {
			t.Errorf("visibility %+v", tc)
		}
	}
}

func TestDeliveryClientTargets(t *testing.T) {
	var c deliveryClient
	if err := json.Unmarshal([]byte(`{"results":{
    "alpha_redirect":{"requests":100,"status_counts":{"307":100},"p95_ms":2},
    "beta_redirect":{"requests":10,"status_counts":{"307":10},"p95_ms":2},
    "beta_search":{"requests":2,"status_counts":{"200":2},"p95_ms":500}
  }}`), &c); err != nil {
		t.Fatal(err)
	}
	if !c.healthy(100, 1) || c.healthy(101, 1) {
		t.Fatal("offered load gate")
	}
	r := c.Results["beta_search"]
	*r.P95 = 500.01
	if c.healthy(100, 1) {
		t.Fatal("slow search passed")
	}
	*r.P95 = 1
	r.Errors = 1
	c.Results["beta_search"] = r
	if c.healthy(100, 1) {
		t.Fatal("invalid search passed")
	}
	r.Errors = 0
	r.Status = map[int]int{503: 2}
	c.Results["beta_search"] = r
	if c.healthy(100, 1) {
		t.Fatal("unexpected status passed")
	}
}

func TestDeliveryDispatch(t *testing.T) {
	start := time.Unix(10, 0)
	c := deliveryClient{Start: start, End: start.Add(time.Second)}
	c.recordDispatch(start, start.Add(3*time.Millisecond))
	if c.Outside != 0 || c.MaxDelayMS != 3 {
		t.Fatal("in-window dispatch")
	}
	c.recordDispatch(start, c.End)
	if c.Outside != 1 || c.MaxDelayMS != 1000 {
		t.Fatal("end is exclusive")
	}
}

func TestClickHouseUsage(t *testing.T) {
	got, err := usageFor("1000000\n100", "3500000\n130", 5000)
	if err != nil || got == nil || got.CPUSeconds != 2.5 || got.MemoryAfter != 130 || got.CPUPerMillion == nil || *got.CPUPerMillion != 500 {
		t.Fatalf("usage %v, %v", got, err)
	}
	noIDs, err := usageFor("1 20", "2 30", 0)
	if err != nil || noIDs.CPUPerMillion != nil {
		t.Fatal("cannot normalize zero stored IDs")
	}
	if missing, err := usageFor("unavailable", "1 2", 1); missing != nil || err != nil {
		t.Fatal("missing cgroup support")
	}
	if _, err := usageFor("3 2", "1 2", 1); err == nil {
		t.Fatal("negative delta")
	}
}
