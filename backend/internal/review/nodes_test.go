package review

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/container"
	"github.com/reneruck/sisyphus/internal/github"
	"github.com/reneruck/sisyphus/internal/gittest"
	"github.com/reneruck/sisyphus/internal/tracker"
	"github.com/reneruck/sisyphus/internal/worktree"
)

var reviewers = []string{"claude-normal", "claude-adv", "codex-normal", "codex-adv"}

const (
	okFindings = `{"summary":"s","findings":[]}`
	panelPost  = `{"event":"COMMENT","body":"the panel's review"}`
)

func panelConfig(t *testing.T) func(*config.Review) {
	key := filepath.Join(t.TempDir(), "openai.env")
	return func(c *config.Review) {
		c.Pipeline = "panel"
		codex := &config.Agent{Vendor: "codex", Model: "gpt-5"}
		c.Pipelines = map[string]config.Pipeline{"panel": {Nodes: []config.PipelineNode{
			{ID: "claude-normal", Prompt: "normal", Output: "findings"},
			{ID: "claude-adv", Prompt: "adversarial", Output: "findings", Stack: true},
			{ID: "codex-normal", Agent: codex, Prompt: "normal", Output: "findings", EnvFile: key},
			{ID: "codex-adv", Agent: codex, Prompt: "adversarial", Output: "findings", Stack: true, EnvFile: key},
			{ID: "synth", Prompt: "synthesize", Output: "review", Needs: reviewers, MinNeeds: 1},
		}}}
	}
}

func panelFixture(t *testing.T, mutate ...func(*config.Review)) *fixture {
	f := newFixture(t, append([]func(*config.Review){panelConfig(t)}, mutate...)...)
	f.rt.SetMemTotal(config.GiB(5)) // 4 agents + 2 stacks
	return f
}

func TestPanelNeed(t *testing.T) {
	f := panelFixture(t, withStack("", config.StackFromWorktree))
	for reason, want := range map[string]int64{ReasonNew: 4*config.GiB(1) + 2*config.GiB(0.5), ReasonCommits: config.GiB(1.5)} {
		if got := f.r.need(f.r.newJob(f.tr, reason)); got != want {
			t.Errorf("%s: need = %d, want %d", reason, got, want)
		}
	}
	if got := f.r.need(Job{PR: f.tr, Reason: ReasonTask}); got != config.GiB(1) {
		t.Errorf("task: need = %d", got)
	}
}

