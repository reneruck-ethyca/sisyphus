package lastmile

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/jira"
	"github.com/reneruck/sisyphus/internal/jsonfile"
	"github.com/reneruck/sisyphus/internal/tracker"
)

type fakeJira struct {
	mu     sync.Mutex
	status map[string]string // ticket → status; missing = no such ticket
	calls  []string
}

func (f *fakeJira) Status(_ context.Context, key string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.status[key]
	if !ok {
		return "", false, jira.ErrNotFound
	}
	return s, s == "Done" || s == "WONT DO", nil
}

func (f *fakeJira) MoveTo(_ context.Context, key, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key+"→"+to)
	f.status[key] = to
	return nil
}

func (f *fakeJira) Comment(_ context.Context, key, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key+": "+text)
	return nil
}

func jiraManager(t *testing.T, saved ...Handoff) (*Manager, *fakeJira) {
	t.Helper()
	cfg, err := config.Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := jsonfile.Save(filepath.Join(dir, "lastmile.json"), storeFile{Handoffs: saved}); err != nil {
		t.Fatal(err)
	}
	m, err := New(cfg, &FakeGitHub{}, &tracker.Locks{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	fj := &fakeJira{status: map[string]string{}}
	m.Jira = fj
	return m, fj
}

func TestJiraFollowsTheHandoffForwardOnly(t *testing.T) {
	m, fj := jiraManager(t)
	ctx := context.Background()
	fj.status = map[string]string{"ENG-1": "To Do", "ENG-2": "In Review", "ENG-3": "WONT DO"}

	h := Handoff{ID: "a", State: StateHandedOff, Title: "ENG-1: x", Branch: "eng-2-x"}
	m.syncJira(ctx, &h, nil)
	if h.JiraSynced != jiraInProgress || !slices.Equal(fj.calls, []string{"ENG-1→In Progress"}) {
		t.Fatalf("handed off: synced %q calls %v", h.JiraSynced, fj.calls) // ENG-2 is past In Progress already
	}
	h.PRNumber, h.State, h.Title = 7, StateCIRunning, "ENG-1 ENG-3 RELEASE-2: x"
	m.syncJira(ctx, &h, nil)
	if h.JiraSynced != jiraInReview || !slices.Equal(fj.calls[1:], []string{"ENG-1→In Review"}) {
		t.Fatalf("PR open: synced %q calls %v", h.JiraSynced, fj.calls) // ENG-3 is done; RELEASE-2 isn't a project
	}
	m.syncJira(ctx, &h, nil)
	if len(fj.calls) != 2 {
		t.Errorf("settled handoff called Jira again: %v", fj.calls)
	}

	explicit := Handoff{ID: "b", State: StateCIRunning, PRNumber: 8, Jira: "OPS-9", Title: "ENG-1: x"}
	if got := m.jiraKeys(explicit); !slices.Equal(got, []string{"OPS-9"}) {
		t.Errorf("--jira keys = %v", got)
	}
	m.syncJira(ctx, &explicit, nil) // OPS-9 doesn't exist: skipped, not retried forever
	if explicit.JiraSynced != jiraInReview {
		t.Errorf("missing ticket left it unsettled: %q", explicit.JiraSynced)
	}
}

func TestJiraDoneOnceTheLastPRMerges(t *testing.T) {
	m, fj := jiraManager(t)
	fj.status = map[string]string{"ENG-1": "In Review"}
	m.handoffs = []Handoff{
		{ID: "a", State: StateMerged, PRNumber: 1, Jira: "ENG-1", JiraSynced: jiraInReview},
		{ID: "b", State: StateClosed, PRNumber: 3, PRURL: "https://github.com/o/r/pull/3", Jira: "ENG-1", JiraSynced: jiraInReview},
		{ID: "c", State: StateCIRunning, PRNumber: 2, Title: "ENG-1: second half", JiraSynced: jiraInReview},
	}
	if m.jiraTarget(m.handoffs[0], m.handoffs) != "" {
		t.Error("Done while another PR for the ticket is open")
	}
	m.tickJira(context.Background(), m.handoffs[1])
	if !slices.Equal(fj.calls, []string{"ENG-1: https://github.com/o/r/pull/3 was closed without merging."}) {
		t.Errorf("closed: calls %v", fj.calls)
	}

	m.handoffs[2].State = StateMerged
	m.tick(context.Background())
	if fj.status["ENG-1"] != jiraDone || len(fj.calls) != 2 {
		t.Errorf("after the last merge: %q, calls %v", fj.status["ENG-1"], fj.calls)
	}
	m.tick(context.Background())
	if len(fj.calls) != 2 {
		t.Errorf("ended handoffs kept syncing: %v", fj.calls)
	}
}

func TestJiraLeavesHandoffsThatEndedBeforeIt(t *testing.T) {
	m, fj := jiraManager(t, Handoff{ID: "old", State: StateMerged, PRNumber: 1, Jira: "ENG-1"})
	fj.status = map[string]string{"ENG-1": "To Do"}
	m.tick(context.Background())
	if len(fj.calls) != 0 {
		t.Errorf("synced a handoff from before: %v", fj.calls)
	}
}
