package lastmile

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/reneruck/sisyphus/internal/github"
	"github.com/reneruck/sisyphus/internal/proc"
	"github.com/reneruck/sisyphus/internal/worktree"
)

// tickWorkers bounds how many handoffs move along at once.
// ponytail: fixed; make it a setting if GitHub rate limits or the host's git load call for it.
const tickWorkers = 4

// Run ticks every lastmile.interval and on Kick until ctx is done. A tick doesn't
// wait for its handoffs, so one that hangs holds up only itself.
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.life = ctx
	m.mu.Unlock()
	t := time.NewTicker(m.cfg.LastMile.Interval.Duration)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-m.kick:
		case <-ctx.Done():
			return
		}
		m.dispatch(ctx)
	}
}

// tick moves each open handoff along and waits for them.
func (m *Manager) tick(ctx context.Context) { m.dispatch(ctx).Wait() }

// dispatch moves each open handoff along, up to tickWorkers at a time; one still
// in flight from an earlier tick is skipped. A failure stays with its handoff
// (Error) and never stops the others.
func (m *Manager) dispatch(ctx context.Context) *sync.WaitGroup {
	var wg sync.WaitGroup
	all := m.List()
	for _, h := range all {
		if Terminal(h.State) && m.jiraSettled(h, all) {
			continue
		}
		if _, busy := m.ticking.LoadOrStore(h.ID, true); busy {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer m.ticking.Delete(h.ID)
			select {
			case m.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-m.slots }()
			cur, ok := m.Get(h.ID) // it may have changed while waiting for a slot
			switch {
			case !ok:
			case Terminal(cur.State):
				m.tickJira(ctx, cur)
			default:
				m.tickOne(ctx, cur)
			}
		}()
	}
	return &wg
}

func (m *Manager) tickOne(ctx context.Context, h Handoff) {
	if ctx.Err() != nil {
		return
	}
	next := h
	next.Error = ""
	finished, err := m.advance(ctx, &next)
	if err != nil {
		slog.Warn("lastmile tick failed", "id", h.ID, "err", err)
		next.Error = err.Error()
	}
	m.syncJira(ctx, &next, m.List())
	m.judge(&next)
	changed := !reflect.DeepEqual(h, next)
	if changed && !m.commit(ctx, h, next) {
		return // a finished run stays in memory: the next tick applies it to the fresh handoff
	}
	if finished {
		m.running.drop(h.ID)
	}
	if changed {
		m.afterCommit(ctx, h, next)
	}
}

// advance does one handoff's tick on h: open the PR, or read it and move it on.
// finished says it applied a run's outcome, which the caller drops once it's stored.
func (m *Manager) advance(ctx context.Context, h *Handoff) (finished bool, err error) {
	if h.PRNumber == 0 {
		return false, m.openPR(ctx, h)
	}
	a, running := m.running.get(h.ID)
	if !running && h.Run != nil {
		m.lostRun(ctx, h)
	}
	if running {
		if !a.done {
			return false, nil // the agent holds the worktree; the handoff shows "fix agent running"
		}
		// A run just ended. Don't read the PR in the same tick: right after a push GitHub
		// may still show the old head's red checks. The next tick reads the new head.
		m.agentFinished(ctx, h, a)
		if h.RebaseAsked != "" {
			m.Kick() // the agent asked for a rebase: the next tick runs it now, not at the interval
		}
		return true, nil
	}
	return false, m.follow(ctx, h)
}

// lockedGit runs git in the handoff's worktree while holding its lock.
func (m *Manager) lockedGit(ctx context.Context, h Handoff, args ...string) (string, error) {
	unlock, err := m.lockWorktree(ctx, h.ID, h.Worktree)
	if err != nil {
		return "", err
	}
	defer unlock()
	return proc.Run(ctx, h.Worktree, "git", args...)
}

// prTitle puts the Jira key in front unless the title has it already.
func prTitle(title, jira string) string {
	if jira == "" || strings.Contains(title, jira) {
		return title
	}
	return jira + ": " + title
}

// prBody is the body the handoff gave, else the repo's PR template, else nothing.
// The template comes from git, not the file system: git shows a symlink as its
// target path, where reading the file would publish whatever host file it points at.
func prBody(ctx context.Context, h Handoff) string {
	if h.Body != "" {
		return h.Body
	}
	b, err := proc.Run(ctx, h.Worktree, "git", "show", "HEAD:.github/pull_request_template.md")
	if err != nil || len(b) > 64<<10 {
		return ""
	}
	return b
}

