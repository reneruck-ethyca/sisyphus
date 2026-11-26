package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/container"
	"github.com/reneruck/sisyphus/internal/tracker"
)

// Shell prepares the container a review of tr would run in (image, mounts, env
// files, stack and its network, prompt and discussion) with an interactive bash
// in place of the review, for `sisyphus -shell`. The review's scripts are at
// /sisyphus/setup.sh and /sisyphus/review.sh; nothing is posted. Make r on a
// scratch dir: it records the stack, which must not touch the app's reviews.json.
// stop stops the stack again (keeping its volumes, as after a review).
func (r *Reviewer) Shell(ctx context.Context, tr tracker.Tracked) (spec container.Spec, stop func(), err error) {
	run, spec, stop, err := r.prepare(ctx, r.newJob(tr, ReasonNew), "shell-"+time.Now().UTC().Format("20060102-150405"), "")
	if err != nil {
		return spec, stop, err
	}
	review := spec.Command[2]
	agent := agentScript(r.cfg, agentFor(r.cfg, run.Job), false)
	for name, script := range map[string]string{"setup.sh": strings.TrimSuffix(review, agent), "review.sh": review} {
		path := filepath.Join(run.Dir, name)
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			return spec, stop, err
		}
		spec.Mounts = append(spec.Mounts, container.Mount{Source: path, Target: "/sisyphus/" + name, ReadOnly: true})
	}
	spec.Command = []string{"bash", "-c", fmt.Sprintf(`echo %s
echo '  bash /sisyphus/setup.sh    the repo setup, as a review runs it'
echo '  bash /sisyphus/review.sh   setup, then Claude on /sisyphus/prompt.md (nothing is posted)'
exec bash`, shellQuote(fmt.Sprintf("sisyphus shell: %s at %.12s, in %s", tr.Key(), tr.HeadSHA, spec.Image)))}
	// Not "sisyphus": the app removes those containers when it has no run for them.
	spec.Labels = map[string]string{"sisyphus.shell": tr.Key()}
	return spec, stop, nil
}

// prepare starts job's stack and builds the spec of a run with id runID, as a
// review would, without recording anything in the app's state. beforeAgent is
// shell run right before the agent.
func (r *Reviewer) prepare(ctx context.Context, job Job, runID, beforeAgent string) (run Run, spec container.Spec, stop func(), err error) {
	stop = func() {}
	tr := job.PR
	repo, ok := r.cfg.Repos[tr.Repo]
	if !ok {
		return run, spec, stop, fmt.Errorf("no review.repos entry for %s", tr.Repo)
	}
	if why := r.envFilesMissing(tr.Repo, repo); why != "" {
		return run, spec, stop, errors.New(why)
	}
	// Its stack would be re-upped and stopped under it.
	cs, err := r.rt.List(ctx, map[string]string{"sisyphus.pr": tr.Key()})
	if err != nil {
		return run, spec, stop, err
	}
	for _, c := range cs {
		if c.Running {
			return run, spec, stop, fmt.Errorf("a review of %s is running (container %.12s); try again when it's done", tr.Key(), c.ID)
		}
	}
	run = Run{ID: runID, Job: job, Dir: filepath.Join(r.dir, "runs", prPath(tr.Key()), runID)}
	if st := repo.Stack; st != nil && skipsStack(st, tr.Files) {
		slog.Info("stack skipped: frontend-only change", "pr", tr.Key())
	} else if st != nil {
		sr, err := r.startStack(ctx, run, st, stackID(tr))
		stop = func() { r.stopStack(sr.Project) }
		if err != nil {
			return run, spec, stop, err
		}
		run.Stack = sr
	}
	stopStack := stop
	stop = func() { stopStack(); dropRelated(run) }
	spec, err = r.spec(ctx, run, beforeAgent)
	return run, spec, stop, err
}

// Eval is a review run for `sisyphus -eval`: job.PR's worktree must be at its
// HeadSHA, and job.Base set. Claude gets no GitHub token (setup still does), so
// it can't read what happened on the PR after the review being replayed.
// Nothing is posted; the output stays in the returned run's Dir.
func (r *Reviewer) Eval(ctx context.Context, job Job, runID string) (run Run, spec container.Spec, stop func(), err error) {
	start := time.Now()
	run, spec, stop, err = r.prepare(ctx, job, runID, "unset GH_TOKEN GITHUB_TOKEN\n")
	run.Started = start
	if err != nil {
		return run, spec, stop, err
	}
	spec.Labels = map[string]string{"sisyphus.eval": job.PR.Key()} // not "sisyphus", as with Shell
	return run, spec, stop, nil
}

