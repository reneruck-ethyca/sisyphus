package review

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/pipeline"
	"github.com/reneruck/sisyphus/internal/proc"
	"github.com/reneruck/sisyphus/internal/worktree"
)

// NodeRun is one pipeline node's part of a run.
type NodeRun struct {
	ID        string        `json:"id"`
	Status    string        `json:"status"` // NodePending | Running | Succeeded | Failed | Cancelled | NodeSkipped
	Container string        `json:"container,omitempty"`
	Error     string        `json:"error,omitempty"`
	Agent     config.Agent  `json:"agent"`
	Started   time.Time     `json:"started,omitzero"`
	Finished  time.Time     `json:"finished,omitzero"`
	Result    *ClaudeResult `json:"result,omitempty"`
	Tokens    struct {
		In  int `json:"in"`
		Out int `json:"out"`
	} `json:"tokens"`
	CostUSD float64   `json:"cost_usd,omitempty"`
	Stack   *StackRun `json:"stack,omitempty"`
}

const (
	NodePending = "pending"
	NodeSkipped = "skipped" // too few of the nodes it needs succeeded
)

type pipelineOpts struct {
	Eval bool // no GitHub token for the agents, containers labelled sisyphus.eval (the app leaves them alone)
}

func nodeDir(run Run, node string) string { return filepath.Join(run.Dir, "nodes", node) }

const (
	nodeBranchPrefix     = "sisyphus-node/"
	evalNodeBranchPrefix = "sisyphus-eval-node/" // the app's orphan sweep leaves an eval's alone
)

func nodeBranch(prefix string, run Run, node string) string {
	return prefix + strconv.Itoa(run.Job.PR.Number) + "-" + run.ID + "-" + node
}

// repoDir is the clone a worktree belongs to.
func repoDir(ctx context.Context, wt string) (string, error) {
	common, err := worktree.CommonDir(ctx, wt)
	if err != nil {
		return "", err
	}
	return filepath.Dir(common), nil
}

func (r *Reviewer) nodeAgent(n config.PipelineNode) config.Agent {
	if n.Agent != nil {
		return *n.Agent
	}
	return r.cfg.Agent // the PR's agent override applies to single runs only
}

// pipelineRun is one run of a multi-node pipeline: base is the run as it
// started, run its record as the nodes fill it in (under mu).
type pipelineRun struct {
	r                *Reviewer
	o                pipelineOpts
	base             Run
	repoDir, related string

	mu  sync.Mutex
	run Run
}