// openPR pushes the branch and opens the PR ready for review, or adopts the one
// already open for the branch: a crash between the two must not open a second PR.
func (m *Manager) openPR(ctx context.Context, h *Handoff) error {
	if _, err := m.lockedGit(ctx, *h, "push", "-u", "origin", h.Branch); err != nil {
		return err
	}
	ref, found, err := m.GH.FindPR(ctx, h.Repo, h.Branch)
	if err != nil {
		return err
	}
	if !found {
		body := prBody(ctx, *h)
		if ref, err = m.GH.CreatePR(ctx, h.Repo, github.NewPR{Base: h.Base, Head: h.Branch, Title: prTitle(h.Title, h.Jira),
			Body: body, Labels: h.Labels}); err != nil {
			return err
		}
	} else {
		in, err := m.GH.Inbox(ctx, ref)
		if err != nil {
			return err
		}
		h.Cursor = adoptCursor(in, m.cfg.User)
	}
	h.PRNumber, h.PROpened = ref.Number, m.now()
	h.PRURL = fmt.Sprintf("https://github.com/%s/pull/%d", ref.Repo, ref.Number)
	h.State, h.Updated = StatePROpen, m.now()
	logEvent(h, m.now(), "pr-opened", h.PRURL)
	return nil
}

// follow reads the PR and applies the state machine: merged or closed ends the
// handoff, otherwise reviewers are requested and the state follows CI and reviews.
func (m *Manager) follow(ctx context.Context, h *Handoff) error {
	ref := github.PRRef{Repo: h.Repo, Number: h.PRNumber}
	p, err := m.GH.PRView(ctx, ref)
	if err != nil {
		return err
	}
	switch p.State {
	case "MERGED":
		m.outcome(*h, p.MergedBy, p.HeadSHA, "merged", p.MergedAt)
		m.finish(h, StateMerged)
		return nil
	case "CLOSED":
		m.outcome(*h, "", p.HeadSHA, "closed", p.ClosedAt)
		m.finish(h, StateClosed)
		return nil
	}
	s := buildSnapshot(p, h.PROpened, m.now(), m.cfg.LastMile.BotLogins)
	base := cmp.Or(p.BaseRef, h.Base)
	s.Behind = m.behind(ctx, *h, base)
	h.Snapshot = &s
	if h.DownrevHead != "" && s.Head != h.DownrevHead && s.Head != h.DownrevFrom { // still DownrevFrom: GitHub hasn't shown the push yet
		m.unlabelDownrev(ctx, h, "the head moved on")
	}
	if !s.Draft && h.ReadyAt.IsZero() {
		h.ReadyAt = m.now()
	}
	if h.State == StateNeedsHuman { // a person has it; only merged and closed are watched
		m.checkDirty(ctx, h)
		if h.EscalatedBy == TriggerCI && s.CI == CIGreen && h.Dirty == nil { // ...unless CI was all it was there for
			m.dropNeedsHumanLabel(ctx, *h)
			m.unescalate(h)
			logEvent(h, m.now(), "resumed", "CI is green again, so TLM takes it back")
		}
		return nil
	}
	if m.githubLagging(ctx, *h, s.Head) {
		if h.RebaseAsked != "" {
			time.AfterFunc(lagRetry, m.Kick) // a rebase is waiting on GitHub catching up with a push
		}
		return nil
	}

	noteRemoved(h, p)
	if err := m.detectStack(ctx, h, p); err != nil {
		return err
	}
	// GitHub restacks a native stack itself, with pushes TLM didn't make: the worktree follows them.
	if h.StackNumber != 0 {
		if err := m.syncWorktree(ctx, *h, s.Head); err != nil {
			h.EscalatedBy = TriggerConflict
			m.escalate(ctx, h, "the worktree can't follow GitHub's restack: "+err.Error())
			return nil
		}
	}
	if done, err := m.stack(ctx, h, p, s); done || err != nil {
		return err
	}
	if state, reason, handled, err := m.queueRemoved(ctx, h, &s); err != nil {
		return err
	} else if handled {
		if state == StateNeedsHuman {
			m.escalate(ctx, h, reason)
		} else {
			m.setState(h, state, reason)
		}
		return nil
	}
	if done, err := m.drift(ctx, h, s, base); done || err != nil {
		return err
	}
	// Follow a retarget made on GitHub once the branch has caught up with the new base:
	// until then drift's fork-point needs the old base's name.
	if p.BaseRef != "" && p.BaseRef != h.Base && s.Behind == 0 {
		logEvent(h, m.now(), "retarget", fmt.Sprintf("PR base changed on GitHub: %s -> %s", h.Base, p.BaseRef))
		h.Base = p.BaseRef
	}
	state, reason := nextState(*h, s)
	if s.CI == CIRed {
		s.Failures = m.failures(ctx, *h, s.Checks)
	}
	// Review feedback goes first, whatever CI says: answering it pushes and restarts CI
	// anyway, so a red run is only handled once there's nothing new to answer.
	fstate, freason, err := m.feedback(ctx, h, p, &s, state, reason)
	if err != nil {
		return err
	}
	if fstate != state || freason != reason {
		state, reason = fstate, freason
	} else if s.CI == CIRed {
		if h.Autonomy.FixCI {
			if state, reason, err = m.redState(ctx, h, s); err != nil {
				return err
			}
		} else if rerun, err := m.rerunFlakes(ctx, h, s); err != nil {
			return err
		} else if rerun {
			state, reason = StateCIRunning, ""
		}
		if state == StateNeedsHuman {
			h.EscalatedBy = TriggerCI
		}
	}
	if s.Draft && h.ReadyAt.IsZero() { // once: a PR a person put back in draft stays there, unmerged
		if err := m.markReady(ctx, h, ref, &s); err != nil {
			return err
		}
	}
	// Requests follow the state computed before them: humans are asked once the PR is
	// ready, and the handoff shows the old state until the next tick.
	if err := m.requestReviewers(ctx, h, ref, s); err != nil {
		return err
	}
	if state != StateNeedsHuman {
		var err error
		if state, reason, err = m.mergeStep(ctx, h, s, state, reason); err != nil {
			return err
		}
	}
	if state == StateNeedsHuman {
		m.escalate(ctx, h, reason)
		return nil
	}
	m.setState(h, state, reason)
	return nil
}

