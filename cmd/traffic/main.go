// Command traffic runs synthetic workloads and records the responses seen by the client.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type settings struct {
	id, dir, public, api, vector string
	alpha, beta                  string
	alice, ben, demoToken        string
	duration                     time.Duration
	rps, betaRPS, fault, search  int
	requests                     int
	unknown, allowErrors, sample bool
	seed                         int64
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "traffic:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || !slices.Contains([]string{"demo", "drive", "bench", "load"}, args[0]) {
		return errors.New("usage: traffic {demo|drive|bench|load} [-h]")
	}
	mode := args[0]
	c := settings{
		public: strings.TrimSuffix(os.Getenv("PUBLIC_URL"), "/"),
		api:    "http://logapi:8080", vector: "http://vector:8083",
		alpha: "http://url-shortener-alpha:8080", beta: "http://url-shortener-beta:8080",
		alice: os.Getenv("ALICE_PASSWORD"), ben: os.Getenv("BEN_PASSWORD"),
		duration: 150 * time.Second, rps: 10, betaRPS: 10,
	}
	if c.public == "" {
		c.public = "http://127.0.0.1:18080"
	}
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	flags.StringVar(&c.id, "run-id", fmt.Sprintf("%s-%d", mode, time.Now().UnixNano()), "unique run identifier")
	flags.StringVar(&c.dir, "reports", "/reports", "local evidence directory")
	var count string
	switch mode {
	case "load":
		flags.StringVar(&count, "requests", "", "total redirects shared across both projects, defaults to one minute")
		flags.IntVar(&c.rps, "rps", 100, "combined redirects/s across both projects")
		flags.IntVar(&c.fault, "fault-every", 5, "fail every Nth Alpha attempt, zero disables")
	case "drive":
		flags.BoolVar(&c.sample, "sample-delivery", false, "probe two redirect IDs per project per second for visibility")
		flags.Int64Var(&c.seed, "seed", 1, "repeatable sample selection")
		flags.DurationVar(&c.duration, "duration", time.Minute, "traffic duration")
		flags.IntVar(&c.rps, "rps", 10, "Alpha redirects/s, zero disables")
		flags.IntVar(&c.betaRPS, "beta-rps", 10, "Beta redirects/s, zero disables")
		flags.IntVar(&c.fault, "fault-every", 0, "route every Nth Alpha request to the test failure")
		flags.IntVar(&c.search, "beta-search-rps", 0, "authenticated Beta log searches/s")
		flags.BoolVar(&c.unknown, "unknown", false, "use missing codes for all Alpha redirects")
		flags.BoolVar(&c.allowErrors, "allow-errors", false, "record unexpected responses during a failure test without failing")
	case "bench":
		flags.DurationVar(&c.duration, "duration", time.Minute, "whole seconds of offered load")
		flags.IntVar(&c.rps, "rps", 1000, "events/s, multiple of 25")
		flags.Int64Var(&c.seed, "seed", 1, "reproducible visibility sampling seed")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || !regexp.MustCompile(`^[A-Za-z0-9-]{1,48}$`).MatchString(c.id) {
		return errors.New("expected only flags and a run ID of 1–48 letters, digits or hyphens")
	}
	if mode == "load" {
		if err := c.planLoad(count); err != nil {
			return err
		}
	}
	if c.duration <= 0 || c.duration > time.Hour || c.rps < 0 || c.rps > 10000 ||
		c.betaRPS < 0 || c.betaRPS > 1000 || c.fault < 0 || c.search < 0 || c.search > 100 ||
		(c.unknown && c.fault > 0) || (mode == "drive" && c.rps > 1000) {
		return errors.New("invalid duration, rate or combination of faults")
	}
	if c.sample && (c.duration%time.Second != 0 || c.rps < 2 || c.betaRPS < 2 || c.alice == "" || c.ben == "") {
		return errors.New("delivery sampling needs whole seconds, both credentials and at least two redirects per second per project")
	}
	if (mode == "demo" || c.search > 0) && c.ben == "" ||
		(mode == "demo" || mode == "bench") && c.alice == "" {
		return errors.New("missing demo account passwords")
	}
	if mode == "bench" && (c.rps == 0 || c.rps%batchSize != 0 || c.duration%time.Second != 0) {
		return errors.New("bench requires whole seconds and a positive multiple of 25 events/s")
	}
	if mode != "bench" && os.Getenv("SHARED_WORKLOAD") == "1" {
		c.demoToken = os.Getenv("DEMO_TOKEN")
		if strings.TrimSpace(c.demoToken) == "" {
			return errors.New("shared workload requires DEMO_TOKEN")
		}
	}
	if err := os.MkdirAll(c.dir, 0750); err != nil {
		return err
	}
	base := filepath.Join(c.dir, c.id)
	raw, err := os.OpenFile(base+".ndjson", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	// Keep a 307 as evidence. Never visit the destination or forward credentials.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	fmt.Printf("Running %s, writing %s.ndjson\n", c.id, base)
	if mode == "bench" {
		report, err := benchmark(c, client, raw)
		return errors.Join(err, raw.Close(), writeReport(base, report, os.Stdout))
	}
	var output io.Writer = os.Stdout
	if mode == "load" {
		c.describeLoad()
		output = io.Discard // Keep the JSON report in the private report directory.
	}
	report, err := drive(c, client, raw, mode == "demo")
	if mode == "load" {
		err = errors.Join(err, report.summarizeLoad(c.requests))
	}
	return errors.Join(err, raw.Close(), writeReport(base, report, output))
}

// A setup failure has no report. Keep a partial report if a run failed later.
func writeReport[T driveReport | benchReport](base string, report *T, output io.Writer) error {
	if report == nil {
		return nil
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(output, string(data))
	return os.WriteFile(base+".json", append(data, '\n'), 0600)
}

// request consumes the full body so measured durations include response transfer.
// Only classify errors: a Go URL error can contain the short code.
func request(client *http.Client, req *http.Request, timeout time.Duration) (int, http.Header, []byte, string) {
	ctx, cancel := context.WithTimeout(req.Context(), timeout)
	defer cancel()
	res, err := client.Do(req.WithContext(ctx))
	var body []byte
	if err == nil {
		defer res.Body.Close()
		const maxBody = 1 << 20
		body, err = io.ReadAll(io.LimitReader(res.Body, maxBody+1))
		if len(body) > maxBody {
			return 0, nil, nil, "response_too_large"
		}
		if err == nil {
			return res.StatusCode, res.Header, body, ""
		}
	}
	var timeoutErr net.Error
	if errors.As(err, &timeoutErr) && timeoutErr.Timeout() {
		return 0, nil, nil, "timeout"
	}
	return 0, nil, nil, "transport"
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// p95 uses nearest rank. A missing observation has no percentile.
func p95(samples []float64) *float64 {
	if len(samples) == 0 {
		return nil
	}
	slices.Sort(samples)
	return &samples[(95*len(samples)-1)/100]
}
