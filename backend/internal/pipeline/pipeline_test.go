package pipeline

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

func phase1(minNeeds int) []Node {
	return []Node{
		{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"},
		{ID: "synth", Needs: []string{"a", "b", "c", "d"}, MinNeeds: minNeeds},
	}
}

func TestValidate(t *testing.T) {
	bad := map[string][]Node{
		"duplicate":    {{ID: "a"}, {ID: "a"}},
		"empty id":     {{ID: ""}},
		"unknown need": {{ID: "a", Needs: []string{"x"}}},
		"2-cycle":      {{ID: "a", Needs: []string{"b"}}, {ID: "b", Needs: []string{"a"}}},
		"self-cycle":   {{ID: "a", Needs: []string{"a"}}},
	}
	for name, nodes := range bad {
		if err := Validate(nodes); err == nil {
			t.Errorf("%s: want error, got nil", name)
		}
	}
	if err := Validate(phase1(0)); err != nil {
		t.Errorf("phase-1 shape: %v", err)
	}
}

func TestWidth(t *testing.T) {
	if got := Width(phase1(0)); got != 4 {
		t.Errorf("phase-1 width = %d, want 4", got)
	}
	if got := Stages(phase1(0)); len(got) != 2 || !slices.Equal(got[0], []string{"a", "b", "c", "d"}) || !slices.Equal(got[1], []string{"synth"}) {
		t.Errorf("phase-1 stages = %v", got)
	}
	chain := []Node{{ID: "a"}, {ID: "b", Needs: []string{"a"}}, {ID: "c", Needs: []string{"b"}}}
	if got := Width(chain); got != 1 {
		t.Errorf("chain width = %d, want 1", got)
	}
}

func TestRunParallel(t *testing.T) {
	var barrier sync.WaitGroup
	barrier.Add(4)
	var synthOK []string
	results := Run(context.Background(), phase1(0), func(ctx context.Context, n Node, ok, failed []string) error {
		if n.ID == "synth" {
			synthOK = ok
			return nil
		}
		barrier.Done()
		barrier.Wait()
		return nil
	})
	if len(results) != 5 {
		t.Fatalf("results = %d, want 5", len(results))
	}
	for _, r := range results {
		if r.Err != nil || r.Skipped {
			t.Errorf("%s: err=%v skipped=%v", r.ID, r.Err, r.Skipped)
		}
	}
	slices.Sort(synthOK)
	if !slices.Equal(synthOK, []string{"a", "b", "c", "d"}) {
		t.Errorf("synth ok = %v", synthOK)
	}
}

func TestRunMinNeeds(t *testing.T) {
	boom := errors.New("boom")
	run := func(synthCalled *bool, synthFailed *[]string) func(context.Context, Node, []string, []string) error {
		return func(ctx context.Context, n Node, ok, failed []string) error {
			switch n.ID {
			case "synth":
				*synthCalled = true
				*synthFailed = failed
			case "a", "b":
				return boom
			}
			return nil
		}
	}
	byID := func(rs []Result) map[string]Result {
		m := map[string]Result{}
		for _, r := range rs {
			m[r.ID] = r
		}
		return m
	}

	var called bool
	var failed []string
	rs := byID(Run(context.Background(), phase1(1), run(&called, &failed)))
	slices.Sort(failed)
	if !called || !slices.Equal(failed, []string{"a", "b"}) {
		t.Errorf("MinNeeds 1: called=%v failed=%v", called, failed)
	}
	if rs["synth"].Skipped || rs["a"].Err != boom {
		t.Errorf("MinNeeds 1: results = %+v", rs)
	}

	called = false
	rs = byID(Run(context.Background(), phase1(0), run(&called, &failed)))
	if called || !rs["synth"].Skipped {
		t.Errorf("MinNeeds 0: called=%v synth=%+v", called, rs["synth"])
	}
}

func TestRunCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started sync.WaitGroup
	started.Add(4)
	var mu sync.Mutex
	var synthCalled bool
	rootsSawDone := 0
	go func() {
		started.Wait()
		cancel()
	}()
	done := make(chan []Result)
	go func() {
		done <- Run(ctx, phase1(0), func(ctx context.Context, n Node, ok, failed []string) error {
			if n.ID == "synth" {
				mu.Lock()
				synthCalled = true
				mu.Unlock()
				return nil
			}
			started.Done()
			<-ctx.Done()
			mu.Lock()
			rootsSawDone++
			mu.Unlock()
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	mu.Lock()
	defer mu.Unlock()
	if synthCalled {
		t.Error("synth ran after cancel")
	}
	if rootsSawDone != 4 {
		t.Errorf("roots that saw ctx done = %d, want 4", rootsSawDone)
	}
}

func TestRunStageByStage(t *testing.T) {
	// x is slow; b and c need only a, which is fast. Starting b and c as soon as a
	// is done would run three nodes at once, more than Width's slots.
	nodes := []Node{{ID: "x"}, {ID: "a"}, {ID: "b", Needs: []string{"a"}}, {ID: "c", Needs: []string{"a"}}}
	var mu sync.Mutex
	running, peak := 0, 0
	bStarted := make(chan struct{})
	Run(context.Background(), nodes, func(ctx context.Context, n Node, ok, failed []string) error {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		switch n.ID {
		case "x":
			select {
			case <-bStarted:
			case <-time.After(200 * time.Millisecond):
			}
		case "b":
			close(bStarted)
		}
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return nil
	})
	if w := Width(nodes); peak != w {
		t.Errorf("peak concurrency = %d, want Width %d", peak, w)
	}
}
