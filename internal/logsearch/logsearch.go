// Package logsearch defines log events and validates project, time and filter constraints.
package logsearch

import (
	"errors"
	"regexp"
	"time"

	"github.com/WarriorIcon/go-observability-engine/internal/access"
)

// Event omits the opaque benchmark payload and all transport metadata.
type Event struct {
	TS         time.Time `json:"ts"`
	Project    string    `json:"project_id"`
	Service    string    `json:"service"`
	RunID      string    `json:"run_id"`
	EventID    string    `json:"event_id"`
	RequestID  string    `json:"request_id"`
	AppEventID string    `json:"app_event_id,omitempty"`
	Deployment string    `json:"deployment_id"`
	Replica    string    `json:"replica_id"`
	Kind       string    `json:"kind"`
	Status     *int      `json:"status"`
	Reason     string    `json:"reason"`
}

// Query includes Start and excludes End. Empty optional filters match all values.
type Query struct {
	Scope               access.Scope
	Service             string
	Start, End          time.Time
	Deployment, EventID string
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,256}$`)

func (q Query) Validate() error {
	if !q.Scope.Valid() || (q.Service != "shortener" && q.Service != "shortener-app" && q.Service != "bench") {
		return errors.New("invalid log scope")
	}
	if !q.End.After(q.Start) || q.End.Sub(q.Start) > 15*time.Minute {
		return errors.New("expected a positive window of at most 15 minutes")
	}
	if (q.Deployment != "" && !identifier.MatchString(q.Deployment)) ||
		(q.EventID != "" && !identifier.MatchString(q.EventID)) {
		return errors.New("invalid log filter")
	}
	return nil
}
