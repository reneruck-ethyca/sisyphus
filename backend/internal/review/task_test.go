package review

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reneruck/sisyphus/internal/config"
)

// finishTask ends the n-th started container like an agent run: result.json (or not), then exit.
func (f *fixture) finishTask(t *testing.T, n int, result string, code int) {
	t.Helper()
	waitFor(t, "task container", func() bool { return len(f.rt.Started()) > n })
	s := f.rt.Started()[n]
	if result != "" {
		for _, m := range s.Mounts {
			if m.Target == "/out" {
				if err := os.WriteFile(filepath.Join(m.Source, "result.json"), []byte(result), 0o644); err != nil {
					t.Error(err)
				}
			}
		}
	}
	waitFor(t, "container listed", func() bool { return len(f.containers()) > 0 })
	for _, c := range f.containers() {
		if c.Running {
			f.rt.Finish(c.ID, code, "")
			return
		}
	}
}

func (f *fixture) task(id string) Task {
	return Task{ID: id, Repo: "ethyca/a", Worktree: f.tr.Worktree, Prompt: "fix it", Context: map[string]string{"snap.json": "{}"}}
}

func TestRunTaskReturnsResult(t *testing.T) {
	f := newFixture(t, func(c *config.Review) { c.Env = []string{"GH_TOKEN"} })
	f.start(t)
	t.Setenv("GH_TOKEN", "secret")
	go f.finishTask(t, 0, `{"summary":"ok"}`, 0)
	res, err := f.r.RunTask(context.Background(), f.task("h1"))
	if err != nil || string(res.Result) != `{"summary":"ok"}` {
		t.Fatalf("res = %q, %v", res.Result, err)
	}
	s := f.rt.Started()[0]
	if v, ok := s.Env["GH_TOKEN"]; !ok || v != "" || s.Env["GITHUB_TOKEN"] != "" || s.Labels["sisyphus.task"] != "h1" || s.Labels["sisyphus.pr"] != "" {
		t.Fatalf("env/labels = %v %v", s.Env, s.Labels)
	}
	var mounts []string
	for _, m := range s.Mounts {
		mounts = append(mounts, m.Target)
	}
	if !strings.Contains(strings.Join(mounts, " "), "/sisyphus/context") || !strings.Contains(res.Dir, filepath.Join("tasks", "h1")) {
		t.Fatalf("mounts = %v dir = %s", mounts, res.Dir)
	}
	if b, _ := os.ReadFile(filepath.Join(res.Dir, "prompt.md")); string(b) != "fix it" {
		t.Fatalf("prompt = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(res.Dir, "context", "snap.json")); string(b) != "{}" {
		t.Fatalf("context = %q", b)
	}
	if _, ok := f.r.Status()["task:h1"]; ok {
		t.Fatal("task runs show up as PR statuses")
	}
}

func TestRunTaskErrors(t *testing.T) {
	for name, c := range map[string]struct {
		result string
		code   int
		want   string
	}{"no result": {"", 0, "no /out/result.json"}, "exit code": {`{}`, 3, "exited 3"}} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.start(t)
			go f.finishTask(t, 0, c.result, c.code)
			if _, err := f.r.RunTask(context.Background(), f.task("h1")); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	f := newFixture(t)
	bad := f.task("h1")
	bad.Repo = "ethyca/unknown"
	if _, err := f.r.RunTask(context.Background(), bad); err == nil {
		t.Fatal("unknown repo accepted")
	}
}

func TestRunTaskSharesSlots(t *testing.T) {
	f := newFixture(t) // room for one run
	f.start(t)
	done := make(chan error, 2)
	for _, id := range []string{"h1", "h2"} {
		go func() { _, err := f.r.RunTask(context.Background(), f.task(id)); done <- err }()
		waitFor(t, "first container", func() bool { return len(f.rt.Started()) >= 1 })
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(f.rt.Started()); n != 1 {
		t.Fatalf("%d containers started with one slot", n)
	}
	f.finishTask(t, 0, `{}`, 0)
	waitFor(t, "second task", func() bool { return len(f.rt.Started()) == 2 })
	f.finishTask(t, 1, `{}`, 0)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// A task joins the review queue: it doesn't jump a queued review that doesn't fit yet.
func TestTaskWaitsBehindQueuedReview(t *testing.T) {
	f := panelFixture(t, func(c *config.Review) { c.Repos["ethyca/b"] = config.RepoReview{Image: "img:1", Pipeline: "single"} })
	f.rt.SetMemTotal(config.GiB(4))
	f.start(t)
	f.r.Tracked(f.pr(2))
	waitFor(t, "single review", f.started(1))
	f.r.Tracked(f.tr) // the panel: 4 GiB, only 3 free
	waitFor(t, "panel queued", func() bool { f.r.mu.Lock(); defer f.r.mu.Unlock(); return len(f.r.st.Queue) == 1 })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := f.r.RunTask(ctx, f.task("h1")); done <- err }() // 1 GiB would fit, but is behind the panel
	time.Sleep(50 * time.Millisecond)
	if got := f.startedFor(); len(got) != 1 {
		t.Fatalf("started %q while the panel waits", got)
	}
	f.succeed(f.containers()[0].ID, "")
	waitFor(t, "panel reviewers", func() bool { return len(f.rt.Started()) == 5 })
	if got := f.startedFor(); slices.Contains(got, "") {
		t.Fatalf("the task started before the panel: %q", got)
	}
	cancel()
	<-done
}

func TestTaskFitsAlongside(t *testing.T) {
	f := newFixture(t)
	f.rt.SetMemTotal(config.GiB(2))
	f.start(t)
	f.r.Tracked(f.pr(2))
	waitFor(t, "review", f.started(1))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := f.r.RunTask(ctx, f.task("h1")); done <- err }()
	waitFor(t, "task beside the review", func() bool { return len(f.rt.Started()) == 2 })
	cancel()
	<-done
}

func TestCancelledTaskLeavesQueue(t *testing.T) {
	f := newFixture(t)
	f.start(t)
	f.r.Tracked(f.tr)
	waitFor(t, "review", f.started(1))
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	go func() { _, err := f.r.RunTask(ctx, f.task("h1")); done <- err }()
	waitFor(t, "task waiting", func() bool { f.r.mu.Lock(); defer f.r.mu.Unlock(); return len(f.r.tasks) == 1 })
	why := errors.New("handoff closed")
	cancel(why)
	if err := <-done; !errors.Is(err, why) {
		t.Fatalf("err = %v, want the cause", err)
	}
	f.r.Tracked(f.pr(2))
	f.succeed(f.containers()[0].ID, "")
	waitFor(t, "next review", func() bool { return len(f.rt.Started()) == 2 })
	if got := f.startedFor(); got[1] != "ethyca/b#2" {
		t.Fatalf("started %q", got)
	}
}

func TestTaskNeverFitsFails(t *testing.T) {
	f := newFixture(t)
	f.rt.SetMemTotal(config.GiB(0.5))
	f.start(t)
	_, err := f.r.RunTask(context.Background(), f.task("h1"))
	if err == nil || err.Error() != "needs 1.0 GiB of memory, Docker has 0.5 GiB (review.memory)" {
		t.Fatalf("err = %v", err)
	}
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	if len(f.r.tasks) != 0 || len(f.rt.Started()) != 0 {
		t.Fatalf("waiters %d, started %d", len(f.r.tasks), len(f.rt.Started()))
	}
}

func TestMemory(t *testing.T) {
	f := newFixture(t)
	if res, c := f.r.Memory(); res != 0 || c != 0 {
		t.Fatalf("before the runtime check: %d of %d", res, c)
	}
	f.r.checkRuntime(context.Background())
	f.r.mu.Lock()
	f.r.claimLocked("ethyca/a#9", func(error) {}, config.GiB(1))
	f.r.claimLocked("task:h1", func(error) {}, config.GiB(1))
	f.r.mu.Unlock()
	if res, c := f.r.Memory(); res != config.GiB(2) || c != config.GiB(1.5) {
		t.Errorf("memory = %d of %d, want a review and a task counted", res, c)
	}
}

func TestRunTaskGatesAgentOnSetup(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := newFixture(t, func(*config.Review) {})
		f.start(t)
		calls := 0
		task := f.task("h1")
		task.AfterSetup = func() error {
			calls++
			if fail {
				return errors.New("snapshot failed")
			}
			return nil
		}
		go func() {
			waitFor(t, "task container", func() bool { return len(f.containers()) > 0 })
			id := f.containers()[0].ID
			f.rt.Print(id, "npm install\n"+setupDone+"\n")
			if fail {
				return // the run stops the container itself
			}
			var out string
			for _, m := range f.rt.Started()[0].Mounts {
				if m.Target == "/out" {
					out = m.Source
				}
			}
			waitFor(t, "gate file", func() bool { _, err := os.Stat(filepath.Join(out, gateFile)); return err == nil })
			f.rt.Print(id, setupDone+"\n") // a second announcement is just output
			f.finishTask(t, 0, `{"summary":"ok"}`, 0)
		}()
		_, err := f.r.RunTask(context.Background(), task)
		if fail != (err != nil) || fail && !strings.Contains(err.Error(), "after setup: snapshot failed") {
			t.Fatalf("fail=%v: err = %v", fail, err)
		}
		if calls != 1 {
			t.Fatalf("fail=%v: AfterSetup called %d times", fail, calls)
		}
		script := f.rt.Started()[0].Command[2]
		if !strings.Contains(script, "until [ -e /out/"+gateFile+" ]") {
			t.Fatalf("script has no gate:\n%s", script)
		}
	}
}

func TestStatusLeavesOutRunningTasks(t *testing.T) {
	f := newFixture(t)
	f.r.mu.Lock()
	f.r.active["task:h1"] = func(error) {}
	f.r.mu.Unlock()
	if _, ok := f.r.Status()["task:h1"]; ok {
		t.Error("a running task shows up as a PR status")
	}
}
