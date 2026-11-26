package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/reneruck/sisyphus/internal/review"
)

// JudgeModel scores runs; it only reads text, so it needs no tools.
var JudgeModel = "opus"

// Verdict is judge.json in a run dir.
type Verdict struct {
	Gold []struct {
		ID    string `json:"id"`
		Match string `json:"match"` // found | partial | missed
		Quote string `json:"quote"`
	} `json:"gold"`
	Produced []struct {
		Summary string `json:"summary"`
		Label   string `json:"label"` // gold | plausible_new | false_positive | nit
		GoldID  string `json:"gold_id"`
	} `json:"produced"`
}

const verdictSchema = `{"type":"object","required":["gold","produced"],"properties":{
"gold":{"type":"array","items":{"type":"object","required":["id","match","quote"],"properties":{
  "id":{"type":"string"},"match":{"enum":["found","partial","missed"]},"quote":{"type":"string"}}}},
"produced":{"type":"array","items":{"type":"object","required":["summary","label","gold_id"],"properties":{
  "summary":{"type":"string"},"label":{"enum":["gold","plausible_new","false_positive","nit"]},"gold_id":{"type":"string"}}}}}}`

const judgePrompt = `You are scoring an automated code review against a gold standard: the findings a trusted
review of the same PR, at the same commit, raised. Judge substance, not wording or location
alone: a finding is "found" when the review identifies the same defect and why it matters,
"partial" when it points at the right spot but misses or misstates the problem, "missed"
otherwise. Quote the review's matching text (empty when missed).

Then list every distinct issue the review itself raises (summary body and inline comments)
and label it: "gold" (matches a gold finding; give its id), "false_positive" (wrong, or one
of the listed non-issues), "nit" (true but too minor to matter), or "plausible_new" (a real
issue the gold review didn't raise, as far as you can tell from the text). gold_id is empty
unless the label is "gold".

## Gold findings
%s
## Non-issues (reporting these is a false positive)
%s
## Notes
%s

## The review to score (%s)
%s
`

// Judge scores every run under out, and each of its reviewer nodes, that has no
// judge.json yet (or all, with redo), then writes out/report.md, comparing
// against the runs in baseline ("" = none).
func Judge(ctx context.Context, out string, redo bool, baseline string) error {
	dirs, err := runDirs(out)
	if err != nil {
		return err
	}
	todo := func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, "judge.json"))
		return redo || err != nil
	}
	for _, d := range dirs {
		if todo(d) {
			if err := judgeRun(ctx, d); err != nil {
				slog.Error("eval: judging", "run", d, "err", err)
			}
		}
		nodes, _ := filepath.Glob(filepath.Join(d, "nodes", "*", "out", "findings.json"))
		for _, f := range nodes {
			if nd := filepath.Dir(filepath.Dir(f)); todo(nd) {
				if err := judgeNode(ctx, d, nd); err != nil {
					slog.Error("eval: judging", "run", d, "node", filepath.Base(nd), "err", err)
				}
			}
		}
	}
	report, err := Report(out, baseline)
	if err != nil {
		return err
	}
	fmt.Print(report)
	return os.WriteFile(filepath.Join(out, "report.md"), []byte(report), 0o644)
}

func runDirs(out string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "eval.json" {
			dirs = append(dirs, filepath.Dir(p))
		}
		return err
	})
	return dirs, err
}

func readMeta(dir string) (runMeta, Case, error) {
	var m runMeta
	b, err := os.ReadFile(filepath.Join(dir, "eval.json"))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		return m, Case{}, err
	}
	c, err := loadCase(m.Case)
	if err != nil { // moved or deleted: the case as it was run
		c = m.Gold
		c.File = m.Case
	}
	return m, c, nil
}