// behind counts how many commits of origin/<base> the branch lacks. A failed
// fetch keeps the last count: it's information, not a reason to stop.
func (m *Manager) behind(ctx context.Context, h Handoff, base string) int {
	last := 0
	if h.Snapshot != nil {
		last = h.Snapshot.Behind
	}
	if _, err := m.lockedGit(ctx, h, "fetch", "--quiet", "origin", fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", base, base)); err != nil {
		slog.Warn("lastmile fetch failed", "id", h.ID, "err", err)
		return last
	}
	out, err := m.lockedGit(ctx, h, "rev-list", "--count", "HEAD..origin/"+base)
	if err != nil {
		return last
	}
	n, _ := strconv.Atoi(out)
	return n
}

// setState moves h to state; Updated changes only when it does.
func (m *Manager) setState(h *Handoff, state, reason string) {
	if h.State != state {
		h.State, h.Updated = state, m.now()
		logEvent(h, h.Updated, "state", strings.TrimSuffix(state+": "+reason, ": "))
	}
	h.Reason = reason
}

// finish ends the handoff: merged or closed. The branch is free again.
func (m *Manager) finish(h *Handoff, state string) {
	h.State, h.Updated, h.Reason = state, m.now(), ""
	logEvent(h, h.Updated, "state", state)
}

// escalate puts h in needs-human: the label on the PR (created if the repo lacks
// it), and the state, which keeps where it was in PrevState. Label failures are
// logged; the state is what matters.
func (m *Manager) escalate(ctx context.Context, h *Handoff, reason string) {
	ref := github.PRRef{Repo: h.Repo, Number: h.PRNumber}
	label := m.cfg.LastMile.NeedsHumanLabel
	err := m.GH.CreateLabel(ctx, h.Repo, label, "d93f0b", "Waiting for a human")
	if err == nil {
		err = m.GH.EditPR(ctx, ref, github.PREdit{AddLabels: []string{label}})
	}
	if err != nil {
		slog.Warn("lastmile needs-human label failed", "id", h.ID, "err", err)
	}
	m.letGoLogged(ctx, h)
	h.PrevState = h.State
	m.setState(h, StateNeedsHuman, reason)
}

// afterCommit sends the notifications a tick's change calls for.
func (m *Manager) afterCommit(ctx context.Context, before, after Handoff) {
	m.changed()
	if !before.ParentMerged && after.ParentMerged {
		m.Notify(ctx, after, EventStackParentMerged)
	}
	switch {
	case before.PRNumber == 0 && after.PRNumber != 0:
		m.Notify(ctx, after, EventPROpened)
	case before.State == after.State:
	case after.State == StateMerged:
		m.Notify(ctx, after, EventMerged)
		m.removeWorktree(ctx, after)
	case after.State == StateClosed:
		m.Notify(ctx, after, EventClosed)
	case after.State == StateNeedsHuman:
		m.Notify(ctx, after, EventNeedsHuman)
	}
}