// nodeTrees lists the clone's node worktrees, and fails on any branch they left.
func (f *fixture) nodeTrees(t *testing.T) []string {
	if b := gittest.Git(t, f.tr.Worktree, "for-each-ref", "refs/heads/sisyphus-node/"); b != "" {
		t.Errorf("node branches: %s", b)
	}
	var trees []string
	for _, l := range strings.Split(gittest.Git(t, f.tr.Worktree, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok && strings.Contains(p, "/nodes/") {
			trees = append(trees, p)
		}
	}
	return trees
}

// nodeContainer waits for node id's container and returns it with its spec.
func (f *fixture) nodeContainer(t *testing.T, id string) (string, container.Spec) {
	t.Helper()
	var cid string
	waitFor(t, id+" to start", func() bool {
		cs, _ := f.rt.List(context.Background(), map[string]string{"sisyphus.node": id})
		if len(cs) == 1 {
			cid = cs[0].ID
		}
		return cid != ""
	})
	for _, s := range f.rt.Started() {
		if s.Labels["sisyphus.node"] == id {
			return cid, s
		}
	}
	t.Fatalf("no spec for %s", id)
	return "", container.Spec{}
}

func mountSource(s container.Spec, target string) string {
	for _, m := range s.Mounts {
		if m.Target == target {
			return m.Source
		}
	}
	return ""
}

// finishNode makes node id write body to /out/<file> and succeed.
func (f *fixture) finishNode(t *testing.T, id, file, body string) {
	t.Helper()
	cid, s := f.nodeContainer(t, id)
	if err := os.WriteFile(filepath.Join(mountSource(s, "/out"), file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	f.succeed(cid, "")
}

func nodeStatus(run Run) map[string]string {
	m := map[string]string{}
	for _, n := range run.Nodes {
		m[n.ID] = n.Status
	}
	return m
}

func TestPanelFirstReviewOnly(t *testing.T) {
	f := panelFixture(t)
	for reason, want := range map[string]string{ReasonNew: "panel", ReasonCommits: "single", ReasonReplies: "single", ReasonManual: "panel"} {
		if got := f.r.newJob(f.tr, reason).Pipeline; got != want {
			t.Errorf("%s: pipeline %q, want %q", reason, got, want)
		}
	}
	design := f.tr
	design.DesignReview = true
	if got := f.r.newJob(design, ReasonManual).Pipeline; got != "single" {
		t.Errorf("design review: pipeline %q", got)
	}
	f.r.st.Runs[refA.Key()] = []Run{{ID: "r0", Status: Succeeded}}
	if got := f.r.newJob(f.tr, ReasonManual).Pipeline; got != "single" {
		t.Errorf("manual after a review: pipeline %q", got)
	}
}

func TestPushBeforeFirstSuccessStaysFirst(t *testing.T) {
	f := panelFixture(t) // not started: jobs stay queued
	f.r.Updated(f.tr, true, 0)
	if q := f.r.st.Queue; len(q) != 1 || q[0].Reason != ReasonNew || q[0].Pipeline != "panel" {
		t.Fatalf("queue = %+v", q)
	}
	f.r.st.Queue = nil
	f.r.st.Runs[refA.Key()] = []Run{{ID: "r0", Status: Succeeded}}
	f.r.Updated(f.tr, true, 0)
	if q := f.r.st.Queue; len(q) != 1 || q[0].Reason != ReasonCommits || q[0].Pipeline != "single" {
		t.Fatalf("after a review: queue = %+v", q)
	}
}

func TestPanelRunPosts(t *testing.T) {
	gh := &fakeGH{}
	f := panelFixture(t, func(c *config.Review) { c.Post = true })
	f.r.GitHub = gh
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "reviewers start", f.started(4))
	for _, id := range reviewers {
		f.finishNode(t, id, "findings.json", okFindings)
	}
	_, synth := f.nodeContainer(t, "synth")
	for _, id := range reviewers {
		if src := mountSource(synth, "/sisyphus/inputs/"+id); !strings.HasSuffix(src, filepath.Join("nodes", id, "out")) {
			t.Errorf("synth input %s = %q", id, src)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(mountSource(synth, "/sisyphus/inputs/_meta"), "missing.json")); string(b) != "[]" {
		t.Errorf("missing.json = %q", b)
	}
	f.finishNode(t, "synth", "review.json", panelPost)
	waitFor(t, "run to finish", f.lastStatus(Succeeded))

	run := f.runs()[0]
	if b, _ := os.ReadFile(filepath.Join(run.Dir, "out", "review.json")); string(b) != panelPost {
		t.Errorf("run review.json = %q", b)
	}
	if reviews, _ := gh.posted(); len(reviews) != 1 || !strings.Contains(reviews[0], "the panel's review") {
		t.Errorf("posted %q", reviews)
	}
	if run.Pipeline != "panel" || len(run.Nodes) != 5 {
		t.Fatalf("run = %+v", run)
	}
	for _, n := range run.Nodes {
		if n.Status != Succeeded || n.Container == "" || n.Started.IsZero() || n.Finished.IsZero() || n.Result == nil {
			t.Errorf("node %+v", n)
		}
	}
	if run.Claude == nil || run.Claude.CostUSD != 1.25 {
		t.Errorf("run.Claude = %+v", run.Claude)
	}
	if len(f.containers()) != 0 {
		t.Errorf("containers left: %+v", f.containers())
	}
	if b := f.nodeTrees(t); len(b) != 0 {
		t.Errorf("node worktrees left: %q", b)
	}
	if u, ok := f.locks.TryLock(refA.Key()); !ok {
		t.Error("lock not released")
	} else {
		u()
	}
	if evs, _, err := f.r.Events(refA.Key(), run.ID, "synth"); err != nil || len(evs) == 0 || evs[len(evs)-1].Kind != "result" {
		t.Errorf("synth events = %+v, %v", evs, err)
	}
	if _, _, err := f.r.Events(refA.Key(), run.ID, "../x"); !errors.Is(err, ErrNoRun) {
		t.Errorf("unknown node: %v", err)
	}
}

func TestPanelReviewerFails(t *testing.T) {
	f := panelFixture(t)
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "reviewers start", f.started(4))
	f.finishNode(t, "codex-adv", "findings.json", "{")
	for _, id := range reviewers[:3] {
		f.finishNode(t, id, "findings.json", okFindings)
	}
	_, synth := f.nodeContainer(t, "synth")
	var missing []string
	b, _ := os.ReadFile(filepath.Join(mountSource(synth, "/sisyphus/inputs/_meta"), "missing.json"))
	if json.Unmarshal(b, &missing) != nil || !slices.Equal(missing, []string{"codex-adv"}) {
		t.Errorf("missing.json = %q", b)
	}
	if src := mountSource(synth, "/sisyphus/inputs/codex-adv"); src != "" {
		t.Errorf("failed reviewer mounted: %s", src)
	}
	if p, _ := os.ReadFile(filepath.Join(filepath.Dir(mountSource(synth, "/out")), "prompt.md")); !strings.Contains(string(p), "codex-adv") {
		t.Errorf("synth prompt doesn't name the missing reviewer:\n%s", p)
	}
	f.finishNode(t, "synth", "review.json", panelPost)
	waitFor(t, "run to finish", f.lastStatus(Succeeded))
	if st := nodeStatus(f.runs()[0]); st["codex-adv"] != Failed || st["synth"] != Succeeded {
		t.Errorf("nodes = %v", st)
	}
}

func TestPanelAllFail(t *testing.T) {
	gh := &fakeGH{}
	f := panelFixture(t, func(c *config.Review) { c.Post = true })
	f.r.GitHub = gh
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "reviewers start", f.started(4))
	for _, id := range reviewers {
		f.finishNode(t, id, "findings.json", "null")
	}
	waitFor(t, "run to fail", f.lastStatus(Failed))
	if n := len(f.rt.Started()); n != 4 {
		t.Errorf("%d containers started, want 4 (no synth)", n)
	}
	if reviews, _ := gh.posted(); len(reviews) != 0 {
		t.Errorf("posted %q", reviews)
	}
	if st := nodeStatus(f.runs()[0]); st["synth"] != NodeSkipped {
		t.Errorf("nodes = %v", st)
	}
}

func TestPanelSuperseded(t *testing.T) {
	gh := &fakeGH{}
	f := panelFixture(t, func(c *config.Review) {
		c.Post = true
		withStack("", config.StackFromWorktree)(c)
	})
	sh := &fakeShell{}
	f.r.sh = sh.run
	f.r.GitHub = gh
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "reviewers start", f.started(4))
	f.r.cancel(refA.Key(), errSuperseded)
	waitFor(t, "run cancelled", f.lastStatus(Cancelled))
	if len(f.containers()) != 0 {
		t.Errorf("containers left: %+v", f.containers())
	}
	if downs := sh.composed("down"); !slices.Equal(slices.Sorted(slices.Values(downs)), []string{"proj-pr-1-claude-adv", "proj-pr-1-codex-adv"}) {
		t.Errorf("stacks removed = %q", downs)
	}
	if b := f.nodeTrees(t); len(b) != 0 {
		t.Errorf("node worktrees left: %q", b)
	}
	if reviews, _ := gh.posted(); len(reviews) != 0 {
		t.Errorf("posted %q", reviews)
	}
	run := f.runs()[0]
	if !strings.Contains(run.Error, errSuperseded.Error()) {
		t.Errorf("error = %q", run.Error)
	}
	for id, st := range nodeStatus(run) {
		if st != Cancelled && !(id == "synth" && st == NodeSkipped) {
			t.Errorf("node %s: %s", id, st)
		}
	}
}