func judgeRun(ctx context.Context, dir string) error {
	_, c, err := readMeta(dir)
	if err != nil {
		return err
	}
	rf, err := review.ReadReviewFile(dir)
	if err != nil {
		return err
	}
	if rf == nil {
		rf = &review.ReviewFile{}
	}
	reviewJSON, _ := json.MarshalIndent(rf, "", "  ")
	return judge(ctx, c, "review.json", string(reviewJSON), dir)
}

// judgeNode scores a reviewer node's findings.json, rendered as review text.
func judgeNode(ctx context.Context, run, dir string) error {
	_, c, err := readMeta(run)
	if err != nil {
		return err
	}
	f, err := review.ReadFindings(filepath.Join(dir, "out"))
	if err != nil {
		return err
	}
	return judge(ctx, c, "a reviewer's findings", findingsText(f), dir)
}

// findingsText is a reviewer's findings as a review's text: what the judge reads.
func findingsText(f *review.Findings) string {
	var b strings.Builder
	b.WriteString(f.Summary + "\n")
	for _, x := range f.Findings {
		fmt.Fprintf(&b, "\n### [%s] %s (%s:%d)\n%s\n", x.Severity, x.Title, x.Path, x.Line, x.Detail)
		if x.Evidence != "" {
			b.WriteString("Evidence: " + x.Evidence + "\n")
		}
		if x.Suggestion != "" {
			b.WriteString("Suggestion: " + x.Suggestion + "\n")
		}
	}
	return b.String()
}

// judge has the judge score text, labelled what, against c, into dir/judge.json.
func judge(ctx context.Context, c Case, what, text, dir string) error {
	gold, _ := json.MarshalIndent(c.Findings, "", "  ")
	non, _ := json.MarshalIndent(c.NonIssues, "", "  ")
	prompt := fmt.Sprintf(judgePrompt, gold, non, c.Notes, what, text)

	cmd := exec.CommandContext(ctx, "claude", "-p", "--model", JudgeModel, "--output-format", "json",
		"--json-schema", verdictSchema, "--tools", "", "--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands")
	cmd.Dir, cmd.Stdin = os.TempDir(), strings.NewReader(prompt) // no project CLAUDE.md
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("claude: %w: %s", err, stderr.String())
	}
	var res struct {
		IsError    bool            `json:"is_error"`
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return err
	}
	if res.IsError || len(res.Structured) == 0 {
		return fmt.Errorf("judge gave no verdict: %s", res.Result)
	}
	return os.WriteFile(filepath.Join(dir, "judge.json"), res.Structured, 0o644)
}

// Score is one judged run, or one node of it.
type Score struct {
	Case, Run     string
	Node          string  // the reviewer node scored; "" = the run's review (end to end)
	Resynth       string  // the nodes a resynth dropped ("" = not one); Run is the run it re-ran
	Recall        float64 // found = 1, partial = ½, weighted must 3, should 2, nice 1
	MustRecall    float64 // the same over must findings; -1 = the case has none
	FalsePos, New int
	Nits          int
	Verdict       string // the review's event
	VerdictOK     bool
	Reproduced    int // findings the review says it reproduced
	Cost          float64
	Turns         int
	Duration      time.Duration
	Leaked        []string // later commits the run's log mentions
	Ended         string   // the result line's subtype; "" = Claude never finished
	NewFindings   []string
}

var weights = map[string]float64{"must": 3, "should": 2, "nice": 1}

func score(c Case, v Verdict) (recall, must float64) {
	match := map[string]float64{}
	for _, g := range v.Gold {
		match[g.ID] = map[string]float64{"found": 1, "partial": 0.5}[g.Match]
	}
	var got, total, mGot, mTotal float64
	for _, f := range c.Findings {
		w := weights[f.Weight]
		if w == 0 {
			w = weights["should"]
		}
		got, total = got+w*match[f.ID], total+w
		if f.Weight == "must" {
			mGot, mTotal = mGot+match[f.ID], mTotal+1
		}
	}
	recall, must = 1, -1
	if total > 0 {
		recall = got / total
	}
	if mTotal > 0 {
		must = mGot / mTotal
	}
	return recall, must
}

