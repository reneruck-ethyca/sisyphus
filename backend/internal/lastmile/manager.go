package lastmile

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/jsonfile"
	"github.com/reneruck/sisyphus/internal/tracker"
	"github.com/reneruck/sisyphus/internal/worktree"
)

// Manager owns the handoffs: accepts them, keeps them in lastmile.json, and
// drives each through its lifecycle.
type Manager struct {
	GH    GitHub
	Tasks TaskRunner // runs the agents; nil when reviews are disabled
	Jira  Jira       // moves the handoffs' tickets; nil = off

	cfg      config.Config
	locks    *tracker.Locks // shared with the tracker and reviews; "lastmile:<id>" guards a handoff's worktree
	path     string
	runHook  func(ctx context.Context, command string, timeout time.Duration, dir string, env map[string]string) error
	kick     chan struct{}
	now      func() time.Time
	removeWT func(ctx context.Context, repoDir, branch string) error // drops a merged handoff's worktree and branch
	token    string                                                  // required to create handoffs (Authorized)

	// OnChange is called, without the lock held, after any handoff changed; the
	// app uses it to refresh the dashboard.
	OnChange func()

	// Assess asks a model about a dirty worktree (dirty.go); nil turns that off.
	Assess    func(ctx context.Context, prompt string) (string, error)
	assessing sync.Map // handoff ids with an assessment in flight

	running runs            // agent runs in flight, by handoff id
	ticking sync.Map        // handoff ids a tick is moving along
	slots   chan struct{}   // tickWorkers of them
	life    context.Context // Run's context, for runs started outside a tick; guarded by mu
	wg      sync.WaitGroup  // their goroutines

	mu       sync.Mutex     // guards handoffs, cursors and the file
	handoffs []Handoff      // oldest first
	cursors  map[string]int // by repo: where the reviewer roster's round-robin continues
}

type storeFile struct {
	Handoffs []Handoff      `json:"handoffs"`
	Cursors  map[string]int `json:"cursors,omitempty"`
}

// New loads the handoffs saved in stateDir/lastmile.json.
func New(cfg config.Config, gh GitHub, locks *tracker.Locks, stateDir string) (*Manager, error) {
	m := &Manager{GH: gh, cfg: cfg, locks: locks, path: filepath.Join(stateDir, "lastmile.json"),
		runHook: tracker.RunHook, kick: make(chan struct{}, 1), slots: make(chan struct{}, tickWorkers), now: time.Now,
		removeWT: func(ctx context.Context, repoDir, branch string) error {
			return worktree.Remove(ctx, repoDir, branch, true)
		}}
	var f storeFile
	if err := jsonfile.Load(m.path, &f); err != nil {
		return nil, err
	}
	m.handoffs, m.cursors = f.Handoffs, f.Cursors
	for i, h := range m.handoffs {
		if Terminal(h.State) && h.JiraSynced == "" {
			m.handoffs[i].JiraSynced = jiraBefore // ended before the sync existed, or while it was off
		}
	}
	var err error
	if m.token, err = LoadToken(stateDir); err != nil {
		return nil, err
	}
	return m, nil
}

// saveLocked writes the handoffs; the caller holds m.mu.
func (m *Manager) saveLocked() error {
	return jsonfile.Save(m.path, storeFile{Handoffs: m.handoffs, Cursors: m.cursors})
}

// List returns the handoffs, oldest first; never nil, so it encodes as [].
func (m *Manager) List() []Handoff {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Handoff{}, m.handoffs...)
}

// Get returns the handoff with this id.
func (m *Manager) Get(id string) (Handoff, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.handoffs, func(h Handoff) bool { return h.ID == id })
	if i < 0 {
		return Handoff{}, false
	}
	return m.handoffs[i], true
}

// Kick asks Run for a tick now.
func (m *Manager) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}