func TestPanelMemory(t *testing.T) {
	f := panelFixture(t)
	f.r.mu.Lock()
	f.r.claimLocked(taskPrefix+"x", func(error) {}, config.GiB(2))
	f.r.mu.Unlock()
	f.start(t)
	f.r.Tracked(f.tr)
	time.Sleep(50 * time.Millisecond)
	if n := len(f.rt.Started()); n != 0 || f.r.Status()[refA.Key()].State != StateQueued {
		t.Fatalf("started %d with 3 of 5 GiB free", n)
	}
	f.r.mu.Lock()
	f.r.releaseLocked(taskPrefix + "x")
	f.r.mu.Unlock()
	f.r.poke()
	waitFor(t, "reviewers start", f.started(4))
	if res, _ := f.r.Memory(); res != config.GiB(4) {
		t.Errorf("reserved = %d", res)
	}
}

func TestPanelRestartLost(t *testing.T) {
	f, sh := stackFixture(t, func(c *config.Review) {
		panelConfig(t)(c)
		withStack("", config.StackFromWorktree)(c)
	})
	key := refA.Key()
	f.r.st.Runs[key] = []Run{{ID: "r1", Job: Job{PR: f.tr, Reason: ReasonNew, Pipeline: "panel"}, Pipeline: "panel", Status: Running,
		Started: time.Now(), Dir: filepath.Join(f.dir, "runs", "r1")}}
	f.r.st.Stacks[key+"/claude-adv"] = &StackRun{Project: "proj-pr-1-claude-adv"}
	node := f.rt.Seed(map[string]string{"sisyphus": "1", "sisyphus.run": "r1", "sisyphus.pr": key, "sisyphus.node": "claude-adv"}, true, 0, "")
	if err := worktree.AddDetached(context.Background(), f.tr.Worktree, nodeTree(f.r.st.Runs[key][0], "claude-adv"), f.tr.HeadSHA); err != nil {
		t.Fatal(err)
	}
	// Kept: the PR's own stack, and node stacks of a run that is re-attached.
	f.r.st.Stacks[key] = &StackRun{Project: "proj-pr-1"}
	other := "ethyca/a#2"
	f.r.st.Runs[other] = []Run{{ID: "r2", Job: Job{PR: tracker.Tracked{PRRef: github.PRRef{Repo: "ethyca/a", Number: 2}}, Pipeline: "single"},
		Pipeline: "single", Status: Running, Started: time.Now(), Dir: filepath.Join(f.dir, "runs", "r2")}}
	f.r.st.Stacks[other+"/claude-adv"] = &StackRun{Project: "proj-pr-2-claude-adv"}
	live := f.rt.Seed(map[string]string{"sisyphus": "1", "sisyphus.run": "r2", "sisyphus.pr": other}, true, 0, "")
	f.r.Reattach(context.Background())
	waitFor(t, "lost and requeued", func() bool {
		st := f.r.Status()[key]
		return st.State == StateQueued && st.Runs[0].Status == Lost && st.Queued.Pipeline == "panel"
	})
	waitFor(t, "node container removed", func() bool {
		return !slices.ContainsFunc(f.containers(), func(c container.Info) bool { return c.ID == node })
	})
	waitFor(t, "node stack removed", func() bool { return slices.Contains(sh.composed("down"), "proj-pr-1-claude-adv") })
	waitFor(t, "node worktree removed", func() bool { return len(f.nodeTrees(t)) == 0 })
	if downs := sh.composed("down"); slices.Contains(downs, "proj-pr-1") || slices.Contains(downs, "proj-pr-2-claude-adv") {
		t.Errorf("removed stacks it should keep: %q", downs)
	}
	f.succeed(live, "")
	waitFor(t, "re-attached run to finish", func() bool { return f.r.Status()[other].Runs[0].Status != Running })
	if u, ok := f.locks.TryLock(key); !ok {
		t.Error("lost pipeline run holds the worktree lock")
	} else {
		u()
	}
}