// judged fills in s from the verdict in dir/judge.json.
func (s *Score) judged(c Case, dir string) error {
	var v Verdict
	b, err := os.ReadFile(filepath.Join(dir, "judge.json"))
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err != nil {
		return fmt.Errorf("not judged: %w", err)
	}
	s.Recall, s.MustRecall = score(c, v)
	for _, p := range v.Produced {
		switch p.Label {
		case "false_positive":
			s.FalsePos++
		case "plausible_new":
			s.New++
			s.NewFindings = append(s.NewFindings, p.Summary)
		case "nit":
			s.Nits++
		}
	}
	return nil
}

// scoreRun scores a run end to end, then each of its judged nodes. A pipeline
// run's usage comes from its run.json (Codex logs carry no cost), its leaks
// from every node's log.
func scoreRun(dir string) ([]Score, error) {
	m, c, err := readMeta(dir)
	if err != nil {
		return nil, err
	}
	s := Score{Case: filepath.Base(c.File), Run: filepath.Base(dir)}
	if v, ok := strings.CutPrefix(s.Run, "resynth-"); ok {
		s.Run, s.Resynth = filepath.Base(filepath.Dir(dir)), v
	}
	var run review.Run
	if b, err := os.ReadFile(filepath.Join(dir, "run.json")); err == nil {
		_ = json.Unmarshal(b, &run) // ponytail: unreadable = no node usage; the scores still stand
	}
	if err := s.judged(c, dir); err != nil && run.Status != review.Failed {
		return []Score{s}, err
	} else if err != nil { // a failed run scores nothing, rather than dropping out of its variant's mean
		s.Recall, s.MustRecall = score(c, Verdict{})
	}
	if rf, _ := review.ReadReviewFile(dir); rf != nil {
		s.Verdict = rf.Event
		text := rf.Body
		for _, cm := range rf.Comments {
			text += "\n" + cm.Body
		}
		text = strings.ToLower(text)
		s.Reproduced = strings.Count(text, "reproduced") - strings.Count(text, "not reproduced")
	}
	s.VerdictOK = s.Verdict == c.Verdict
	s.Ended, s.Cost, s.Turns, s.Duration, s.Leaked = readLog(filepath.Join(dir, "log"), m.Leaks)
	if !run.Started.IsZero() && !run.Finished.IsZero() { // wall clock, single or pipeline; else the agent's own time
		s.Duration = run.Finished.Sub(run.Started)
	}
	if len(run.Nodes) > 0 {
		s.Ended, s.Cost, s.Turns = "", 0, 0
		if run.Claude != nil {
			s.Ended = run.Claude.Subtype
		}
		for _, n := range run.Nodes {
			s.Cost += n.CostUSD
			if n.Result != nil {
				s.Turns += n.Result.NumTurns
			}
		}
	}
	scores := []Score{s}
	nodes, _ := filepath.Glob(filepath.Join(dir, "nodes", "*"))
	for _, nd := range nodes {
		_, _, _, _, leaked := readLog(filepath.Join(nd, "log"), m.Leaks)
		scores[0].Leaked = append(scores[0].Leaked, leaked...)
		ns := Score{Case: s.Case, Run: s.Run, Resynth: s.Resynth, Node: filepath.Base(nd), Leaked: leaked}
		if ns.judged(c, nd) != nil {
			continue
		}
		if i := slices.IndexFunc(run.Nodes, func(n review.NodeRun) bool { return n.ID == ns.Node }); i >= 0 {
			n := run.Nodes[i]
			ns.Cost = n.CostUSD
			if n.Result != nil {
				ns.Ended, ns.Turns = n.Result.Subtype, n.Result.NumTurns
			}
			if !n.Finished.IsZero() {
				ns.Duration = n.Finished.Sub(n.Started)
			}
		}
		scores = append(scores, ns)
	}
	slices.Sort(scores[0].Leaked)
	scores[0].Leaked = slices.Compact(scores[0].Leaked)
	return scores, nil
}

