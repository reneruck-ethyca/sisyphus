package review

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/reneruck/sisyphus/internal/container"
	"github.com/reneruck/sisyphus/internal/tracker"
)

const oneGiB = int64(1) << 30

func memRun(r *Reviewer, run Run) {
	run.Status = Running
	run.Dir = r.dir
	r.mu.Lock()
	r.st.Runs["k"] = []Run{run}
	r.claimLocked("k", func(error) {}, 0)
	r.mu.Unlock()
}

func memOf(r *Reviewer) Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.st.Runs["k"][0]
}

func TestApplySampleKeepsPeaks(t *testing.T) {
	r := newFixture(t).r
	memRun(r, Run{ID: "r1", Container: "abc123def"})
	r.applySample([]container.Stat{{ID: "abc123", Mem: oneGiB}})
	r.applySample([]container.Stat{{ID: "abc123", Mem: oneGiB / 2}})
	if m := memOf(r).Mem; m == nil || m.Agent != oneGiB {
		t.Fatalf("mem = %+v", m)
	}
}

func TestApplySampleSumsStack(t *testing.T) {
	r := newFixture(t).r
	memRun(r, Run{ID: "r1", Container: "abc", Stack: &StackRun{Project: "proj-pr-1"}})
	r.applySample([]container.Stat{{ID: "x", Name: "proj-pr-1-db-1", Mem: oneGiB}, {ID: "y", Name: "proj-pr-1-web-1", Mem: 2 * oneGiB}, {ID: "z", Name: "other-db-1", Mem: oneGiB}})
	if m := memOf(r).Mem; m == nil || m.Stack != 3*oneGiB {
		t.Fatalf("mem = %+v", m)
	}
}

func TestApplySampleNodes(t *testing.T) {
	r := newFixture(t).r
	memRun(r, Run{ID: "r1", Nodes: []NodeRun{{ID: "n", Status: Running, Container: "nodectr1"}}})
	r.applySample([]container.Stat{{ID: "nodectr", Mem: oneGiB}})
	run := memOf(r)
	if run.Mem != nil || run.Nodes[0].Mem == nil || run.Nodes[0].Mem.Agent != oneGiB {
		t.Fatalf("run %+v node %+v", run.Mem, run.Nodes[0].Mem)
	}
}

func TestApplySampleNodeStack(t *testing.T) {
	r := newFixture(t).r
	memRun(r, Run{ID: "r1", Nodes: []NodeRun{{ID: "n", Status: Running, Container: "nodectr1", Stack: &StackRun{Project: "proj-n"}}}})
	r.applySample([]container.Stat{{ID: "x", Name: "proj-n-db-1", Mem: oneGiB}, {ID: "y", Name: "proj-n-web-1", Mem: 2 * oneGiB}})
	if m := memOf(r).Nodes[0].Mem; m == nil || m.Stack != 3*oneGiB {
		t.Fatalf("mem = %+v", m)
	}
}

func TestSamplerIdleWhenNothingActive(t *testing.T) {
	f := newFixture(t)
	old := memEvery
	memEvery = 5 * time.Millisecond
	t.Cleanup(func() { memEvery = old })
	ctx, cancel := context.WithCancel(context.Background())
	f.r.spawn(func() { f.r.sampleMem(ctx) })
	time.Sleep(50 * time.Millisecond)
	cancel()
	f.r.Wait()
	if n := f.rt.StatsCalls(); n != 0 {
		t.Fatalf("Stats called %d times", n)
	}
}

func TestNodeMemSurvivesUpdate(t *testing.T) {
	r := newFixture(t).r
	run := Run{ID: "r1", Job: Job{PR: tracker.Tracked{PRRef: refA}}, Nodes: []NodeRun{{ID: "n", Status: Running, Container: "nodectr1"}}}
	memRun(r, run)
	r.mu.Lock()
	r.st.Runs[run.Job.PR.Key()] = r.st.Runs["k"]
	delete(r.st.Runs, "k")
	r.claimLocked(run.Job.PR.Key(), func(error) {}, 0)
	r.mu.Unlock()
	private := run
	private.Nodes = slices.Clone(run.Nodes)
	pr := &pipelineRun{r: r, base: run, run: private}
	r.applySample([]container.Stat{{ID: "nodectr", Mem: oneGiB}})
	pr.update("n", func(x *NodeRun) { x.Status = Succeeded })
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := r.st.Runs[run.Job.PR.Key()][0].Nodes[0].Mem; m == nil || m.Agent != oneGiB {
		t.Fatalf("mem = %+v", m)
	}
}
