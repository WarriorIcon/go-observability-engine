// Check SQL parameters and time bounds, and reject results from another project.

package clickhouse

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
	"github.com/WarriorIcon/go-observability-engine/internal/logsearch"
)

func authorizedQuery(t *testing.T) logsearch.Query {
	t.Helper()
	users, _ := access.New("a", "b")
	scope, err := users.Authorize("alice", "a", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 12, 12, 14, 28, 0, 123, time.UTC)
	return logsearch.Query{Scope: scope, Service: "shortener", Start: end.Add(-time.Minute), End: end}
}

func TestReadersBindScopeAndTime(t *testing.T) {
	q := authorizedQuery(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		params := r.URL.Query()
		body, _ := io.ReadAll(r.Body)
		sql := string(body)
		for _, part := range []string{"project_id = {project:String}", "service = {service:String}", "ts >= {start:", "ts < {end:", "LIMIT 1 BY project_id, event_id"} {
			if !strings.Contains(sql, part) {
				t.Errorf("missing %q: %s", part, sql)
			}
		}
		if params.Get("param_project") != "alpha" || params.Get("param_service") != "shortener" ||
			params.Get("param_start") != "2026-12-12 14:27:00.001" || params.Get("param_end") != "2026-12-12 14:28:00.001" ||
			params.Get("max_bytes_to_read") != "67108864" || r.Header.Get("X-ClickHouse-User") != "reader" {
			t.Errorf("bad query: %s", params.Encode())
		}
		switch {
		case strings.Contains(sql, "kind = 'heartbeat'"):
			fmt.Fprintf(w, `{"kind":"heartbeat","project_id":"alpha","service":"shortener","unix_ms":"%d","status":null}`, q.End.UnixMilli()-2000)
			return
		case strings.Contains(sql, "status >= 500"):
			if !strings.Contains(sql, "LIMIT 10 FORMAT") {
				t.Error("unbounded examples")
			}
		case params.Get("param_deployment") == "blue":
			if !strings.Contains(sql, "deployment_id = {deployment:String}") || strings.Contains(sql, "blue") {
				t.Error("deployment not bound")
			}
		case params.Get("param_event") == "event-1":
			if !strings.Contains(sql, "event_id = {event:String}") || strings.Contains(sql, "event-1") {
				t.Error("event not bound")
			}
		default:
			t.Errorf("unexpected query: %s", sql)
		}
		fmt.Fprintf(w, `{"kind":"access","project_id":"alpha","service":"shortener","deployment_id":"blue","event_id":"event-1","unix_ms":"%d","status":503}`, q.End.UnixMilli()-100)
	}))
	defer srv.Close()
	r := Reader{URL: srv.URL, User: "reader", Client: srv.Client()}
	rows, err := r.Examples(t.Context(), q)
	if err != nil || len(rows) != 1 || *rows[0].Status != 503 {
		t.Fatalf("examples: %v %v", err, rows)
	}
	beat, err := r.Heartbeat(t.Context(), q)
	if err != nil || beat == nil || beat.UnixMilli() != q.End.UnixMilli()-2000 {
		t.Fatalf("heartbeat: %v %v", err, beat)
	}
	q.Deployment = "blue"
	if _, err := r.Search(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	q.Deployment, q.EventID = "", "event-1"
	if _, err := r.Search(t.Context(), q); err != nil {
		t.Fatal(err)
	}
}

func TestUnexpectedProjectFailsClosed(t *testing.T) {
	q := authorizedQuery(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"project_id":"beta","service":"shortener","unix_ms":%d}`, q.End.UnixMilli()-100)
	}))
	defer srv.Close()
	r := Reader{URL: srv.URL, Client: srv.Client()}
	if rows, err := r.Search(t.Context(), q); err == nil || len(rows) != 0 {
		t.Fatal("foreign event accepted")
	}
}

func TestOnlySharedEdgeAccessReturnsValidatedAppIDs(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, tc := range []struct {
		service, kind, id        string
		shared, selectID, wantID bool
	}{
		{"shortener", "access", id, true, true, true},
		{"shortener", "access", "", true, true, false},
		{"shortener", "access", "../opaque", true, true, false},
		{"shortener", "heartbeat", id, true, true, false},
		{"shortener", "access", id, false, false, false},
		{"shortener-app", "access", id, true, false, false},
		{"bench", "access", id, true, false, false},
	} {
		t.Run(tc.service+" "+tc.kind, func(t *testing.T) {
			q := authorizedQuery(t)
			q.Service = tc.service
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sql, _ := io.ReadAll(r.Body)
				if strings.Contains(string(sql), "payload") != tc.selectID || (tc.selectID && !strings.Contains(string(sql), "extract(payload, '")) {
					t.Errorf("wrong projection %s", sql)
				}
				fmt.Fprintf(w, `{"kind":%q,"project_id":"alpha","service":%q,"unix_ms":%d,"app_event_id":%q}`,
					tc.kind, tc.service, q.End.UnixMilli()-100, tc.id)
			}))
			defer srv.Close()
			reader := Reader{URL: srv.URL, Client: srv.Client(), SharedWorkload: tc.shared}
			rows, err := reader.Search(t.Context(), q)
			if err != nil || len(rows) != 1 || (rows[0].AppEventID != "") != tc.wantID || (tc.wantID && rows[0].AppEventID != id) {
				t.Fatalf("got %v, error %v", rows, err)
			}
		})
	}
}
