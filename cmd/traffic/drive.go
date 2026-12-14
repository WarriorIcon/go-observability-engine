// Schedule redirects and API reads, including controlled failures on Alpha during the demo.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type observation struct {
	Kind       string          `json:"kind"`
	Project    string          `json:"project_id"`
	Run        string          `json:"run_id"`
	Scheduled  time.Time       `json:"scheduled"`
	Time       time.Time       `json:"ts"`
	Request    string          `json:"request_id,omitempty"`
	Event      string          `json:"event_id,omitempty"`
	AppEvent   string          `json:"app_event_id,omitempty"`
	Expected   int             `json:"expected_status"`
	Status     int             `json:"status"`
	Elapsed    float64         `json:"elapsed_ms"`
	Error      string          `json:"error,omitempty"`
	Visibility *probe          `json:"visibility,omitempty"`
	Response   json.RawMessage `json:"response,omitempty"`
}

type totals struct {
	Requests int         `json:"requests"`
	Errors   int         `json:"errors"`
	Statuses map[int]int `json:"status_counts"`
	P95      *float64    `json:"p95_ms"`
	timings  []float64
}

type driveReport struct {
	ID       string             `json:"run_id"`
	Start    time.Time          `json:"start"`
	End      time.Time          `json:"end"`
	FaultEnd *time.Time         `json:"fault_end,omitempty"`
	Results  map[string]*totals `json:"results"`
	APIPass  *bool              `json:"api_pass,omitempty"`
}