// EvalPipeline runs pipeline p for `sisyphus -eval`, as Eval does a single run:
// job.PR's worktree at its HeadSHA, job.Base and job.Pipeline set, agents without
// a GitHub token, nothing posted. Node stacks run under ids of their own. The run
// is recorded in r's store (see EvalDone).
func (r *Reviewer) EvalPipeline(ctx context.Context, job Job, runID string, p config.Pipeline) (Run, error) {
	run := Run{ID: runID, Job: job, Dir: filepath.Join(r.dir, "runs", prPath(job.PR.Key()), runID), Started: time.Now(), Status: Running}
	if why := r.envFilesMissing(job.PR.Repo, r.cfg.Repos[job.PR.Repo]); why != "" {
		return run, errors.New(why)
	}
	run, err := r.runPipeline(ctx, run, p, pipelineOpts{Eval: true})
	dropRelated(run)
	r.EvalDone(run, err)
	return run, err
}

// EvalSynth re-runs only p's review node of stored, a pipeline run of the eval,
// into dir, for `sisyphus -eval-resynth`. It reads the stored outputs of the
// nodes it needs, but not drop's: those, like the ones that failed, it is told
// are missing (min_needs doesn't apply; one input will do). The other stored
// nodes stay in the run's Nodes, so its cost is a pipeline's without drop.
// stored.Job.PR.Worktree must be in the PR's clone, which has its head.
func (r *Reviewer) EvalSynth(ctx context.Context, stored Run, p config.Pipeline, dir string, drop []string) (Run, error) {
	i := slices.IndexFunc(p.Nodes, func(n config.PipelineNode) bool { return n.Output == "review" })
	has := func(id string) bool {
		return slices.ContainsFunc(stored.Nodes, func(n NodeRun) bool { return n.ID == id })
	}
	if i < 0 || !has(p.Nodes[i].ID) {
		return stored, fmt.Errorf("%s: no review node of pipeline %q", stored.Dir, stored.Pipeline)
	}
	synth := p.Nodes[i]
	for _, id := range drop {
		if id == synth.ID || !has(id) {
			return stored, fmt.Errorf("%s: can't drop %q: not one of the run's reviewer nodes", stored.Dir, id)
		}
	}
	var ok, failed []string
	for _, id := range synth.Needs {
		if slices.ContainsFunc(stored.Nodes, func(n NodeRun) bool { return n.ID == id && n.Status == Succeeded }) && !slices.Contains(drop, id) {
			ok = append(ok, id)
		} else {
			failed = append(failed, id)
		}
	}
	if len(ok) == 0 {
		return stored, fmt.Errorf("%s: no input left for %s", stored.Dir, synth.ID)
	}
	run := stored
	run.ID, run.Dir, run.Started, run.Finished, run.Status, run.Error = stored.ID+"-"+filepath.Base(dir), dir, time.Now(), time.Time{}, Running, ""
	run.Claude, run.Usage, run.Stack, run.Nodes = nil, nil, nil, nil
	for _, n := range stored.Nodes {
		if n.ID != synth.ID && !slices.Contains(drop, n.ID) {
			run.Nodes = append(run.Nodes, n)
		}
	}
	run.Nodes = append(run.Nodes, NodeRun{ID: synth.ID, Status: NodePending, Agent: r.nodeAgent(synth)})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return run, err
	}
	if err := os.WriteFile(filepath.Join(dir, "log"), nil, 0o644); err != nil {
		return run, err
	}
	pr := &pipelineRun{r: r, o: pipelineOpts{Eval: true}, base: run, run: run, inputs: stored.Dir}
	if _, err := os.Stat(filepath.Join(stored.Dir, "context")); err == nil {
		if err := os.CopyFS(filepath.Join(dir, "context"), os.DirFS(filepath.Join(stored.Dir, "context"))); err != nil {
			return run, err
		}
		pr.withContext = true
	}
	var err error
	if pr.repoDir, err = repoDir(ctx, run.Job.PR.Worktree); err != nil {
		return run, err
	}
	// ponytail: without GitHub this is related.base, not the original run's pick; copy its related/ if a case depends on it
	if pr.related, err = r.checkoutRelated(ctx, run, r.cfg.Repos[run.Job.PR.Repo].Related); err != nil {
		return run, err
	}
	defer dropRelated(run)
	run, _, err = pr.collect(synth.ID, pr.node(ctx, synth, 0, ok, failed))
	r.EvalDone(run, err)
	return run, err
}

// EvalDone records a finished eval run in r's store, so WaitBudget counts what
// it used of the 5-hour window. A single run's use is read from its log.
func (r *Reviewer) EvalDone(run Run, err error) {
	run.Status, run.Finished = Succeeded, time.Now()
	if err != nil {
		run.Status, run.Error = Failed, err.Error()
	}
	if len(run.Nodes) == 0 {
		if b, err := os.ReadFile(filepath.Join(run.Dir, "log")); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if _, _, w := parseLine(0, line); w != nil && w.plausible(time.Now()) {
					run.Usage = observe(run.Usage, *w)
				}
			}
		}
	}
	r.mu.Lock()
	r.appendRunLocked(run.Job.PR.Key(), run)
	r.saveLocked()
	r.mu.Unlock()
}

// WaitBudget blocks while the 5-hour budget holds reviews back, as dispatch does.
func (r *Reviewer) WaitBudget(ctx context.Context) error {
	for !r.checkBudget() {
		select {
		case <-time.After(r.budgetWait()):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	return nil
}
