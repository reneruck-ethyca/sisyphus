package review

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/reneruck/sisyphus/internal/container"
)

// MemPeak is the most memory (bytes) a run's agent container and its stack's containers held, sampled.
type MemPeak struct {
	Agent int64 `json:"agent,omitempty"`
	Stack int64 `json:"stack,omitempty"`
}

var memEvery = 15 * time.Second

// sampleMem records peaks until ctx ends; with nothing running it doesn't ask the runtime.
func (r *Reviewer) sampleMem(ctx context.Context) {
	t := time.NewTicker(memEvery)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !r.anyRunning() {
			continue
		}
		stats, err := r.rt.Stats(ctx)
		if err != nil {
			if !failing {
				slog.Debug("sampling container memory", "err", err)
			}
			failing = true
			continue
		}
		failing = false
		r.applySample(stats)
	}
}

func (r *Reviewer) anyRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.active {
		if n := len(r.st.Runs[key]); n > 0 && r.st.Runs[key][n-1].Status == Running {
			return true
		}
	}
	return false
}

// applySample raises the peaks of every running run that stats show, and saves if one rose.
func (r *Reviewer) applySample(stats []container.Stat) {
	r.mu.Lock()
	changed := false
	defer func() {
		r.mu.Unlock()
		if changed {
			r.host.Changed()
		}
	}()
	for key := range r.active {
		runs := r.st.Runs[key]
		if len(runs) == 0 || runs[len(runs)-1].Status != Running {
			continue
		}
		run := &runs[len(runs)-1]
		rose := raisePeak(&run.Mem, run.Container, run.Stack, stats)
		for i := range run.Nodes {
			n := &run.Nodes[i]
			if n.Status == Running {
				rose = raisePeak(&n.Mem, n.Container, n.Stack, stats) || rose
			}
		}
		if rose {
			r.writeRunJSON(*run)
			r.saveLocked()
			changed = true
		}
	}
}

func raisePeak(p **MemPeak, ctr string, stack *StackRun, stats []container.Stat) bool {
	var agent, stk int64
	for _, s := range stats {
		switch {
		case ctr != "" && s.ID != "" && strings.HasPrefix(ctr, s.ID):
			agent += s.Mem
		case stack != nil && strings.HasPrefix(s.Name, stack.Project+"-"):
			stk += s.Mem
		}
	}
	cur := MemPeak{}
	if *p != nil {
		cur = **p
	}
	next := MemPeak{Agent: max(cur.Agent, agent), Stack: max(cur.Stack, stk)}
	if next == cur {
		return false
	}
	*p = &next
	return true
}