// runPipeline runs p's nodes for run, each in its own container on its own
// worktree at the PR head, reviewers of a stage in parallel. The run succeeds
// iff its review node does; that node's review.json (and synthesis.json) are
// then copied to run.Dir/out, where posting and the eval read them. Nothing is
// posted here. Node containers, stacks and worktrees are gone when it returns.
func (r *Reviewer) runPipeline(ctx context.Context, run Run, p config.Pipeline, o pipelineOpts) (Run, error) {
	tr := run.Job.PR
	key := tr.Key()
	run.Pipeline = cmp.Or(run.Job.Pipeline, run.Pipeline)
	run.Nodes = make([]NodeRun, len(p.Nodes))
	for i, n := range p.Nodes {
		run.Nodes[i] = NodeRun{ID: n.ID, Status: NodePending, Agent: r.nodeAgent(n)}
	}
	nodes := slices.Clone(run.Nodes)
	r.record(key, run.ID, func(x *Run) { x.Pipeline, x.Nodes = run.Pipeline, nodes })
	pr := &pipelineRun{r: r, o: o, base: run, run: run}

	repo, ok := r.cfg.Repos[tr.Repo]
	if !ok {
		return run, fmt.Errorf("no review.repos entry for %s", tr.Repo)
	}
	if err := os.MkdirAll(run.Dir, 0o755); err != nil {
		return run, retryable{err}
	}
	if err := os.WriteFile(filepath.Join(run.Dir, "log"), nil, 0o644); err != nil { // node starts and ends, then the post note
		return run, retryable{err}
	}
	var err error
	if pr.repoDir, err = repoDir(ctx, tr.Worktree); err != nil {
		return run, retryable{err}
	}
	if pr.related, err = r.checkoutRelated(ctx, run, repo.Related); err != nil {
		return run, retryable{err}
	}
	if r.GitHub != nil {
		if err := r.writeDiscussion(ctx, tr.PRRef, filepath.Join(run.Dir, "context")); err != nil {
			return run, retryable{err}
		}
	}

	slot := map[string]int{} // a node's index in its stage: its cache volumes
	for _, stage := range pipeline.Stages(p.Graph()) {
		for k, id := range stage {
			slot[id] = k
		}
	}
	byID := map[string]config.PipelineNode{}
	review := ""
	for _, n := range p.Nodes {
		byID[n.ID] = n
		if n.Output == "review" {
			review = n.ID
		}
	}
	results := pipeline.Run(ctx, p.Graph(), func(ctx context.Context, n pipeline.Node, ok, failed []string) error {
		return pr.node(ctx, byID[n.ID], slot[n.ID], ok, failed)
	})

	var reviewErr error
	for _, res := range results {
		if res.Skipped {
			status, msg := NodeSkipped, "too few of the nodes it needs succeeded"
			if res.Err != nil {
				status, msg = Cancelled, res.Err.Error()
			}
			pr.update(res.ID, func(x *NodeRun) { x.Status, x.Error = status, msg })
		}
		if res.ID == review {
			reviewErr = res.Err
			if res.Skipped && res.Err == nil {
				reviewErr = fmt.Errorf("%s skipped: too few of the nodes it needs succeeded", review)
			}
		}
	}

	pr.mu.Lock()
	run = pr.run
	pr.mu.Unlock()
	cost, agentRan := 0.0, false
	var claude *ClaudeResult
	for _, n := range run.Nodes {
		cost += n.CostUSD
		agentRan = agentRan || n.Result != nil
		if n.ID == review && n.Result != nil {
			c := *n.Result
			claude = &c
		}
	}
	if claude != nil {
		claude.CostUSD = cost
		run.Claude = claude
		r.record(key, run.ID, func(x *Run) { x.Claude = claude })
	}
	if reviewErr == nil {
		reviewErr = copyOut(filepath.Join(nodeDir(run, review), "out"), filepath.Join(run.Dir, "out"), "review.json", "synthesis.json")
	}
	if reviewErr != nil && !agentRan && ctx.Err() == nil {
		reviewErr = retryable{reviewErr} // no agent got to run: likely setup, as with a single run
	}
	return run, reviewErr
}

// update changes node id in the run and its record.
func (pr *pipelineRun) update(id string, fn func(*NodeRun)) {
	pr.mu.Lock()
	i := slices.IndexFunc(pr.run.Nodes, func(n NodeRun) bool { return n.ID == id })
	fn(&pr.run.Nodes[i])
	n := pr.run.Nodes[i]
	pr.mu.Unlock()
	pr.r.record(pr.base.Job.PR.Key(), pr.base.ID, func(x *Run) {
		if j := slices.IndexFunc(x.Nodes, func(m NodeRun) bool { return m.ID == id }); j >= 0 {
			x.Nodes[j] = n
		}
	})
}

// say adds a sisyphus line to the run's own log.
func (pr *pipelineRun) say(line string) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.r.appendLog(pr.base.Job.PR.Key(), pr.base, "── sisyphus: "+line)
}

