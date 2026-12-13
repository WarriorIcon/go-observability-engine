// Send synthetic events directly to Vector and time how soon the API can find them.

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	batchSize  = 25
	recordSize = 1024 // encoded record, excluding NDJSON delimiter
	maxPosts   = 40
	maxLookups = 4
)

type benchReport struct {
	ID             string         `json:"run_id"`
	Start          time.Time      `json:"start"`
	End            time.Time      `json:"end"`
	Seed           int64          `json:"seed"`
	Rate           int            `json:"target_eps"`
	Sent           int            `json:"sent"`
	Missed         int            `json:"missed"`
	MissedSlots    int            `json:"missed_post_slots"`
	Offered        float64        `json:"offered_eps"`
	Acknowledged   int            `json:"acknowledged"`
	Unknown        int            `json:"unknown"`
	Samples        int            `json:"samples"`
	Visible        int            `json:"visible_by_2s"`
	Fraction       float64        `json:"visibility_fraction"`
	Late           int            `json:"visible_after_2s"`
	Unseen         int            `json:"unseen"`
	UnsentSamples  int            `json:"unsent_samples"`
	Observed       int            `json:"observed"`
	P95            *float64       `json:"p95_ms"`
	Pass           bool           `json:"visibility_pass"`
	LookupOutcomes map[string]int `json:"lookup_outcomes"`
}

type post struct {
	Time    time.Time `json:"ts"`
	IDs     []string  `json:"event_ids"`
	Status  int       `json:"status"`
	Elapsed float64   `json:"elapsed_ms"`
	Outcome string    `json:"outcome"`
	Error   string    `json:"error,omitempty"`
}

type probe struct {
	Event    string         `json:"event_id"`
	Time     time.Time      `json:"sent_at"`
	Outcomes map[string]int `json:"outcomes"`
	HitMS    *float64       `json:"hit_ms"`
}

// sampleIDs chooses distinct indices in each second without retrying collisions.
func sampleIDs(seed int64, seconds, rate int) map[int]bool {
	rng := rand.New(rand.NewSource(seed))
	chosen := make(map[int]bool, 2*seconds)
	for s := range seconds {
		a, b := rng.Intn(rate), rng.Intn(rate-1)
		if b >= a {
			b++
		}
		chosen[s*rate+a], chosen[s*rate+b] = true, true
	}
	return chosen
}

func encodeBatch(run string, first int, now time.Time) (*bytes.Buffer, []string) {
	var body bytes.Buffer
	body.Grow(batchSize * (recordSize + 1))
	ids := make([]string, batchSize)
	ts := now.UTC().Format("2006-01-02T15:04:05.000Z")
	for i := range ids {
		req := fmt.Sprintf("bench-%06d", first+i+1)
		ids[i] = run + "-access-" + req
		event := map[string]any{
			"ts": ts, "project_id": "alpha", "service": "bench", "run_id": run,
			"event_id": ids[i], "request_id": req, "deployment_id": "blue",
			"replica_id": "bench-1", "kind": "access", "status": 307,
			"reason": "synthetic", "payload": "",
		}
		// All fields are JSON primitives. The bounded run ID keeps the header below 1 KiB.
		header, _ := json.Marshal(event)
		event["payload"] = strings.Repeat("x", recordSize-len(header))
		row, _ := json.Marshal(event)
		body.Write(row)
		body.WriteByte('\n')
	}
	return &body, ids
}

// The deadline starts when the batch is sent, including time waiting for a lookup slot.
func poll(c settings, client *http.Client, slots chan struct{}, project, service, id string, sent time.Time) probe {
	p := probe{Event: id, Time: sent.UTC(), Outcomes: make(map[string]int)}
	ctx, cancel := context.WithDeadline(context.Background(), sent.Add(5*time.Second))
	defer cancel()
	path := c.api + "/v1/projects/" + project + "/logs/" + id + "?service=" + service + "&start=" + sent.Add(-time.Second).UTC().Format(time.RFC3339Nano)
	req, err := http.NewRequestWithContext(ctx, "GET", path, nil)
	if err != nil {
		p.Outcomes["invalid_request"]++
		return p
	}
	if project == "beta" {
		req.SetBasicAuth("ben", c.ben)
	} else {
		req.SetBasicAuth("alice", c.alice)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			p.Outcomes["deadline"]++
			return p
		case slots <- struct{}{}:
		}
		status, _, body, problem := request(client, req, 2*time.Second)
		elapsed := time.Since(sent)
		<-slots
		if problem != "" {
			p.Outcomes[problem]++
		} else {
			p.Outcomes[strconv.Itoa(status)]++
		}
		if status == 200 {
			var row struct {
				Project string `json:"project_id"`
				Event   string `json:"event_id"`
				Service string `json:"service"`
				Replica string `json:"replica_id"`
			}
			if json.Unmarshal(body, &row) != nil || row.Project != project || row.Service != service || row.Event != id || (service == "shortener" && row.Replica != project+"-1") {
				p.Outcomes["wrong_event"]++
			} else if elapsed <= 5*time.Second {
				ms := millis(elapsed)
				p.HitMS = &ms
			}
			return p
		}
		select {
		case <-ctx.Done():
			p.Outcomes["deadline"]++
			return p
		case <-ticker.C:
		}
	}
}

