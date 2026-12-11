package icue

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLive reads the iCUE running on this PC for a few seconds, read-only, as the app does. It runs only with
// ICUE_LIVE=1 (on the owner's PC: `ICUE_LIVE=1 go test ./internal/icue -run Live -v`) and logs each sensor's
// group, name and unit, never its id, which holds the devices' serial numbers.
func TestLive(t *testing.T) {
	if os.Getenv("ICUE_LIVE") != "1" {
		t.Skip("ICUE_LIVE=1 reads the iCUE running on this PC")
	}
	r := New(nil)
	r.every = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	deadline := time.Now().Add(10 * time.Second)
	for r.Snapshot().Status != OK && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	first := r.Snapshot()
	if first.Status != OK {
		t.Fatalf("iCUE: %s %s", first.Status, first.Detail)
	}
	time.Sleep(3 * time.Second) // pushes and a GetSensors or two
	last := r.Snapshot()
	if last.Status != OK || len(last.Sensors) == 0 {
		t.Fatalf("after 3 s: %s %s, %d sensors", last.Status, last.Detail, len(last.Sensors))
	}
	changed := 0
	for i, s := range last.Sensors {
		if i < len(first.Sensors) && s.Value != first.Sensors[i].Value {
			changed++
		}
		v, unit, ok := Value(s.Value)
		t.Logf("%-28s %-34q %10.2f %-7s ok=%v", Group(s.ID), s.Name, v, unit, ok)
	}
	t.Logf("%d sensors; %d values changed in 3 s", len(last.Sensors), changed)
}