func TestPanelStacks(t *testing.T) {
	f, sh := stackFixture(t, func(c *config.Review) {
		panelConfig(t)(c)
		withStack("", config.StackFromWorktree)(c)
	})
	f.rt.SetMemTotal(config.GiB(5))
	sh.fn = func(c shellCall, out io.Writer) error {
		if c.Script == "up" && len(c.Env) == 1 { // the stack's own pick clashes
			io.WriteString(out, "port is already allocated\n")
			return errors.New("exit status 1")
		}
		return nil
	}
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "reviewers start", f.started(4))
	offsets := map[string]string{}
	for _, u := range sh.ups() {
		if len(u.Env) == 2 {
			offsets[strings.TrimPrefix(u.Env[0], "WORKTREE_ID=")] = u.Env[1]
		}
	}
	if len(offsets) != 2 || offsets["pr-1-claude-adv"] == "" || offsets["pr-1-claude-adv"] == offsets["pr-1-codex-adv"] {
		t.Fatalf("stack ups = %+v", sh.ups())
	}
	for _, n := range f.runs()[0].Nodes { // recorded while running, for the sampler
		if strings.HasSuffix(n.ID, "-adv") && (n.Stack == nil || n.Stack.Project == "") {
			t.Errorf("node %s has no stack in the record while running", n.ID)
		}
	}
	for _, id := range reviewers {
		_, s := f.nodeContainer(t, id)
		want := ""
		if strings.HasSuffix(id, "-adv") {
			want = "proj-pr-1-" + id + "_default"
		}
		if s.Network != want {
			t.Errorf("%s network = %q, want %q", id, s.Network, want)
		}
	}
	for _, id := range reviewers {
		f.finishNode(t, id, "findings.json", okFindings)
	}
	_, synth := f.nodeContainer(t, "synth")
	if synth.Network != "" {
		t.Errorf("synth network = %q", synth.Network)
	}
	f.finishNode(t, "synth", "review.json", panelPost)
	waitFor(t, "run to finish", f.lastStatus(Succeeded))
	if downs := sh.composed("down"); len(downs) != 2 {
		t.Errorf("node stacks removed = %q", downs)
	}
}

