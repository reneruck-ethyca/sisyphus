package review

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reneruck/sisyphus/internal/config"
	"github.com/reneruck/sisyphus/internal/jsonfile"
	"github.com/reneruck/sisyphus/internal/tracker"
)

func gibF(f float64) int64 { return int64(f * (1 << 30)) }

func TestSizeReport(t *testing.T) {
	dir := t.TempDir()
	run := func(repo string, m *MemPeak) Run {
		return Run{Job: Job{PR: tracker.Tracked{Repo: repo}, Agent: config.Agent{Vendor: "claude"}}, Mem: m}
	}
	st := store{Runs: map[string][]Run{"a#1": {
		run("ethyca/a", &MemPeak{Agent: gibF(1.0)}),
		run("ethyca/a", &MemPeak{Agent: gibF(1.2)}),
		run("ethyca/a", &MemPeak{Agent: gibF(3.1), Stack: gibF(4.2)}),
		run("ethyca/a", nil),
	}}}
	if err := jsonfile.Save(filepath.Join(dir, "reviews.json"), st); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := SizeReport(dir, &b); err != nil {
		t.Fatal(err)
	}
	var agent, stack string
	for _, l := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(l, "agent claude") {
			agent = strings.Join(strings.Fields(l), " ")
		}
		if strings.HasPrefix(l, "stack ethyca/a") {
			stack = strings.Join(strings.Fields(l), " ")
		}
	}
	if agent != "agent claude 3 1.2 3.1 3.1 3.5" {
		t.Errorf("agent line = %q\n%s", agent, b.String())
	}
	if stack != "stack ethyca/a 1 4.2 4.2 4.2 4.5" {
		t.Errorf("stack line = %q", stack)
	}
}

func TestSizeReportEmpty(t *testing.T) {
	var b bytes.Buffer
	if err := SizeReport(t.TempDir(), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "no memory recorded yet") {
		t.Errorf("got %q", b.String())
	}
}