// readLog takes the result line's usage from a run's log and the leaked
// commits it mentions anywhere (tool output included).
func readLog(file string, leaks []string) (ended string, cost float64, turns int, d time.Duration, leaked []string) {
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	found := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		line := sc.Text()
		for _, l := range leaks {
			if len(l) >= 10 && strings.Contains(line, l[:10]) {
				found[l[:10]] = true
			}
		}
		if r := review.ParseResult(line); r != nil {
			ended, cost, turns, d = r.Subtype, r.CostUSD, r.NumTurns, time.Duration(r.Duration)*time.Millisecond
		}
	}
	for l := range found {
		leaked = append(leaked, l)
	}
	slices.Sort(leaked)
	return
}

// scoreAll scores every run under out: end to end, its nodes', resynths'.
func scoreAll(out string) (end, nodes, resynths []Score, notScored string, err error) {
	dirs, err := runDirs(out)
	if err != nil {
		return nil, nil, nil, "", err
	}
	var sb strings.Builder
	for _, d := range dirs {
		ss, err := scoreRun(d)
		if err != nil {
			fmt.Fprintf(&sb, "- %s: %v\n", d, err)
			continue
		}
		for _, s := range ss {
			switch {
			case s.Node != "":
				nodes = append(nodes, s)
			case s.Resynth != "":
				resynths = append(resynths, s)
			default:
				end = append(end, s)
			}
		}
	}
	for _, ss := range [][]Score{end, nodes, resynths} {
		slices.SortFunc(ss, func(a, b Score) int {
			return strings.Compare(a.Case+a.Run+a.Resynth+a.Node, b.Case+b.Run+b.Resynth+b.Node)
		})
	}
	return end, nodes, resynths, sb.String(), nil
}

func fmtMust(m float64) string {
	if m < 0 {
		return "–"
	}
	return fmt.Sprintf("%.2f", m)
}