func (c settings) createLink(client *http.Client, base, project string) (string, error) {
	payload := `{"destination":"https://example.com/` + project + `"}`
	if c.demoToken != "" {
		payload = `{"url":"https://example.com/` + project + `"}`
	}
	req, err := http.NewRequest("POST", base+"/links", strings.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	status, _, body, problem := request(client, req, 5*time.Second)
	var link struct{ Code string }
	if status != 201 || json.Unmarshal(body, &link) != nil || link.Code == "" {
		return "", fmt.Errorf("%s link creation failed (status %d %s)", project, status, problem)
	}
	return url.PathEscape(link.Code), nil
}

func (c settings) route(project, code string, sequence int, offset time.Duration, demo bool) (string, int) {
	if project == "alpha" {
		if c.unknown {
			return "missing-" + c.id, 404
		}
		every := c.fault
		if demo && offset >= 30*time.Second && offset < 90*time.Second {
			every = 5
		}
		if every > 0 && sequence%every == 0 {
			return "__fault", 503
		}
	}
	return code, 307
}

var eventID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,192}$`)

// The edge owns the injected fault. Only forwarded requests have a second
// receipt from the app. Never copy malformed response headers into reports.
func (o *observation) receipts(headers http.Header, fault bool) {
	edge := headers.Values("X-Edge-Event-ID")
	app := headers.Values("X-Event-ID")
	switch {
	case len(edge) != 1 || !eventID.MatchString(edge[0]):
		o.Error = "invalid_edge_event_id"
	case fault && len(app) != 0:
		o.Error = "unexpected_app_event_id"
	case !fault && (len(app) != 1 || !eventID.MatchString(app[0]) || app[0] == edge[0]):
		o.Error = "invalid_app_event_id"
	default:
		o.Event = edge[0]
		if !fault {
			o.AppEvent = app[0]
		}
	}
}

func (c settings) redirect(client *http.Client, base, code string, sequence int, o observation) observation {
	o.Request = fmt.Sprintf("req-%04d", sequence)
	req, err := http.NewRequest("GET", base+"/r/"+code, nil)
	if err != nil {
		o.Error = "invalid_request"
		return o
	}
	if c.demoToken != "" {
		req.Header.Set("X-Demo-Token", c.demoToken)
	} else {
		o.Event = o.Run + "-access-" + o.Request
	}
	req.Header.Set("X-Run-ID", o.Run)
	req.Header.Set("X-Request-ID", o.Request)
	start := time.Now()
	status, headers, _, problem := request(client, req, 3*time.Second)
	o.Status, o.Time, o.Elapsed = status, start.UTC(), millis(time.Since(start))
	switch {
	case problem != "":
		o.Error = problem
	case status != o.Expected:
		o.Error = "unexpected_status"
	case status == 307 && headers.Get("Location") != "https://example.com/"+o.Project:
		o.Error = "wrong_destination"
	case c.demoToken != "":
		o.receipts(headers, code == "__fault")
	case headers.Get("X-Event-ID") != o.Event:
		o.Error = "wrong_event_id"
	}
	return o
}

func (c settings) readAPI(client *http.Client, o observation, suffix string, save bool) observation {
	req, err := http.NewRequest("GET", c.api+"/v1/projects/"+o.Project+suffix, nil)
	if err != nil {
		o.Error = "invalid_request"
		return o
	}
	if o.Project == "alpha" {
		req.SetBasicAuth("alice", c.alice)
	} else {
		req.SetBasicAuth("ben", c.ben)
	}
	start := time.Now()
	status, _, body, problem := request(client, req, 3*time.Second)
	o.Status, o.Time, o.Elapsed = status, start.UTC(), millis(time.Since(start))
	switch {
	case problem != "":
		o.Error = problem
	case status != 200:
		o.Error = "unexpected_status"
	case !json.Valid(body):
		o.Error = "invalid_json"
	case o.Kind == "search":
		var rows []struct {
			Project    string `json:"project_id"`
			Service    string `json:"service"`
			Deployment string `json:"deployment_id"`
			Replica    string `json:"replica_id"`
		}
		// The delivery workload warms up Beta before it times the first search.
		if json.Unmarshal(body, &rows) != nil || rows == nil || (c.sample && len(rows) == 0) {
			o.Error = "invalid_search"
		}
		for _, row := range rows {
			if row.Project != o.Project || row.Service != "shortener" || row.Deployment != "blue" || (c.sample && row.Replica != o.Project+"-1") {
				o.Error = "wrong_scope"
				break
			}
		}
	case o.Kind == "incident":
		var result struct {
			Project string `json:"project_id"`
			Partial *bool  `json:"partial"`
		}
		if json.Unmarshal(body, &result) != nil || result.Project != o.Project || result.Partial == nil || *result.Partial {
			o.Error = "incomplete_incident"
		}
	}
	if save && json.Valid(body) {
		o.Response = body
	}
	return o
}

// Fixed arrival times keep a slow response from silently reducing the offered load.
func schedule(start time.Time, duration time.Duration, rps int, send func(int, time.Time)) {
	var pending sync.WaitGroup
	for n := 0; rps > 0; n++ {
		offset := time.Duration(n) * time.Second / time.Duration(rps)
		if offset >= duration {
			break
		}
		slot := start.Add(offset)
		time.Sleep(time.Until(slot))
		pending.Go(func() { send(n+1, slot) })
	}
	pending.Wait()
}

func drive(c settings, client *http.Client, raw io.Writer, demo bool) (*driveReport, error) {
	type target struct {
		project, base, code string
		rps                 int
	}
	targets := []target{{"alpha", c.alpha, "", c.rps}, {"beta", c.beta, "", c.betaRPS}}
	for i, t := range targets {
		active := t.rps > 0
		if c.requests > 0 {
			active = i < c.requests
		} // A single request needs only Alpha.
		if active && !(c.unknown && t.project == "alpha") {
			code, err := c.createLink(client, t.base, t.project)
			if err != nil {
				return nil, err
			}
			targets[i].code = code
		}
	}
	start := time.Now().Add(50 * time.Millisecond)
	end := start.Add(c.duration)
	report := &driveReport{ID: c.id, Start: start.UTC(), End: end.UTC(), Results: make(map[string]*totals)}
	var workers sync.WaitGroup
	events := make(chan observation, 128)
	send := func(t target, seq int, slot time.Time) observation {
		code, want := c.route(t.project, t.code, seq, slot.Sub(start), demo)
		o := observation{Kind: "redirect", Run: c.id, Project: t.project, Scheduled: slot.UTC(), Expected: want}
		return c.redirect(client, t.base, code, seq, o)
	}
	if c.requests > 0 {
		// A single clock gives the requested total even for odd rates and counts.
		// Each project has its own request sequence, just like the verified demo.
		workers.Go(func() {
			schedule(start, c.duration, c.rps, func(n int, slot time.Time) {
				t := targets[(n-1)%len(targets)]
				seq := (n + 1) / 2
				events <- send(t, seq, slot)
			})
		})
	} else {
		for _, t := range targets {
			workers.Go(func() {
				var sampled map[int]bool
				if c.sample {
					sampled = sampleIDs(c.seed, int(c.duration/time.Second), t.rps)
				}
				slots := make(chan struct{}, 2)
				schedule(start, c.duration, t.rps, func(n int, slot time.Time) {
					o := send(t, n, slot)
					if sampled[n-1] && o.Event != "" {
						// Start the clock at redirect dispatch, including the redirect itself.
						probe := poll(c, client, slots, t.project, "shortener", o.Event, o.Time)
						o.Visibility = &probe
					}
					events <- o
				})
			})
		}
	}
	if c.search > 0 || demo {
		workers.Go(func() {
			kind, duration, rps, path := "search", c.duration, c.search, "/logs?service=shortener&deployment=blue"
			if demo {
				kind, duration, rps, path = "incident", 50*time.Second, 2, "/incident?service=shortener"
			}
			schedule(start, duration, rps, func(_ int, slot time.Time) {
				o := observation{Kind: kind, Run: c.id, Project: "beta", Scheduled: slot.UTC(), Expected: 200}
				events <- c.readAPI(client, o, path, false)
			})
		})
	}
	if demo {
		faultEnd := start.Add(90 * time.Second).UTC()
		report.FaultEnd = &faultEnd
		workers.Go(func() {
			for _, slot := range []time.Time{start.Add(80 * time.Second), end} {
				time.Sleep(time.Until(slot))
				o := observation{Kind: "incident", Run: c.id, Project: "alpha", Scheduled: slot.UTC(), Expected: 200}
				events <- c.readAPI(client, o, "/incident?service=shortener", true)
				if slot == end {
					events <- c.readAPI(client, o, "/incident?service=shortener&end="+faultEnd.Format(time.RFC3339Nano), true)
				}
			}
		})
	}
	go func() {
		workers.Wait()
		// Also honor the interval for the zero-traffic control.
		time.Sleep(time.Until(end))
		close(events)
	}()
	enc := json.NewEncoder(raw)
	var err error
	// One consumer checks uniqueness within each tenant before writing evidence.
	seen := map[string]map[string]bool{"alpha": {}, "beta": {}}
	for o := range events {
		if c.demoToken != "" && o.Kind == "redirect" && o.Error == "" {
			ids := seen[o.Project]
			if ids[o.Event] || ids[o.AppEvent] {
				o.Error = "duplicate_event_id"
			}
			ids[o.Event] = true
			if o.AppEvent != "" {
				ids[o.AppEvent] = true
			}
		}
		if err == nil {
			err = enc.Encode(o)
		}
		key := o.Project + "_" + o.Kind
		t := report.Results[key]
		if t == nil {
			t = &totals{Statuses: make(map[int]int)}
			report.Results[key] = t
		}
		t.Requests++
		t.Statuses[o.Status]++
		t.timings = append(t.timings, o.Elapsed)
		if o.Error != "" {
			t.Errors++
		}
	}
	for key, t := range report.Results {
		t.P95 = p95(t.timings)
		if t.Errors > 0 && !c.allowErrors {
			err = errors.Join(err, fmt.Errorf("%s: %d unexpected responses, see client evidence", key, t.Errors))
		}
	}
	if demo {
		t := report.Results["beta_incident"]
		pass := t.Requests == 100 && t.Errors == 0 && *t.P95 <= 500
		report.APIPass = &pass
		live := c.public + "/projects/alpha/incident?service=shortener"
		fmt.Printf("Live     %s\nIncident %s&end=%s\n", live, live, report.FaultEnd.Format(time.RFC3339Nano))
	}
	return report, err
}
