package eval

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/reneruck/sisyphus/internal/review"
	"github.com/reneruck/sisyphus/internal/tracker"
)

func TestFilterDiscussion(t *testing.T) {
	cutoff := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	comments := `[{"id":1,"created_at":"2026-06-01T11:59:59Z"},{"id":2,"created_at":"2026-06-01T12:00:00Z"},
		{"id":3,"submitted_at":"2026-05-01T00:00:00Z"},{"id":4,"submitted_at":"2026-07-01T00:00:00Z"}]`
	b, err := filterDiscussion("reviews.json", []byte(comments), cutoff, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var kept []struct{ ID int }
	json.Unmarshal(b, &kept)
	if len(kept) != 2 || kept[0].ID != 1 || kept[1].ID != 3 {
		t.Errorf("kept %s; want ids 1 and 3 (the gold review itself, at the cutoff, is hidden)", b)
	}

	pr := `{"number":7,"title":"T","body":"B","state":"closed","merged":true,"merge_commit_sha":"m3rge",
		"head":{"ref":"feat","sha":"final"},"base":{"ref":"dev","sha":"newbase"}}`
	b, err = filterDiscussion("pr.json", []byte(pr), cutoff, "old", "fork")
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"m3rge", "final", "newbase", "merged", "closed"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("pr.json keeps %q:\n%s", leak, b)
		}
	}
	for _, want := range []string{`"sha": "old"`, `"sha": "fork"`, `"ref": "feat"`, `"body": "B"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("pr.json lacks %s:\n%s", want, b)
		}
	}
}

func TestScore(t *testing.T) {
	c := Case{Findings: []Finding{{ID: "a", Weight: "must"}, {ID: "b", Weight: "nice"}, {ID: "c"}}}
	var v Verdict
	json.Unmarshal([]byte(`{"gold":[{"id":"a","match":"partial"},{"id":"b","match":"found"},{"id":"c","match":"missed"}]}`), &v)
	recall, must := score(c, v)
	if want := (3*0.5 + 1) / 6; recall != want || must != 0.5 {
		t.Errorf("score = %v, %v; want %v, 0.5", recall, must, want)
	}
	if _, must := score(Case{Findings: []Finding{{ID: "x", Weight: "nice"}}}, v); must != -1 {
		t.Errorf("no must findings: must = %v, want -1", must)
	}
}

func TestReadLog(t *testing.T) {
	f := filepath.Join(t.TempDir(), "log")
	os.WriteFile(f, []byte(`── setup ──
{"type":"user","message":{"content":[{"type":"tool_result","content":"abcdef0123456789 fix the thing"}]}}
{"subtype":"success","total_cost_usd":1.5,"num_turns":40,"type":"result","duration_ms":120000}
`), 0o644)
	ended, cost, turns, d, leaked := readLog(f, []string{"abcdef0123456789aaaa", "ffffffffffffffff"})
	if ended != "success" || cost != 1.5 || turns != 40 || d != 2*time.Minute {
		t.Errorf("usage = %s %v %d %v", ended, cost, turns, d)
	}
	if len(leaked) != 1 || leaked[0] != "abcdef0123" {
		t.Errorf("leaked = %v", leaked)
	}
	os.WriteFile(f, []byte(`{"type":"turn.completed","usage":{"input_tokens":1}}`+"\n"), 0o644)
	if ended, _, _, _, _ := readLog(f, nil); ended != "success" {
		t.Errorf("codex run ended = %q, want success", ended)
	}
}

// writeRun makes a judged run dir under out: eval.json for case c, the
// end-to-end verdict (gold "a" found or not), and files (path -> body).
func writeRun(t *testing.T, dir string, found bool, files map[string]string) {
	t.Helper()
	writeCaseRun(t, dir, "c1.json", found, files)
}

func writeCaseRun(t *testing.T, dir, caseName string, found bool, files map[string]string) {
	t.Helper()
	c := Case{File: "/gone/" + caseName, Verdict: "COMMENT", Findings: []Finding{{ID: "a", Weight: "must"}}}
	meta, _ := json.Marshal(runMeta{Case: c.File, Gold: c, Leaks: []string{"abcdef0123456789aaaa"}})
	all := map[string]string{"eval.json": string(meta), "judge.json": verdict(found)}
	for k, v := range files {
		all[k] = v
		if v == "" {
			delete(all, k)
		}
	}
	for name, body := range all {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func verdict(found bool) string {
	match := "missed"
	if found {
		match = "found"
	}
	return `{"gold":[{"id":"a","match":"` + match + `","quote":""}],"produced":[{"summary":"x","label":"false_positive","gold_id":""},{"summary":"y","label":"nit","gold_id":""}]}`
}

func TestScorePerNode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "eval-x-r1")
	writeRun(t, dir, true, map[string]string{
		"nodes/claude-adv/judge.json": verdict(false),
		"run.json":                    `{"nodes":[{"id":"claude-adv","cost_usd":1.5},{"id":"synth","cost_usd":0.5}]}`,
	})
	ss, err := scoreRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Node != "" || ss[0].Recall != 1 || ss[0].Cost != 2 {
		t.Fatalf("scores = %+v", ss)
	}
	if n := ss[1]; n.Node != "claude-adv" || n.Recall != 0 || n.FalsePos != 1 || n.Cost != 1.5 {
		t.Errorf("node score = %+v", n)
	}
}

func TestMinutesAreWallClock(t *testing.T) {
	times := `"started":"2026-11-26T10:00:00Z","finished":"2026-11-26T10:05:00Z"`
	single := filepath.Join(t.TempDir(), "eval-x-r1")
	writeRun(t, single, true, map[string]string{
		"log":      `{"subtype":"success","total_cost_usd":1,"num_turns":4,"type":"result","duration_ms":120000}` + "\n",
		"run.json": `{` + times + `}`,
	})
	pipeline := filepath.Join(t.TempDir(), "eval-x-r1")
	writeRun(t, pipeline, true, map[string]string{"run.json": `{` + times + `,"nodes":[{"id":"r","cost_usd":1}]}`})
	for name, dir := range map[string]string{"single": single, "pipeline": pipeline} {
		ss, err := scoreRun(dir)
		if err != nil {
			t.Fatal(err)
		}
		if ss[0].Duration != 5*time.Minute {
			t.Errorf("%s: duration = %v, want 5m (start to finish)", name, ss[0].Duration)
		}
	}
}

func TestFindingsAsReviewText(t *testing.T) {
	text := findingsText(&review.Findings{Summary: "overall", Findings: []review.Finding{
		{Title: "Nil map write", Path: "a/b.go", Line: 12, Detail: "m is nil when x"},
		{Title: "Off by one", Path: "c.go", Line: 3, Detail: "loop runs once too often"},
	}})
	for _, want := range []string{"overall", "Nil map write", "a/b.go:12", "m is nil when x", "Off by one", "c.go:3", "loop runs once too often"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

func TestLeakAcrossNodes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "eval-x-r1")
	writeRun(t, dir, true, map[string]string{
		"log":                    "── sisyphus: codex-normal started\n",
		"nodes/codex-normal/log": `{"type":"item.completed","item":{"text":"see abcdef0123456789 upstream"}}` + "\n",
	})
	ss, err := scoreRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ss[0].Leaked, []string{"abcdef0123"}) {
		t.Errorf("leaked = %v", ss[0].Leaked)
	}
}

func TestReportTables(t *testing.T) {
	out, base := t.TempDir(), t.TempDir()
	run := filepath.Join(out, "runs", "o", "r", "1", "eval-x-r1")
	writeRun(t, run, true, map[string]string{
		"run.json":                    `{"pipeline":"panel","nodes":[{"id":"claude-adv","cost_usd":1},{"id":"codex-adv","cost_usd":1},{"id":"synth","cost_usd":1}]}`,
		"nodes/claude-adv/judge.json": verdict(true),
	})
	writeRun(t, filepath.Join(run, "resynth-codex-adv"), false, map[string]string{
		"run.json": `{"pipeline":"panel","nodes":[{"id":"claude-adv","cost_usd":1},{"id":"synth","cost_usd":0.5}]}`,
	})
	writeRun(t, filepath.Join(base, "runs", "o", "r", "1", "eval-x-r1"), false, map[string]string{
		"log": `{"type":"result","subtype":"success","total_cost_usd":1,"num_turns":3,"duration_ms":1000}` + "\n",
	})
	report, err := Report(out, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| case | run | recall |", "## Per node", "| claude-adv |", "## Resynth", "| codex-adv |", "## Against the baseline",
		"| variant | runs | recall | must | FP/run | nits/run | new/run | cost/run | min/run | Δrecall/Δcost | adopt |"} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	line := func(prefix string) string {
		for _, l := range strings.Split(report, "\n") {
			if strings.HasPrefix(l, prefix) {
				return l
			}
		}
		t.Fatalf("no line %q in:\n%s", prefix, report)
		return ""
	}
	if l := line("| baseline |"); !strings.Contains(l, "$1.00") {
		t.Errorf("baseline: %s", l)
	}
	// must 0 → 1, FP 1 → 1, cost $1 → $3: adopt.
	if l := line("| end-to-end |"); !strings.Contains(l, "| 1.00 | 1.00 | 1.0 | 1.0 | 0.0 | $3.00 | 0 | 0.50 | PASS |") {
		t.Errorf("end-to-end: %s", l)
	}
	if l := line("| resynth codex-adv |"); !strings.HasSuffix(l, "FAIL |") {
		t.Errorf("resynth: %s", l)
	}
	if strings.Contains(strings.Split(report, "## Mean per case")[0], "resynth") {
		t.Errorf("resynth runs in the end-to-end table:\n%s", report)
	}
}

func TestRunnerWaitsBudget(t *testing.T) {
	out := t.TempDir()
	resets := time.Now().Add(1500 * time.Millisecond).UTC().Format(time.RFC3339Nano)
	os.WriteFile(filepath.Join(out, "reviews.json"), []byte(`{"queue":[],"runs":{"o/r#9":[{"id":"x","usage":[{"resets_at":"`+resets+`","first":0.1,"last":0.2}]}]}}`), 0o644)
	rt := &container.Fake{}
	rt.OnStart = func(_ context.Context, id string) error { rt.Finish(id, 0, ""); return nil }
	cfg := config.Config{Review: config.Review{FiveHourPct: 5, MaxTurns: 1, Agent: config.Agent{Vendor: "claude", Model: "opus"},
		Repos: map[string]config.RepoReview{"o/r": {Image: "img:1"}}}}
	e := Runner{Cfg: cfg, RT: rt, Out: out}
	rev, err := review.New(cfg.Review, rt, &tracker.Locks{}, out)
	if err != nil {
		t.Fatal(err)
	}
	_, clone := gittest.Setup(t)
	tr := tracker.Tracked{PRRef: github.PRRef{Repo: "o/r", Number: 1}, HeadSHA: gittest.Git(t, clone, "rev-parse", "HEAD"), Worktree: clone}
	done := make(chan error, 1)
	go func() {
		done <- e.runOnce(context.Background(), rev, review.Job{PR: tr, Reason: review.ReasonNew, Base: "b"}, "eval-1", Case{File: "c.json"}, nil)
	}()
	time.Sleep(500 * time.Millisecond)
	if n := len(rt.Started()); n != 0 {
		t.Fatalf("started %d containers over budget", n)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never ran after the window reset")
	}
	if n := len(rt.Started()); n != 1 {
		t.Fatalf("started %d", n)
	}
}

// Both sides of the verdict are means over the cases both scored: a failed run
// on a hard case counts as nothing found rather than leaving the variant's
// mean, and a case only one side has is named, not averaged in.
func TestAdoptionOverSharedCases(t *testing.T) {
	out, base := t.TempDir(), t.TempDir()
	cost := `{"type":"result","subtype":"success","total_cost_usd":1}` + "\n"
	writeCaseRun(t, filepath.Join(base, "easy", "r1"), "easy.json", true, map[string]string{"log": cost})
	writeCaseRun(t, filepath.Join(base, "hard", "r1"), "hard.json", false, map[string]string{"log": cost})
	writeCaseRun(t, filepath.Join(out, "easy", "r1"), "easy.json", true, map[string]string{"log": cost})
	writeCaseRun(t, filepath.Join(out, "hard", "r1"), "hard.json", false, map[string]string{"judge.json": "", "run.json": `{"status":"failed"}`})
	writeCaseRun(t, filepath.Join(out, "extra", "r1"), "extra.json", true, map[string]string{"log": cost})
	report, err := Report(out, base)
	if err != nil {
		t.Fatal(err)
	}
	var l string
	for _, x := range strings.Split(report, "\n") {
		if strings.HasPrefix(x, "| end-to-end |") {
			l = x
		}
	}
	// Over easy and hard: must 0.5 against 0.5. Dropping the failed run (or
	// counting extra) would make it 1.0: a PASS.
	if !strings.Contains(l, "| 0.50 |") || !strings.Contains(l, "FAIL; not in both: extra.json |") {
		t.Errorf("end-to-end: %s\n%s", l, report)
	}
	if strings.Contains(report, "hard.json: not judged") {
		t.Errorf("failed run left out:\n%s", report)
	}
}

func TestBaselineProblems(t *testing.T) {
	out := t.TempDir()
	writeRun(t, filepath.Join(out, "r1"), true, map[string]string{"log": `{"type":"result","subtype":"success","total_cost_usd":1}` + "\n"})
	if err := CheckBaseline(t.TempDir()); err == nil {
		t.Error("an empty baseline passes the check")
	}
	report, err := Report(out, filepath.Join(out, "nope"))
	if err != nil || !strings.Contains(report, "No comparison: baseline") || !strings.Contains(report, "| end-to-end |") {
		t.Errorf("report with a bad baseline (err %v):\n%s", err, report)
	}
	free := t.TempDir()
	writeRun(t, filepath.Join(free, "r1"), false, nil) // no cost in its log
	report, _ = Report(out, free)
	if !strings.Contains(report, "n/a: baseline cost unknown") {
		t.Errorf("baseline cost 0:\n%s", report)
	}
}

// Bad arguments fail before anything runs.
func TestFailsEarly(t *testing.T) {
	rt := &container.Fake{}
	err := Runner{RT: rt, Out: t.TempDir(), Baseline: t.TempDir()}.Run(context.Background(), []Case{{PR: "o/r#1"}})
	if err == nil || !strings.Contains(err.Error(), "baseline") || len(rt.Started()) != 0 {
		t.Errorf("empty baseline: %v", err)
	}
	if err := Resynth(context.Background(), rt, config.Config{}, t.TempDir(), []string{""}); !errors.Is(err, ErrResynthArgs) {
		t.Errorf("no -drop: %v", err)
	}
}
