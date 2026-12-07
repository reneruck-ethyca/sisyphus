package lastmile

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/reneruck/sisyphus/internal/jira"
)

// Jira moves a handoff's tickets along with its PR (design §7.5); *jira.Client is one.
type Jira interface {
	Status(ctx context.Context, key string) (name string, done bool, err error)
	MoveTo(ctx context.Context, key, status string) error
	Comment(ctx context.Context, key, text string) error
}

// What a handoff's tickets should get; the statuses are the ENG workflow's.
const (
	jiraInProgress = "In Progress"
	jiraInReview   = "In Review"
	jiraDone       = "Done"
	jiraCommented  = "commented"      // closed unmerged: one comment, no move
	jiraBefore     = "before-sync-on" // ended before the sync was on: left alone
)

// ponytail: status names of one workflow; per-project names when a second project needs them.
func jiraRank(status string) int {
	switch strings.ToLower(status) {
	case "in progress":
		return 1
	case "in review":
		return 2
	case "done":
		return 3
	}
	return 0
}

// jiraKeys are h's tickets: its --jira key, else the configured projects' keys in its title and branch.
func (m *Manager) jiraKeys(h Handoff) []string {
	if h.Jira != "" {
		return []string{h.Jira}
	}
	return slices.DeleteFunc(jira.Keys(h.Title, strings.ToUpper(h.Branch)), func(k string) bool {
		project, _, _ := strings.Cut(k, "-")
		return !slices.Contains(m.cfg.LastMile.JiraProjects, project)
	})
}

// jiraTarget is what h's tickets should get now; "" = nothing. A merged handoff
// moves its tickets to Done only once no open handoff shares one of them.
func (m *Manager) jiraTarget(h Handoff, all []Handoff) string {
	switch {
	case h.State == StateCancelled || h.JiraSynced == jiraBefore:
		return ""
	case h.State == StateClosed:
		return jiraCommented
	case h.State == StateMerged:
		keys := m.jiraKeys(h)
		if slices.ContainsFunc(all, func(o Handoff) bool {
			return o.ID != h.ID && !Terminal(o.State) && slices.ContainsFunc(m.jiraKeys(o), func(k string) bool { return slices.Contains(keys, k) })
		}) {
			return ""
		}
		return jiraDone
	case h.PRNumber == 0:
		return jiraInProgress
	}
	return jiraInReview
}

// jiraSettled says h's tickets have what they should; all is every handoff.
func (m *Manager) jiraSettled(h Handoff, all []Handoff) bool {
	t := m.jiraTarget(h, all)
	return m.Jira == nil || t == "" || h.JiraSynced == t
}

// syncJira brings h's tickets to its target and records it in JiraSynced. A
// failure is logged and tried again on the next tick: tickets never block a handoff.
func (m *Manager) syncJira(ctx context.Context, h *Handoff, all []Handoff) {
	if m.jiraSettled(*h, all) {
		return
	}
	target := m.jiraTarget(*h, all)
	for _, key := range m.jiraKeys(*h) {
		moved, err := m.syncTicket(ctx, *h, key, target)
		if err != nil {
			slog.Warn("lastmile jira sync failed", "id", h.ID, "ticket", key, "target", target, "err", err)
			return
		}
		if moved {
			logEvent(h, m.now(), "jira", key+": "+target)
		}
	}
	h.JiraSynced = target
}

// syncTicket moves key forward to target, or comments; moved says it changed the ticket.
func (m *Manager) syncTicket(ctx context.Context, h Handoff, key, target string) (moved bool, err error) {
	if target == jiraCommented {
		err = m.Jira.Comment(ctx, key, h.PRURL+" was closed without merging.")
	} else {
		var cur string
		var done bool
		if cur, done, err = m.Jira.Status(ctx, key); err == nil && !done && jiraRank(cur) < jiraRank(target) {
			err = m.Jira.MoveTo(ctx, key, target)
		} else if err == nil {
			return false, nil // never backwards, never out of done
		}
	}
	if errors.Is(err, jira.ErrNotFound) || errors.Is(err, jira.ErrNoTransition) {
		slog.Warn("lastmile jira ticket skipped", "id", h.ID, "ticket", key, "err", err)
		return false, nil
	}
	return err == nil, err
}

// tickJira syncs an ended handoff's tickets: its own ticks are over.
func (m *Manager) tickJira(ctx context.Context, h Handoff) {
	next := h
	m.syncJira(ctx, &next, m.List())
	if next.JiraSynced != h.JiraSynced && m.commit(ctx, h, next) {
		m.changed()
	}
}