// Reviewers in one stage get their own cache volumes; the synthesizer is alone in its stage.
func TestPanelCacheSlots(t *testing.T) {
	f := panelFixture(t, func(c *config.Review) {
		c.Repos["ethyca/a"] = config.RepoReview{Image: "img:1", Cache: []string{".venv"}}
	})
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "reviewers start", f.started(4))
	vols := map[string]bool{}
	for _, id := range reviewers {
		_, s := f.nodeContainer(t, id)
		for _, m := range s.Mounts {
			if strings.HasSuffix(m.Target, "/.venv") {
				vols[m.Source] = true
			}
		}
	}
	if len(vols) != 4 || !vols[volumeName("ethyca/a", ".venv", "-n3")] {
		t.Errorf("reviewer volumes = %v", vols)
	}
	for _, id := range reviewers {
		f.finishNode(t, id, "findings.json", okFindings)
	}
	_, synth := f.nodeContainer(t, "synth")
	for _, m := range synth.Mounts {
		if strings.HasSuffix(m.Target, "/.venv") && m.Source != volumeName("ethyca/a", ".venv", "-n0") {
			t.Errorf("synth volume = %q", m.Source)
		}
	}
}

// The eval runs a pipeline without the app: no records, no GitHub token, and
// containers the app's orphan sweep leaves alone.
func TestPanelEval(t *testing.T) {
	f := panelFixture(t, withStack("", config.StackFromWorktree))
	sh := &fakeShell{}
	f.r.sh = sh.run
	run := Run{ID: "eval-1", Job: Job{PR: f.tr, Reason: ReasonNew, Base: "abc", Pipeline: "panel"}, Dir: filepath.Join(t.TempDir(), "eval-1")}
	type result struct {
		run Run
		err error
	}
	done := make(chan result)
	go func() {
		res, err := f.r.runPipeline(context.Background(), run, f.r.cfg.Pipelines["panel"], pipelineOpts{Eval: true})
		done <- result{res, err}
	}()
	waitFor(t, "reviewers start", func() bool {
		cs, _ := f.rt.List(context.Background(), map[string]string{"sisyphus.eval": refA.Key()})
		return len(cs) == 4
	})
	for _, id := range reviewers {
		f.finishNode(t, id, "findings.json", okFindings)
	}
	f.finishNode(t, "synth", "review.json", panelPost)
	got := <-done
	if got.err != nil || len(got.run.Nodes) != 5 || got.run.Claude == nil {
		t.Fatalf("run = %+v, err %v", got.run, got.err)
	}
	for _, s := range f.rt.Started() {
		if s.Labels["sisyphus"] != "" || !strings.Contains(s.Command[2], "unset GH_TOKEN GITHUB_TOKEN\n") {
			t.Errorf("%s: labels %v, script:\n%s", s.Labels["sisyphus.node"], s.Labels, s.Command[2])
		}
	}
	if b, _ := os.ReadFile(filepath.Join(run.Dir, "out", "review.json")); string(b) != panelPost {
		t.Errorf("review.json = %q", b)
	}
	if p, _ := os.ReadFile(filepath.Join(run.Dir, "nodes", "claude-normal", "prompt.md")); !strings.Contains(string(p), "git diff abc...HEAD") {
		t.Errorf("prompt doesn't diff against the eval base:\n%s", p)
	}
	if len(f.runs()) != 0 {
		t.Errorf("eval recorded runs: %+v", f.runs())
	}
	// Not the app's node stacks: a live review of the PR may be using those.
	if downs := sh.composed("down"); !slices.Equal(slices.Sorted(slices.Values(downs)), []string{"proj-ev-1-claude-adv", "proj-ev-1-codex-adv"}) {
		t.Errorf("stacks = %q", downs)
	}
}