// commit stores what a tick did to h. A reviewer edit that arrived while the
// tick ran wins over the tick's copy of the list.
func (m *Manager) commit(ctx context.Context, before, after Handoff) bool {
	m.mu.Lock()
	i := slices.IndexFunc(m.handoffs, func(o Handoff) bool { return o.ID == after.ID })
	if i < 0 || m.handoffs[i].Gen != before.Gen {
		// gone, or resumed or cancelled while the tick ran: its view is stale
		var release *Handoff
		if i >= 0 {
			release = m.keepArmed(i, before, after)
		}
		m.mu.Unlock()
		if release != nil {
			m.letGoLogged(ctx, release)
		}
		return false
	}
	defer m.mu.Unlock()
	cur := m.handoffs[i]
	if after.Run != nil || before.Run == nil {
		after.Run = cur.Run // markRun's copy: it may have the setup's end, or be a run launched since
	}
	if !slices.Equal(cur.Reviewers, before.Reviewers) || cur.ReviewersSet != before.ReviewersSet {
		after.Reviewers, after.ReviewersSet, after.ReviewersPending = cur.Reviewers, cur.ReviewersSet, cur.ReviewersPending
		after.Removed = cur.Removed
		// as setReviewers does: someone newly named is no earlier request the next tick would call removed
		after.Requested = without(after.Requested, without(cur.Reviewers, before.Reviewers...)...)
	}
	m.handoffs[i] = after
	if err := m.saveLocked(); err != nil {
		slog.Error("lastmile save failed", "err", err)
	}
	return true
}

// keepArmed hands what a discarded tick armed on GitHub (auto-merge, a place in
// the merge queue) to the stored handoff i, so TLM still knows it's there; or,
// when that handoff no longer merges, returns it with them for the caller to
// let go of. The caller holds m.mu.
func (m *Manager) keepArmed(i int, before, after Handoff) *Handoff {
	armed := after.AutoMergeSet && !before.AutoMergeSet
	queued := !after.EnqueuedAt.IsZero() && !after.EnqueuedAt.Equal(before.EnqueuedAt)
	if !armed && !queued {
		return nil
	}
	cur := &m.handoffs[i]
	var release *Handoff
	if mode := cur.Autonomy.Merge; Terminal(cur.State) || cur.State == StateNeedsHuman ||
		(!cur.MergeRequested && (mode == MergeOff || mode == MergeShadow)) {
		rel := *cur
		rel.Snapshot, rel.AutoMergeSet, rel.EnqueuedAt = after.Snapshot, armed, time.Time{}
		if queued {
			rel.EnqueuedAt, cur.DequeuedAt = after.EnqueuedAt, m.now()
		}
		release = &rel
	} else {
		if armed {
			cur.AutoMergeSet, cur.AutoMergeHead, cur.AutoMergeKicks, cur.AutoMergeAt = true, after.AutoMergeHead, after.AutoMergeKicks, after.AutoMergeAt
		}
		if queued {
			cur.EnqueuedAt, cur.EnqueuedHead = after.EnqueuedAt, after.EnqueuedHead
		}
	}
	if err := m.saveLocked(); err != nil {
		slog.Error("lastmile save failed", "err", err)
	}
	return release
}

// lagRetry is how soon a tick looks again when GitHub lags behind a push and a rebase waits.
const lagRetry = 15 * time.Second

// githubLagging says the worktree holds a push GitHub doesn't report yet: HEAD
// is what origin has for the branch and descends from the PR's head. Acting on
// the stale head now would only trip runAgent's head check, so the tick waits.
func (m *Manager) githubLagging(ctx context.Context, h Handoff, prHead string) bool {
	if h.Worktree == "" || prHead == "" {
		return false
	}
	local, err := worktree.HeadSHA(ctx, h.Worktree)
	if err != nil || local == prHead {
		return false
	}
	pushed, err := proc.Run(ctx, h.Worktree, "git", "rev-parse", "--verify", "-q", "refs/remotes/origin/"+h.Branch)
	if err != nil || pushed != local {
		return false
	}
	if _, err := proc.Run(ctx, h.Worktree, "git", "merge-base", "--is-ancestor", prHead, local); err != nil {
		return false
	}
	slog.Info("lastmile waiting for GitHub to see the push", "id", h.ID, "local", local[:min(len(local), 12)], "pr", prHead[:min(len(prHead), 12)])
	return true
}