// node runs pipeline node n, slot k of its stage, given the needs that
// succeeded (ok) and those that didn't (failed). It fails unless the agent
// succeeds and leaves the output n promises.
func (pr *pipelineRun) node(ctx context.Context, n config.PipelineNode, k int, ok, failed []string) (err error) {
	r, base := pr.r, pr.base
	tr, key := base.Job.PR, base.Job.PR.Key()
	dir := nodeDir(base, n.ID)
	agent := r.nodeAgent(n)
	bg := context.WithoutCancel(ctx)
	var res *ClaudeResult
	var stack *StackRun
	pr.update(n.ID, func(x *NodeRun) { x.Status, x.Started = Running, time.Now() })
	pr.say(n.ID + " started")
	defer func() {
		status, msg := Succeeded, ""
		if err != nil {
			status, msg = Failed, err.Error()
			if ctx.Err() != nil {
				status = Cancelled
			}
		}
		pr.update(n.ID, func(x *NodeRun) {
			x.Status, x.Error, x.Finished, x.Result, x.Stack = status, msg, time.Now(), res, stack
			if res != nil {
				x.Tokens.In, x.Tokens.Out, x.CostUSD = res.TokensIn, res.TokensOut, res.CostUSD
				if price, ok := r.cfg.Prices[agent.Model]; ok && x.CostUSD == 0 {
					x.CostUSD = (float64(res.TokensIn)*price.InputPerM + float64(res.TokensOut)*price.OutputPerM) / 1e6
				}
			}
		})
		pr.say(strings.TrimSuffix(n.ID+" "+status+": "+msg, ": "))
	}()

	for _, d := range []string{"out", "claude"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return err
		}
	}
	prefix := nodeBranchPrefix
	if pr.o.Eval {
		prefix = evalNodeBranchPrefix
	}
	branch := nodeBranch(prefix, base, n.ID)
	defer func() { // also after a failed add, which may have left the branch
		if err := r.rmTree(bg, pr.repoDir, branch); err != nil {
			slog.Warn("removing node worktree", "pr", key, "run", base.ID, "branch", branch, "err", err)
		}
	}()
	wt, err := r.addTree(ctx, pr.repoDir, branch, tr.HeadSHA)
	if err != nil {
		return fmt.Errorf("node worktree: %w", err)
	}

	repo := r.cfg.Repos[tr.Repo]
	if st := repo.Stack; n.Stack && st != nil && !skipsStack(st, tr.Files) {
		at := base
		at.Dir, at.Job.PR.Worktree = dir, wt
		stack, err = r.startStack(ctx, at, st, nodeStackID(tr, n.ID))
		defer func() { // logged; a stack that won't go stays recorded for the orphan sweep
			_ = r.removeStacks(func(k string) bool { return k == key+"/"+n.ID })
		}()
		if err != nil {
			return err
		}
	}

	role, file := n.Prompt, ""
	if _, err := fs.Stat(prompts, "prompts/role-"+n.Prompt+".md"); err != nil {
		role, file = "", config.ExpandHome(n.Prompt)
	}
	prompt, err := renderRole(role, file, PromptData{PR: tr, Reason: base.Job.Reason, PreviousHead: r.previousHead(key),
		Workdir: cmp.Or(repo.Workdir, wt), Diff: diffCommand(base.Job), Related: pr.related, Notes: repo.Notes,
		Stack: stack != nil, Vendor: agent.Vendor, Inputs: ok, Missing: failed})
	if err != nil {
		return fmt.Errorf("prompt: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "prompt.md"), []byte(prompt), 0o644); err != nil {
		return err
	}
	var inputs map[string]string
	meta := ""
	if len(n.Needs) > 0 {
		inputs = map[string]string{}
		for _, id := range ok {
			inputs[id] = filepath.Join(nodeDir(base, id), "out")
		}
		meta = filepath.Join(dir, "inputs", "_meta")
		b, _ := json.Marshal(append([]string{}, failed...))
		if err := os.MkdirAll(meta, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(meta, "missing.json"), b, 0o644); err != nil {
			return err
		}
	}
	if r.GitHub != nil {
		if err := os.CopyFS(filepath.Join(dir, "context"), os.DirFS(filepath.Join(base.Dir, "context"))); err != nil {
			return err
		}
	}
	codexHome := ""
	if agent.Vendor == "codex" && n.EnvFile != "" { // on an API key: its own CODEX_HOME, never the shared sign-in
		codexHome = filepath.Join(dir, "codex")
	}
	labels := map[string]string{"sisyphus": "1", "sisyphus.run": base.ID, "sisyphus.pr": key, "sisyphus.node": n.ID}
	beforeAgent := ""
	if pr.o.Eval {
		labels = map[string]string{"sisyphus.eval": key, "sisyphus.run": base.ID, "sisyphus.node": n.ID}
		beforeAgent = "unset GH_TOKEN GITHUB_TOKEN\n"
	}
	network := ""
	if stack != nil {
		network = stack.Network()
	}
	spec, err := buildSpec(ctx, r.cfg, specReq{
		Repo: tr.Repo, Worktree: wt, Dir: dir, RunID: base.ID, Agent: agent, Network: network,
		Name: "sisyphus-" + strings.NewReplacer("/", "-", "#", "-").Replace(key) + "-" + base.ID + "-" + n.ID,
		Env: map[string]string{
			"SISYPHUS_REASON": base.Job.Reason, "SISYPHUS_PR_URL": tr.URL, "SISYPHUS_PR_NUMBER": strconv.Itoa(tr.Number),
			"SISYPHUS_BRANCH": tr.HeadRef, "SISYPHUS_HEAD_SHA": tr.HeadSHA, "SISYPHUS_NODE": n.ID,
		},
		Labels: labels, Related: repo.Related, RelatedDir: relatedDir(base),
		WithContext: r.GitHub != nil, BeforeAgent: beforeAgent,
		CacheSuffix: "-n" + strconv.Itoa(k), Inputs: inputs, InputsMeta: meta,
		NodeEnvFile: n.EnvFile, CodexHome: codexHome, MaxTurns: n.MaxTurns,
	})
	if err != nil {
		return err
	}
	cid, err := r.rt.Start(ctx, spec)
	if err != nil {
		r.removeRun(bg, spec.Labels) // `docker run` failing doesn't mean the daemon didn't start it
		return err
	}
	defer r.removeContainer(bg, base.ID, cid)
	pr.update(n.ID, func(x *NodeRun) { x.Container = cid })

	logs, err := r.tail(bg, key, base, n.ID, cid, nil)
	defer logs.cancel()
	if err != nil {
		slog.Warn("creating node log", "run", base.ID, "node", n.ID, "err", err)
	}
	code, err := r.rt.Wait(ctx, cid)
	if err != nil && ctx.Err() != nil {
		stopCtx, cancel := context.WithTimeout(bg, time.Minute)
		if err := r.rt.Stop(stopCtx, cid); err != nil {
			slog.Warn("stopping node container", "run", base.ID, "node", n.ID, "err", err) // removed either way
		}
		_, _ = r.rt.Wait(stopCtx, cid)
		cancel()
		err = context.Cause(ctx)
	}
	logs.drain()
	res = logs.result
	pr.mu.Lock()
	for _, w := range logs.usage {
		pr.run.Usage = observe(observe(pr.run.Usage, Window{w.ResetsAt, w.First}), Window{w.ResetsAt, w.Last})
	}
	pr.mu.Unlock()
	switch {
	case err != nil:
		return err
	case res != nil && res.IsError:
		return fmt.Errorf("%s: %s", agent.Vendor, cmp.Or(res.Error, res.Subtype))
	case code != 0:
		return fmt.Errorf("exited %d", code)
	case res == nil:
		return errors.New("the agent produced no result")
	}
	if n.Output == "review" {
		f, err := ReadReviewFile(dir)
		if err == nil && f == nil {
			err = errors.New("the agent wrote no out/review.json")
		}
		return err
	}
	_, err = ReadFindings(filepath.Join(dir, "out"))
	return err
}