// Report is a markdown table of every judged run under out, by case; then
// tables per node and per resynth, and each variant against the runs in
// baseline ("" = none).
func Report(out, baseline string) (string, error) {
	scores, nodes, resynths, notScored, err := scoreAll(out)
	if err != nil {
		return "", err
	}
	var table strings.Builder
	fmt.Fprintf(&table, "# Eval %s\n\n", out)
	table.WriteString("| case | run | recall | must | false pos | new | verdict | reproduced | cost | turns | min | ended | leaked |\n")
	table.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range scores {
		ok := "✗"
		if s.VerdictOK {
			ok = "✓"
		}
		fmt.Fprintf(&table, "| %s | %s | %.2f | %s | %d | %d | %s %s | %d | $%.2f | %d | %.0f | %s | %s |\n",
			s.Case, s.Run, s.Recall, fmtMust(s.MustRecall), s.FalsePos, s.New, ok, s.Verdict, s.Reproduced, s.Cost, s.Turns,
			s.Duration.Minutes(), s.Ended, strings.Join(s.Leaked, " "))
	}
	byCase := map[string][]Score{}
	for _, s := range scores {
		byCase[s.Case] = append(byCase[s.Case], s)
	}
	table.WriteString("\n## Mean per case\n\n| case | runs | recall | false pos | verdict ok | cost | min |\n|---|---|---|---|---|---|---|\n")
	for _, name := range slices.Sorted(maps.Keys(byCase)) {
		ss := byCase[name]
		var r, fp, ok, cost, min float64
		for _, s := range ss {
			r, fp, cost, min = r+s.Recall, fp+float64(s.FalsePos), cost+s.Cost, min+s.Duration.Minutes()
			if s.VerdictOK {
				ok++
			}
		}
		n := float64(len(ss))
		fmt.Fprintf(&table, "| %s | %d | %.2f | %.1f | %.0f/%d | $%.2f | %.0f |\n", name, len(ss), r/n, fp/n, ok, len(ss), cost/n, min/n)
	}
	table.WriteString("\n## Plausible new findings (label them in the case: findings or non_issues)\n\n")
	for _, s := range scores {
		for _, f := range s.NewFindings {
			fmt.Fprintf(&table, "- %s %s: %s\n", s.Case, s.Run, f)
		}
	}

	if len(nodes) > 0 {
		table.WriteString("\n## Per node\n\n| case | run | node | recall | must | false pos | new | cost | turns | min | ended | leaked |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		byNode := map[string][]Score{}
		for _, s := range nodes {
			fmt.Fprintf(&table, "| %s | %s | %s | %.2f | %s | %d | %d | $%.2f | %d | %.0f | %s | %s |\n", s.Case, s.Run, s.Node,
				s.Recall, fmtMust(s.MustRecall), s.FalsePos, s.New, s.Cost, s.Turns, s.Duration.Minutes(), s.Ended, strings.Join(s.Leaked, " "))
			byNode[s.Node] = append(byNode[s.Node], s)
		}
		table.WriteString("\n| node | runs | recall | must | FP/run | cost/run |\n|---|---|---|---|---|---|\n")
		for _, id := range slices.Sorted(maps.Keys(byNode)) {
			m := mean(byNode[id], nil)
			fmt.Fprintf(&table, "| %s | %d | %.2f | %s | %.1f | $%.2f |\n", id, m.runs, m.recall, fmtMust(m.must), m.fp, m.cost)
		}
	}
	byDrop := map[string][]Score{}
	if len(resynths) > 0 {
		table.WriteString("\n## Resynth (the review node re-run without the dropped nodes; cost: the kept nodes' plus the new review's)\n\n" +
			"| case | run | dropped | recall | must | false pos | new | cost | ended |\n|---|---|---|---|---|---|---|---|---|\n")
		for _, s := range resynths {
			fmt.Fprintf(&table, "| %s | %s | %s | %.2f | %s | %d | %d | $%.2f | %s |\n", s.Case, s.Run, s.Resynth,
				s.Recall, fmtMust(s.MustRecall), s.FalsePos, s.New, s.Cost, s.Ended)
			byDrop[s.Resynth] = append(byDrop[s.Resynth], s)
		}
	}

	var base []Score
	if baseline != "" {
		fmt.Fprintf(&table, "\n## Against the baseline (%s)\n\nadopt: must-recall +0.15 or more, FP/run no higher, cost/run at most 4× the baseline's; "+
			"each side is the mean per case, over the cases both scored.\n\n", baseline)
		var err error
		if base, err = baselineScores(baseline); err != nil {
			fmt.Fprintf(&table, "No comparison: %v\n\n", err)
		}
	} else {
		table.WriteString("\n## Variants\n\n")
	}
	table.WriteString("| variant | runs | recall | must | FP/run | nits/run | new/run | cost/run | min/run | Δrecall/Δcost | adopt |\n" +
		"|---|---|---|---|---|---|---|---|---|---|---|\n")
	row := func(name string, ss []Score) {
		delta, adopt := "–", "–"
		m := mean(ss, nil)
		if base != nil && name != "baseline" {
			shared, missing := sharedCases(ss, base)
			m = mean(ss, shared)
			b := mean(base, shared)
			if d := m.cost - b.cost; d > 0 {
				delta = fmt.Sprintf("%.2f", (m.recall-b.recall)/d)
			}
			adopt = verdictFor(m, b)
			if missing != "" {
				adopt += "; not in both: " + missing
			}
		}
		fmt.Fprintf(&table, "| %s | %d | %.2f | %s | %.1f | %.1f | %.1f | $%.2f | %.0f | %s | %s |\n",
			name, m.runs, m.recall, fmtMust(m.must), m.fp, m.nits, m.new, m.cost, m.min, delta, adopt)
	}
	if base != nil {
		row("baseline", base)
	}
	if len(scores) > 0 {
		row("end-to-end", scores)
	}
	for _, d := range slices.Sorted(maps.Keys(byDrop)) {
		row("resynth "+d, byDrop[d])
	}
	if notScored != "" {
		table.WriteString("\n## Not scored\n\n" + notScored)
	}
	return table.String(), nil
}

// CheckBaseline says why dir can't be a baseline: it has no judged runs.
func CheckBaseline(dir string) error {
	_, err := baselineScores(dir)
	return err
}

func baselineScores(dir string) ([]Score, error) {
	b, _, _, _, err := scoreAll(dir)
	if err == nil && len(b) == 0 {
		err = errors.New("no judged runs")
	}
	if err != nil {
		return nil, fmt.Errorf("baseline %s: %w", dir, err)
	}
	return b, nil
}

// sharedCases are the cases both a and b scored, and those only one did.
func sharedCases(a, b []Score) (shared map[string]bool, missing string) {
	in := func(ss []Score) map[string]bool {
		m := map[string]bool{}
		for _, s := range ss {
			m[s.Case] = true
		}
		return m
	}
	ia, ib := in(a), in(b)
	shared = map[string]bool{}
	var only []string
	for c := range ia {
		if ib[c] {
			shared[c] = true
		} else {
			only = append(only, c)
		}
	}
	for c := range ib {
		if !ia[c] {
			only = append(only, c)
		}
	}
	slices.Sort(only)
	return shared, strings.Join(only, " ")
}

// verdictFor is the adoption verdict for m against the baseline b.
func verdictFor(m, b summary) string {
	switch {
	case m.must < 0 || b.must < 0:
		return "n/a: no must findings"
	case m.must-b.must < 0.15-1e-9 || m.fp > b.fp+1e-9:
		return "FAIL"
	case b.cost <= 0:
		return "n/a: baseline cost unknown"
	case m.cost > 4*b.cost+1e-9:
		return "FAIL"
	}
	return "PASS"
}

// summary is a variant's mean per case, averaged over its cases.
type summary struct {
	runs                                   int
	recall, must, fp, nits, new, cost, min float64 // must -1 = no case had must findings
}

// mean is the mean over the cases in only (nil = all) of ss's mean per case,
// so a case with more scored runs doesn't weigh more.
func mean(ss []Score, only map[string]bool) summary {
	byCase := map[string][]Score{}
	for _, s := range ss {
		if only == nil || only[s.Case] {
			byCase[s.Case] = append(byCase[s.Case], s)
		}
	}
	m := summary{must: -1}
	musts := 0
	for _, cs := range byCase {
		var c summary
		cm, cmn := 0.0, 0
		for _, s := range cs {
			c.recall, c.fp, c.nits, c.new, c.cost = c.recall+s.Recall, c.fp+float64(s.FalsePos), c.nits+float64(s.Nits), c.new+float64(s.New), c.cost+s.Cost
			c.min += s.Duration.Minutes()
			if s.MustRecall >= 0 {
				cm, cmn = cm+s.MustRecall, cmn+1
			}
		}
		n := float64(len(cs))
		m.runs += len(cs)
		m.recall, m.fp, m.nits, m.new, m.cost, m.min = m.recall+c.recall/n, m.fp+c.fp/n, m.nits+c.nits/n, m.new+c.new/n, m.cost+c.cost/n, m.min+c.min/n
		if cmn > 0 {
			m.must, musts = max(m.must, 0)+cm/float64(cmn), musts+1
		}
	}
	if n := float64(len(byCase)); n > 0 {
		m.recall, m.fp, m.nits, m.new, m.cost, m.min = m.recall/n, m.fp/n, m.nits/n, m.new/n, m.cost/n, m.min/n
	}
	if musts > 0 {
		m.must /= float64(musts)
	}
	return m
}
