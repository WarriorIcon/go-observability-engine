// Check strict demo configuration and standalone survival after a broken stdout pipe.

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDemoRequiresVector(t *testing.T) {
	t.Setenv("PROJECT_ID", "alpha")
	t.Setenv("DEPLOYMENT_ID", "blue")
	t.Setenv("REPLICA_ID", "first")
	t.Setenv("LEDGER_PATH", "")
	t.Setenv("VECTOR_URL", "")
	if s, err := demoSender(); err == nil {
		s.Close(t.Context())
		t.Fatal("missing Vector configuration silently disabled delivery checks")
	}
}

func TestStandaloneClosedStdout(t *testing.T) {
	// Only a real process writing to descriptor 1 exercises Go's SIGPIPE behavior.
	if os.Getenv("GO_TEST_CLOSED_STDOUT") == "1" {
		sender := standaloneSender()
		sender.Access("live", "test", 307, "redirect")
		if err := sender.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		var metrics bytes.Buffer
		sender.WriteMetrics(&metrics)
		if !strings.Contains(metrics.String(), "telemetry_failed_total 1\n") {
			t.Fatal("expected a visible stdout write failure")
		}
		return
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStandaloneClosedStdout$")
	cmd.Env = append(os.Environ(), "GO_TEST_CLOSED_STDOUT=1")
	cmd.Stdout = writer
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("shortener exited after losing the stdout reader: %v", err)
	}
}