// offer skips missed slots rather than sending a catch-up burst. Visibility probes
// are independent of the POST response, which may await a full Vector batch.
func offer(c settings, client *http.Client, start time.Time, evidence chan<- any) {
	defer close(evidence)
	var workers sync.WaitGroup
	posts := make(chan struct{}, maxPosts)
	lookups := make(chan struct{}, maxLookups)
	seconds := int(c.duration / time.Second)
	samples := sampleIDs(c.seed, seconds, c.rps)
	for first := 0; first < c.rps*seconds; first += batchSize {
		slot := start.Add(time.Duration(first) * time.Second / time.Duration(c.rps))
		time.Sleep(time.Until(slot))
		if time.Since(slot) >= batchSize*time.Second/time.Duration(c.rps) {
			continue
		}
		select {
		case posts <- struct{}{}:
		default:
			continue
		}
		body, ids := encodeBatch(c.id, first, time.Now())
		req, err := http.NewRequest("POST", c.vector, body)
		if err != nil {
			<-posts
			continue
		}
		req.Header.Set("Content-Type", "application/x-ndjson")
		sent := time.Now()
		workers.Go(func() {
			status, _, _, problem := request(client, req, 35*time.Second)
			<-posts
			result := post{Time: sent.UTC(), IDs: ids, Status: status, Elapsed: millis(time.Since(sent)), Outcome: "unknown", Error: problem}
			if status >= 200 && status < 300 {
				result.Outcome = "acknowledged"
			}
			evidence <- result
		})
		for i, id := range ids {
			if samples[first+i] {
				workers.Go(func() { evidence <- poll(c, client, lookups, "alpha", "bench", id, sent) })
			}
		}
	}
	time.Sleep(time.Until(start.Add(c.duration)))
	workers.Wait()
}

func benchmark(c settings, client *http.Client, raw io.Writer) (*benchReport, error) {
	ids, err := os.OpenFile(filepath.Join(c.dir, c.id+".ids"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	list := bufio.NewWriter(ids)
	enc := json.NewEncoder(raw)
	start := time.Now().Add(50 * time.Millisecond)
	report := &benchReport{
		ID: c.id, Start: start.UTC(), End: start.Add(c.duration).UTC(), Seed: c.seed, Rate: c.rps,
		Samples: 2 * int(c.duration/time.Second), LookupOutcomes: make(map[string]int),
	}
	// A missed POST slot must never make a visibility score look better.
	report.UnsentSamples = report.Samples
	var hits []float64
	evidence := make(chan any, 64)
	go offer(c, client, start, evidence)
	for record := range evidence {
		if err == nil {
			err = enc.Encode(record)
		}
		switch r := record.(type) {
		case post:
			report.Sent += len(r.IDs)
			for _, id := range r.IDs {
				// bufio.Writer preserves any write error for Flush below.
				fmt.Fprintln(list, id)
			}
			if r.Outcome == "acknowledged" {
				report.Acknowledged += len(r.IDs)
			} else {
				report.Unknown += len(r.IDs)
			}
		case probe:
			report.UnsentSamples--
			for key, n := range r.Outcomes {
				report.LookupOutcomes[key] += n
			}
			if r.HitMS != nil {
				hits = append(hits, *r.HitMS)
				if *r.HitMS <= 2000 {
					report.Visible++
				}
			}
		}
	}
	report.Observed = len(hits)
	report.Late = report.Observed - report.Visible
	report.Unseen = report.Samples - report.UnsentSamples - report.Observed
	report.Fraction = float64(report.Visible) / float64(report.Samples)
	report.P95 = p95(hits)
	report.Missed = c.rps*int(c.duration/time.Second) - report.Sent
	report.MissedSlots = report.Missed / batchSize
	report.Offered = float64(report.Sent) / c.duration.Seconds()
	report.Pass = 100*report.Visible >= 95*report.Samples
	return report, errors.Join(err, list.Flush(), ids.Close())
}