// A resynth re-runs only the review node, on the stored reviewers' outputs
// less the dropped ones, which it is told are missing.
func TestEvalSynth(t *testing.T) {
	f := panelFixture(t)
	stored := Run{ID: "eval-1", Job: Job{PR: f.tr, Reason: ReasonNew, Base: "abc", Pipeline: "panel"}, Dir: t.TempDir(), Pipeline: "panel"}
	for _, id := range append(slices.Clone(reviewers), "synth") {
		status := Succeeded
		if id == "codex-normal" {
			status = Failed
		}
		stored.Nodes = append(stored.Nodes, NodeRun{ID: id, Status: status, CostUSD: 1})
		os.MkdirAll(filepath.Join(stored.Dir, "nodes", id, "out"), 0o755)
	}
	os.MkdirAll(filepath.Join(stored.Dir, "context"), 0o755)
	os.WriteFile(filepath.Join(stored.Dir, "context", "pr.json"), []byte("{}"), 0o644)
	dir := filepath.Join(stored.Dir, "resynth-codex-adv")
	type result struct {
		run Run
		err error
	}
	done := make(chan result)
	go func() {
		run, err := f.r.EvalSynth(context.Background(), stored, f.r.cfg.Pipelines["panel"], dir, []string{"codex-adv"})
		done <- result{run, err}
	}()
	_, s := f.nodeContainer(t, "synth")
	for _, id := range []string{"claude-normal", "claude-adv"} {
		if got := mountSource(s, "/sisyphus/inputs/"+id); got != filepath.Join(stored.Dir, "nodes", id, "out") {
			t.Errorf("input %s = %q", id, got)
		}
	}
	for _, id := range []string{"codex-normal", "codex-adv"} {
		if got := mountSource(s, "/sisyphus/inputs/"+id); got != "" {
			t.Errorf("input %s mounted from %q", id, got)
		}
	}
	missing, _ := os.ReadFile(filepath.Join(mountSource(s, "/sisyphus/inputs/_meta"), "missing.json"))
	if string(missing) != `["codex-normal","codex-adv"]` {
		t.Errorf("missing.json = %s", missing)
	}
	if mountSource(s, "/sisyphus/context") == "" || s.Labels["sisyphus.eval"] != refA.Key() {
		t.Errorf("mounts %+v, labels %v", s.Mounts, s.Labels)
	}
	f.finishNode(t, "synth", "review.json", panelPost)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out", "review.json")); string(b) != panelPost {
		t.Errorf("review.json = %q", b)
	}
	if len(f.rt.Started()) != 1 || len(got.run.Nodes) != 4 || got.run.Claude == nil || got.run.Claude.CostUSD != 3.25 {
		t.Errorf("run = %+v (claude %+v)", got.run, got.run.Claude) // the kept reviewers' cost (a failed one's too) plus the new synth's
	}
	if _, err := f.r.EvalSynth(context.Background(), stored, f.r.cfg.Pipelines["panel"], dir, []string{"synth"}); err == nil {
		t.Error("dropping the review node")
	}
	if _, err := f.r.EvalSynth(context.Background(), stored, f.r.cfg.Pipelines["panel"], dir, []string{"nope"}); err == nil {
		t.Error("dropping an unknown node")
	}
}

// A pipeline that fails before its nodes start leaves none pending.
func TestPanelSetupFailure(t *testing.T) {
	f := panelFixture(t)
	tr := f.tr
	tr.Worktree = t.TempDir() // not a git worktree
	run := Run{ID: "r1", Job: Job{PR: tr, Reason: ReasonNew, Pipeline: "panel"}, Dir: filepath.Join(t.TempDir(), "r1")}
	got, err := f.r.runPipeline(context.Background(), run, f.r.cfg.Pipelines["panel"], pipelineOpts{Eval: true})
	if err == nil || !errors.As(err, new(retryable)) {
		t.Fatalf("err = %v", err)
	}
	for id, st := range nodeStatus(got) {
		if st != NodeSkipped {
			t.Errorf("node %s: %s", id, st)
		}
	}
}

// A one-node pipeline runs the single path, so its jobs and runs say "single".
func TestOneNodePipelineIsSingle(t *testing.T) {
	f := newFixture(t, func(c *config.Review) {
		c.Pipeline = "p"
		c.Pipelines = map[string]config.Pipeline{"p": {Nodes: []config.PipelineNode{{ID: "r", Prompt: "review", Output: "review"}}}}
	})
	if got := f.r.newJob(f.tr, ReasonNew).Pipeline; got != "single" {
		t.Errorf("pipeline = %q", got)
	}
}