// copyOut copies the named files that exist from a container's out dir,
// refusing symlinks that lead outside it.
func copyOut(from, to string, names ...string) error {
	root, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	for _, name := range names {
		b, err := root.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(to, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// sweepNodeTrees removes node worktrees and branches no running run owns:
// left by a crash, or by a pipeline run lost in a restart.
func (r *Reviewer) sweepNodeTrees(ctx context.Context) {
	r.mu.Lock()
	trees := map[string]bool{}
	for key, runs := range r.st.Runs {
		for _, run := range runs {
			if !strings.HasPrefix(key, taskPrefix) && run.Job.PR.Worktree != "" {
				trees[run.Job.PR.Worktree] = true
			}
		}
	}
	r.mu.Unlock()
	repos := map[string]bool{}
	for wt := range trees {
		if dir, err := repoDir(ctx, wt); err == nil {
			repos[dir] = true
		}
	}
	for repo := range repos {
		out, err := proc.Run(ctx, repo, "git", "for-each-ref", "--format=%(refname:short)", "refs/heads/"+nodeBranchPrefix)
		if err != nil {
			slog.Warn("listing node branches", "repo", repo, "err", err)
			continue
		}
		for _, branch := range strings.Fields(out) {
			if r.ownsBranch(branch) {
				continue
			}
			slog.Warn("removing orphaned node worktree", "repo", repo, "branch", branch)
			if err := r.rmTree(ctx, repo, branch); err != nil {
				slog.Warn("removing node worktree", "repo", repo, "branch", branch, "err", err)
			}
		}
	}
}

// ownsBranch says a running run's node may be using branch.
func (r *Reviewer) ownsBranch(branch string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, runs := range r.st.Runs {
		for _, run := range runs {
			if run.Status == Running && strings.HasPrefix(branch, nodeBranch(nodeBranchPrefix, run, "")) {
				return true
			}
		}
	}
	return false
}
