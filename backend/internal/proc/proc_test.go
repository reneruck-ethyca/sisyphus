package proc

import (
	"context"
	"testing"
	"time"
)

// git fetch leaves `git maintenance run --auto --detach` holding its stderr;
// Run must return once the command itself exits.
func TestRunReturnsWhenADetachedChildKeepsThePipe(t *testing.T) {
	old := waitDelay
	waitDelay = 100 * time.Millisecond
	defer func() { waitDelay = old }()
	done := make(chan struct{})
	var out string
	var err error
	go func() {
		out, err = Run(context.Background(), t.TempDir(), "sh", "-c", "sleep 30 & echo ok")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run waited for the background child")
	}
	if err != nil || out != "ok" {
		t.Fatalf("Run = %q, %v; want ok, nil", out, err)
	}
}
