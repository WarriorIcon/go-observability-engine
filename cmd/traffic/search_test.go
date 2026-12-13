// Check that a successful search response contains only the requested project's access stream.

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSearchRejectsWrongScope(t *testing.T) {
	for _, tt := range []struct {
		body string
		ok   bool
	}{
		{"[]", false},
		{`[{"project_id":"beta","service":"shortener","deployment_id":"blue","replica_id":"beta-1"}]`, true},
		{`[{"project_id":"beta","service":"shortener","deployment_id":"blue","replica_id":"alpha-1"}]`, false},
		{`[{"project_id":"alpha","service":"shortener","deployment_id":"blue"}]`, false},
		{`[{"project_id":"beta","service":"bench","deployment_id":"blue"}]`, false},
		{`{"error":"unavailable"}`, false},
		{"null", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tt.body)) }))
		c := settings{sample: true, api: srv.URL, ben: "secret"}
		obs := c.readAPI(srv.Client(), observation{Kind: "search", Project: "beta"}, "/logs", false)
		srv.Close()
		if (obs.Error == "") != tt.ok {
			t.Errorf("body %s, problem %q", tt.body, obs.Error)
		}
	}
}
