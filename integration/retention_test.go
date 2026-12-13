// Verify the local diagnostic retention policy and the separate access-event lifetime.

package integration

import (
	"os"
	"strings"
	"testing"
)

// TestRetention runs on the fresh volume created by make test. Existing volumes
// can retain old system tables even after ClickHouse stops writing to them.
func TestRetention(t *testing.T) {
	if os.Getenv("LAB_CHECK") != "1" {
		t.Skip("requires the Compose check container")
	}
	// Force creation of enabled system tables even when they have no rows yet.
	benchSQL(t, "SYSTEM FLUSH LOGS", nil)
	const query = `SELECT
    countIf(database = 'system' AND name IN ('trace_log', 'processors_profile_log')),
    countIf(database = 'system'
        AND name IN ('query_log', 'part_log', 'text_log', 'metric_log', 'asynchronous_metric_log', 'error_log')
        AND position(create_table_query, 'TTL event_time + toIntervalDay(1)') > 0),
    countIf(database = 'lab' AND name = 'events'
        AND position(create_table_query, 'TTL toDateTime(ts) + toIntervalHour(48)') > 0)
FROM system.tables
WHERE database IN ('system', 'lab')
FORMAT TabSeparated`
	counts := strings.TrimSpace(string(benchSQL(t, query, nil)))
	if counts != "0\t6\t1" {
		t.Fatalf("unexpected retention policy (profilers, daily logs, 48h events): got %q, want 0, 6, 1", counts)
	}
}
