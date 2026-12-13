// Plan a fixed-size, evenly shared redirect workload and summarize what the client saw.

package main

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

// RPS is the combined arrival rate. An omitted total means one minute of traffic.
func (c *settings) planLoad(count string) error {
	if c.rps < 1 || c.rps > 1000 {
		return errors.New("RPS must be between 1 and 1000 across both projects")
	}
	c.requests = 60 * c.rps
	if count != "" {
		n, err := strconv.Atoi(count)
		if err != nil || n <= 0 {
			return errors.New("REQUESTS must be a positive whole number, for example 100000")
		}
		if n > 3600*c.rps {
			return fmt.Errorf("this run exceeds one hour at %d RPS. Reduce REQUESTS or raise RPS", c.rps)
		}
		c.requests = n
	}
	c.duration = time.Duration(c.requests) * time.Second / time.Duration(c.rps)
	return nil
}

func (c settings) describeLoad() {
	fmt.Printf("Sending %d redirects at %d requests/s total over %s (Alpha %d, Beta %d).\n", c.requests, c.rps, c.duration.Round(time.Millisecond), (c.requests+1)/2, c.requests/2)
	if c.fault > 0 {
		fmt.Printf("Alpha injects one HTTP 503 per %d attempts (%d planned failures).\n", c.fault, (c.requests+1)/2/c.fault)
	} else {
		fmt.Println("No failures injected.")
	}
}

func (r *driveReport) summarizeLoad(expected int) error {
	// A setup error is returned directly by drive.
	if r == nil {
		return nil
	}
	var attempts int
	for _, project := range []string{"alpha", "beta"} {
		t := r.Results[project+"_redirect"]
		if t == nil {
			continue
		}
		attempts += t.Requests
		fmt.Printf("%s   %d attempts, %d redirects, %d HTTP 503s, %d unexpected results, p95 %.2f ms\n", project, t.Requests, t.Statuses[307], t.Statuses[503], t.Errors, *t.P95)
	}
	if attempts != expected {
		return fmt.Errorf("scheduled %d attempts, recorded %d", expected, attempts)
	}
	return nil
}
