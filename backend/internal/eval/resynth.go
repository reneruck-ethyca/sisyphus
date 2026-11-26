package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/container"
	"github.com/reneruck/sisyphus/internal/review"
	"github.com/reneruck/sisyphus/internal/tracker"
)

// ErrResynthArgs marks a Resynth that ran nothing: its arguments don't fit the runs.
var ErrResynthArgs = errors.New("resynth")

// Resynth re-runs the review node of every pipeline run under out on that
// run's stored reviewer outputs without drop's, into <run>/resynth-<drop>/:
// what the dropped reviewers add, without re-running any reviewer. A variant
// already there is kept. Judge scores them.
func Resynth(ctx context.Context, rt container.Runtime, cfg config.Config, out string, drop []string) error {
	drop = slices.Compact(slices.Sorted(slices.Values(drop)))
	if len(drop) == 0 || drop[0] == "" {
		return fmt.Errorf("%w: -eval-resynth needs -drop", ErrResynthArgs)
	}
	name := "resynth-" + strings.Join(drop, "-") // not ",": docker refuses it in a mount path
	dirs, err := runDirs(out)
	if err != nil {
		return err
	}
	type stored struct {
		dir string
		run review.Run
		p   config.Pipeline
	}
	var runs []stored
	for _, d := range dirs {
		var run review.Run
		b, err := os.ReadFile(filepath.Join(d, "run.json"))
		if strings.HasPrefix(filepath.Base(d), "resynth-") || err != nil || json.Unmarshal(b, &run) != nil || len(run.Nodes) < 2 {
			continue
		}
		p, ok := cfg.Review.Pipelines[run.Pipeline]
		if !ok {
			return fmt.Errorf("%w: %s: pipeline %q isn't in review.pipelines", ErrResynthArgs, d, run.Pipeline)
		}
		for _, id := range drop {
			i := slices.IndexFunc(p.Nodes, func(n config.PipelineNode) bool { return n.ID == id })
			if i < 0 || p.Nodes[i].Output == "review" || !slices.ContainsFunc(run.Nodes, func(n review.NodeRun) bool { return n.ID == id }) {
				return fmt.Errorf("%w: %s: can't drop %q: not one of the run's reviewer nodes", ErrResynthArgs, d, id)
			}
		}
		runs = append(runs, stored{d, run, p})
	}
	if len(runs) == 0 {
		return fmt.Errorf("%w: no pipeline runs under %s", ErrResynthArgs, out)
	}
	rev, err := newReviewer(cfg, rt, &tracker.Locks{}, out)
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range runs {
		dir := filepath.Join(s.dir, name)
		if _, err := os.Stat(filepath.Join(dir, "out", "review.json")); err == nil {
			continue
		}
		if err := rev.WaitBudget(ctx); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := os.RemoveAll(dir); err != nil { // a failed attempt's
			return err
		}
		s.run.Job.PR.Worktree = filepath.Join(cfg.ReposRoot, path.Base(s.run.Job.PR.Repo)) // the eval's worktree is gone; the clone has the head
		run, err := rev.EvalSynth(ctx, s.run, s.p, dir, drop)
		if n := len(run.Nodes); run.Dir == dir && n > 0 && !run.Nodes[n-1].Started.IsZero() { // the review node, last, started
			var m runMeta
			b, rerr := os.ReadFile(filepath.Join(s.dir, "eval.json"))
			if rerr == nil {
				rerr = json.Unmarshal(b, &m)
			}
			err = errors.Join(err, rerr, writeMeta(dir, m))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", dir, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(errs...)
}
