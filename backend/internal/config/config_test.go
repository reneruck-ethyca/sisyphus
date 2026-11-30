package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join(home, "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Org != "ethyca" || cfg.Interval.Duration != 10*time.Minute || cfg.HookTimeout.Duration != 30*time.Minute {
		t.Errorf("bad defaults: %+v", cfg)
	}
	if cfg.ReposRoot != home+"/Dev" || cfg.StateFile != home+"/.local/state/sisyphus/state.json" {
		t.Errorf("bad paths: %+v", cfg)
	}
	if cfg.IncludeDrafts || cfg.User != "" {
		t.Errorf("bad defaults: %+v", cfg)
	}
	r := cfg.Review
	if r.Disabled || !r.Post || r.Agent != (Agent{Vendor: "claude", Model: "opus", Effort: "medium"}) || r.MaxTurns != 200 || r.MaxConcurrent != 2 || !r.Cleanup || r.Timeout.Duration != 60*time.Minute ||
		r.EnvFile != home+"/.config/sisyphus/review.env" {
		t.Errorf("bad review defaults: %+v", r)
	}
	if fp := r.Repos["ethyca/fidesplus"]; fp.Image == "" || fp.Workdir != "/fidesplus" || fp.Setup == "" || len(fp.Cache) == 0 ||
		fp.EnvFile != home+"/Dev/fidesplus/.devcontainer/devcontainer.env" {
		t.Errorf("bad fidesplus defaults: %+v", fp)
	}
	if fp := r.Repos["ethyca/fidesplus"].Notes; !strings.Contains(fp, "next dev -p 3000") {
		t.Errorf("UI start notes missing: fidesplus %q", fp)
	}
	if qa := r.Repos["ethyca/fides-qa"]; qa.Workdir != "/fides-qa" || qa.Stack != nil || qa.Notes == "" ||
		qa.Related == nil || qa.Related.Clone != home+"/Dev/fidesplus" || qa.Related.Target != "/fidesplus" {
		t.Errorf("bad fides-qa defaults: %+v", qa)
	}
}

func TestLoadConfigReview(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p := filepath.Join(home, "c.json")
	os.WriteFile(p, []byte(`{"review": {"agent": {"vendor": "claude", "model": "sonnet", "effort": "high"}, "cleanup": false, "env_file": "~/.sisyphus.env",
		"repos": {"ethyca/fides": {"image": "me/fides-reviewer:1", "prompt_file": "~/fides.md"}}}}`), 0o644)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Review
	if r.Agent != (Agent{Vendor: "claude", Model: "sonnet", Effort: "high"}) || r.Cleanup || r.MaxConcurrent != 2 || r.EnvFile != home+"/.sisyphus.env" {
		t.Errorf("review = %+v", r)
	}
	if r.Repos["ethyca/fides"].PromptFile != home+"/fides.md" || r.Repos["ethyca/fidesplus"].Image == "" {
		t.Errorf("repos = %+v (added repos merge with the defaults)", r.Repos)
	}
	for _, bad := range []string{
		`{"review": {"repos": {"x/y": {"image": ""}}}}`,
		`{"review": {"repos": {"x/y": {"image": "i", "cache": ["../outside"]}}}}`,
		`{"review": {"repos": {"x/y": {"image": "i", "workdir": "relative"}}}}`,
		`{"review": {"plugins_volume": "/Users/me"}}`, // a bind mount of the host, not a volume
	} {
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := Load(p); err == nil {
			t.Errorf("%s should be rejected", bad)
		}
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p := filepath.Join(home, "c.json")
	os.WriteFile(p, []byte(`{"interval":"2m","repos_root":"~/src","include_drafts":true,"hooks":{"on_conflict":"echo hi"}}`), 0o644)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval.Duration != 2*time.Minute || cfg.ReposRoot != home+"/src" || !cfg.IncludeDrafts ||
		cfg.Hooks["on_conflict"] != "echo hi" || cfg.Org != "ethyca" {
		t.Errorf("bad overrides: %+v", cfg)
	}
}

func TestLoadConfigBadDurations(t *testing.T) {
	for _, c := range []string{`{"interval":"soon"}`, `{"interval":"0s"}`, `{"hook_timeout":"0s"}`, `{"hook_timeout":"-1m"}`} {
		p := filepath.Join(t.TempDir(), "c.json")
		os.WriteFile(p, []byte(c), 0o644)
		if _, err := Load(p); err == nil {
			t.Errorf("%s: want error", c)
		}
	}
}

func TestSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p := filepath.Join(home, "c.json")
	os.WriteFile(p, []byte(`{"org": "acme", "hooks": {"on_conflict": "echo hi"},
		"review": {"agent": {"vendor": "claude", "model": "sonnet", "effort": "medium"}, "repos": {"x/y": {"image": "i"}}}}`), 0o644)
	value := func(fs []Field, key string) any {
		for _, f := range fs {
			if f.Key == key {
				return f.Value
			}
		}
		t.Fatalf("no field %s", key)
		return nil
	}
	fs, err := Settings(p)
	if err != nil {
		t.Fatal(err)
	}
	if value(fs, "org") != "acme" || value(fs, "interval") != "10m" || value(fs, "review.timeout") != "1h" || value(fs, "hook_timeout") != "30m" || value(fs, "review.agent.model") != "sonnet" ||
		value(fs, "review.max_turns") != 200.0 || value(fs, "review.post") != true {
		t.Fatalf("settings = %+v", fs)
	}

	if err := SaveSettings(p, map[string]any{"interval": "5m", "review.max_turns": 7, "include_drafts": true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval.Duration != 5*time.Minute || cfg.Review.MaxTurns != 7 || !cfg.IncludeDrafts ||
		cfg.Org != "acme" || cfg.Review.Agent.Model != "sonnet" || cfg.Hooks["on_conflict"] != "echo hi" || cfg.Review.Repos["x/y"].Image != "i" {
		t.Fatalf("saved config = %+v (the rest of the file must survive)", cfg)
	}

	before, _ := os.ReadFile(p)
	for _, bad := range []map[string]any{
		{"interval": "soon"},
		{"review.five_hour_percent": 101},
		{"review.max_turns": "many"},
		{"state_file": "/elsewhere"},
		// Paths mounted into or copied for review containers are file-only.
		{"review.plugins_volume": "/Users/me"}, {"review.codex_home": "/Users/me"}, {"review.env_file": "/etc/passwd"}, {"review.claude_settings": "/x"},
	} {
		if err := SaveSettings(p, bad); err == nil {
			t.Errorf("%v should be rejected", bad)
		}
	}
	if after, _ := os.ReadFile(p); string(after) != string(before) {
		t.Fatalf("a rejected save changed the file:\n%s", after)
	}

	missing := filepath.Join(home, "new", "c.json")
	if err := SaveSettings(missing, map[string]any{"org": "x"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := Load(missing); cfg.Org != "x" {
		t.Fatalf("new file: org = %q", cfg.Org)
	}
}

func TestLoadConfigStack(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join(home, "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	st := cfg.Review.Repos["ethyca/fidesplus"].Stack
	if cfg.Review.StackFrom != StackFromWorktree || st == nil || st.From != "" || st.SafeDir != home+"/Dev/fidesplus" ||
		st.Up != "uv run nox -s dev_datastores" || st.Project != "fidesplus-{id}" {
		t.Fatalf("stack defaults: %q %+v", cfg.Review.StackFrom, st)
	}
	if fidesplus.Stack.SafeDir != "" {
		t.Fatal("Load changed the built-in defaults")
	}
	for _, bad := range []string{
		`{"review": {"stack_from": "yolo"}}`,
		`{"review": {"repos": {"o/r": {"image": "i", "stack": {"from": "x", "up": "u", "project": "p"}}}}}`,
		`{"review": {"repos": {"o/r": {"image": "i", "stack": {"up": "u"}}}}}`,
	} {
		p := filepath.Join(home, "c.json")
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := Load(p); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestLoadConfigLastMile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p := filepath.Join(home, "c.json")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.LastMile
	if l.Disabled || l.Interval.Duration != 2*time.Minute || l.BotReviewer != "ethycabot" || l.Reviewers.Count != 1 ||
		l.MaxFixRounds != 5 || l.NeedsHumanLabel != "tlm:needs-human" || l.FlakeReruns != 2 || l.MaxDiffLines != 400 || len(l.Flakes) != 0 ||
		len(l.BotLogins) != 1 || l.BotLogins[0] != "ethycabot" {
		t.Errorf("bad lastmile defaults: %+v", l)
	}

	os.WriteFile(p, []byte(`{"lastmile": {"interval": "30s", "reviewers": {"roster": ["a", "b"]},
		"repo_reviewers": {"ethyca/fides-qa": {"roster": ["c"], "count": 2}}}}`), 0o644)
	if cfg, err = Load(p); err != nil {
		t.Fatal(err)
	}
	l = cfg.LastMile
	if l.Interval.Duration != 30*time.Second || l.BotReviewer != "ethycabot" || l.MaxFixRounds != 5 {
		t.Errorf("lastmile = %+v (unset keys keep their defaults)", l)
	}
	if !l.Manual("ethyca/fidesinfra") || l.Manual("ethyca/kairos") || l.Manual("ethyca/fidesplus") {
		t.Errorf("manual_merge = %v", l.ManualMerge)
	}
	if r := l.ReviewersFor("ethyca/fidesplus"); len(r.Roster) != 2 || r.Count != 1 {
		t.Errorf("global roster = %+v", r)
	}
	if r := l.ReviewersFor("ethyca/fides-qa"); len(r.Roster) != 1 || r.Count != 2 {
		t.Errorf("repo roster = %+v", r)
	}

	for _, bad := range []string{
		`{"lastmile": {"interval": "0s"}}`,
		`{"lastmile": {"max_fix_rounds": 0}}`,
		`{"lastmile": {"flakes": ["("]}}`,
		`{"lastmile": {"bot_logins": [""]}}`,
		`{"lastmile": {"max_diff_lines": 0}}`,
		`{"lastmile": {"flake_reruns": -1}}`,
		`{"lastmile": {"needs_human_label": ""}}`,
		`{"lastmile": {"reviewers": {"roster": [""]}}}`,
		`{"lastmile": {"reviewers": {"count": -1}}}`,
		`{"lastmile": {"repo_reviewers": {"fidesplus": {"roster": ["a"]}}}}`,
		`{"lastmile": {"manual_merge": ["fidesinfra"]}}`,
	} {
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := Load(p); err == nil {
			t.Errorf("%s should be rejected", bad)
		}
	}
	os.WriteFile(p, []byte(`{"lastmile": {"disabled": true, "max_fix_rounds": 0}}`), 0o644)
	if _, err := Load(p); err != nil {
		t.Errorf("a disabled section isn't checked: %v", err)
	}
}

func TestLoadMergeFreeze(t *testing.T) {
	load := func(body string) error {
		p := filepath.Join(t.TempDir(), "c.json")
		os.WriteFile(p, []byte(body), 0o644)
		_, err := Load(p)
		return err
	}
	if err := load(`{"lastmile":{"merge_freeze":[{"weekday":"Friday","start":"15:00","end":"23:00","tz":"Europe/Berlin"}]}}`); err != nil {
		t.Fatal(err)
	}
	for name, w := range map[string]string{
		"crossing midnight": `{"start":"22:00","end":"06:00"}`,
		"bad clock":         `{"start":"9am","end":"10:00"}`,
		"bad weekday":       `{"weekday":"someday","start":"09:00","end":"10:00"}`,
		"bad tz":            `{"start":"09:00","end":"10:00","tz":"Mars/Base"}`,
	} {
		if err := load(`{"lastmile":{"merge_freeze":[` + w + `]}}`); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestConfigIgnoresMaxMergeLines(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(`{"lastmile":{"max_merge_lines":400}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
}

func TestFidesplusScratchAndMountPoints(t *testing.T) {
	for _, f := range []string{"src/fides/service/pbac/__pycache__/engine.cpython-313.pyc", "clients/openapi.json",
		"clients/shared/node_modules/.cache/jiti/x.mjs",
		"clients/astralis/.next/dev/build/chunks/a.js", "clients/astralis/next-env.d.ts",
		"clients/admin-ui/public/lib/fides.js", "clients/fides-js/dist/fides.mjs.map", "clients/fides-js/bundle-size-stats/fides-stats.html"} {
		if !slices.ContainsFunc(fidesplus.Scratch, func(g string) bool { return GlobMatch(g, f) }) {
			t.Errorf("%s not scratch", f)
		}
	}
	if got := fidesplus.MountPoints(); slices.Contains(got, "/sisyphus/cache/uv") || !slices.Contains(got, "src/fides/bin") {
		t.Errorf("MountPoints = %v", got)
	}
}

const panelJSON = `{"nodes": [
  {"id": "claude-normal", "agent": {"vendor":"claude","model":"opus","effort":"medium"}, "prompt": "normal", "output": "findings"},
  {"id": "claude-adv", "agent": {"vendor":"claude","model":"opus","effort":"high"}, "prompt": "adversarial", "output": "findings", "stack": true},
  {"id": "codex-normal", "agent": {"vendor":"codex","model":"gpt-5.5","effort":"medium"}, "prompt": "normal", "output": "findings", "env_file": "~/k.env"},
  {"id": "codex-adv", "agent": {"vendor":"codex","model":"gpt-5.5","effort":"high"}, "prompt": "adversarial", "output": "findings", "stack": true, "env_file": "~/k.env"},
  {"id": "synth", "agent": {"vendor":"claude","model":"opus"}, "prompt": "synthesize", "output": "review",
   "needs": ["claude-normal","claude-adv","codex-normal","codex-adv"], "min_needs": 1}]}`

func TestPipelineConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(home, "mine.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(home, "k.env"), []byte("OPENAI_API_KEY=x"), 0o644)
	node := func(id, prompt, output, extra string) string {
		return `{"id":"` + id + `","prompt":"` + prompt + `","output":"` + output + `"` + extra + `}`
	}
	rev := node("r", "review", "review", "")
	for _, tc := range []struct {
		name, cfg, wantErr string
	}{
		{"panel", `{"review":{"pipeline":"panel","pipelines":{"panel":` + panelJSON + `}}}`, ""},
		{"file prompt", `{"review":{"pipelines":{"p":{"nodes":[` + node("r", "~/mine.md", "review", "") + `]}}}}`, ""},
		{"repo override", `{"review":{"repos":{"o/r":{"image":"i","pipeline":"p"}},"pipelines":{"p":{"nodes":[` + rev + `]}}}}`, ""},
		{"unknown default", `{"review":{"pipeline":"nope"}}`, `"nope"`},
		{"unknown repo", `{"review":{"repos":{"o/r":{"image":"i","pipeline":"nope"}}}}`, `"nope"`},
		{"two review outputs", `{"review":{"pipelines":{"p":{"nodes":[` + rev + `,` + node("s", "review", "review", "") + `]}}}}`, `"p"`},
		{"no review output", `{"review":{"pipelines":{"p":{"nodes":[` + node("r", "normal", "findings", "") + `]}}}}`, `"p"`},
		{"review needed", `{"review":{"pipelines":{"p":{"nodes":[` + rev + `,` + node("s", "normal", "findings", `,"needs":["r"]`) + `]}}}}`, `"p"`},
		{"cycle", `{"review":{"pipelines":{"p":{"nodes":[` + node("a", "normal", "findings", `,"needs":["b"]`) + `,` + node("b", "normal", "findings", `,"needs":["a"]`) + `,` + rev + `]}}}}`, `"p"`},
		{"unknown prompt", `{"review":{"pipelines":{"p":{"nodes":[` + node("r", "~/missing.md", "review", "") + `]}}}}`, `"p"`},
		{"bad output", `{"review":{"pipelines":{"p":{"nodes":[` + node("r", "review", "report", "") + `]}}}}`, `"p"`},
		{"wide pipeline, no slots", `{"review":{"pipelines":{"p":` + panelJSON + `}}}`, ""},
		{"min_needs too big", `{"review":{"pipelines":{"p":{"nodes":[` + node("a", "normal", "findings", "") + `,` + node("r", "synthesize", "review", `,"needs":["a"],"min_needs":2`) + `]}}}}`, `"p"`},
		{"min_needs negative", `{"review":{"pipelines":{"p":{"nodes":[` + node("a", "normal", "findings", "") + `,` + node("r", "synthesize", "review", `,"needs":["a"],"min_needs":-1`) + `]}}}}`, `"p"`},
		{"multi-node single", `{"review":{"pipelines":{"single":{"nodes":[` + node("a", "normal", "findings", "") + `,` + rev + `]}}}}`, `"single"`},
		{"meta id", `{"review":{"pipelines":{"p":{"nodes":[` + node("_meta", "normal", "findings", "") + `,` + node("r", "synthesize", "review", `,"needs":["_meta"]`) + `]}}}}`, `"_meta"`},
		{"codex without env_file", `{"review":{"pipelines":{"p":{"nodes":[` + node("a", "normal", "findings", `,"agent":{"vendor":"codex","model":"m"}`) + `,` + node("r", "synthesize", "review", `,"needs":["a"]`) + `]}}}}`, `node "a": a Codex node`},
		{"default codex without env_file", `{"review":{"agent":{"vendor":"codex","model":"m"},"pipelines":{"p":{"nodes":[` + node("a", "normal", "findings", "") + `,` + node("r", "synthesize", "review", `,"needs":["a"],"agent":{"vendor":"claude","model":"opus"}`) + `]}}}}`, `node "a": a Codex node`},
		{"single codex without env_file", `{"review":{"agent":{"vendor":"codex","model":"m"},"pipelines":{"p":{"nodes":[` + rev + `]}}}}`, ""},
		{"missing env_file", `{"review":{"pipelines":{"p":{"nodes":[` + node("r", "review", "review", `,"env_file":"~/gone.env"`) + `]}}}}`, `pipelines["p"]: node "r"`},
		{"bad id", `{"review":{"pipelines":{"p":{"nodes":[` + node("A b", "normal", "findings", "") + `,` + node("r", "synthesize", "review", `,"needs":["A b"]`) + `]}}}}`, `"A b"`},
		{"dotted id", `{"review":{"pipelines":{"p":{"nodes":[` + node("..", "normal", "findings", "") + `,` + node("r", "synthesize", "review", `,"needs":[".."]`) + `]}}}}`, `".."`},
		{"bad agent", `{"review":{"pipelines":{"p":{"nodes":[` + node("r", "review", "review", `,"agent":{"vendor":"x","model":"m"}`) + `]}}}}`, `"p"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(home, "c.json")
			os.WriteFile(p, []byte(tc.cfg), 0o644)
			_, err := Load(p)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %s", err, tc.wantErr)
			}
		})
	}

	cfg, err := Load(filepath.Join(home, "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if name, p := cfg.Review.PipelineFor("o/r"); name != "single" || len(p.Nodes) != 1 || p.Nodes[0].Output != "review" {
		t.Errorf("default = %q %+v", name, p)
	}

	p := filepath.Join(home, "c.json")
	os.WriteFile(p, []byte(`{"review":{"pipelines":{"p":{"nodes":[`+node("r", "review", "review", `,"env_file":"~/k.env"`)+`]},"single":{"nodes":[`+node("x", "review", "review", "")+`]}},
		"repos":{"o/r":{"image":"i","pipeline":"p"}},"prices":{"gpt-5.5":{"input_per_m":1.5,"output_per_m":10}}}}`), 0o644)
	cfg, err = Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if name, pl := cfg.Review.PipelineFor("o/r"); name != "p" || pl.Nodes[0].EnvFile != home+"/k.env" {
		t.Errorf("repo = %q %+v", name, pl)
	}
	if name, pl := cfg.Review.PipelineFor("o/other"); name != "single" || pl.Nodes[0].ID != "x" {
		t.Errorf("override = %q %+v", name, pl)
	}
	if cfg.Review.Prices["gpt-5.5"] != (Price{InputPerM: 1.5, OutputPerM: 10}) {
		t.Errorf("prices = %+v", cfg.Review.Prices)
	}
	if g := cfg.Review.Pipelines["p"].Graph(); len(g) != 1 || g[0].ID != "r" {
		t.Errorf("graph = %+v", g)
	}
}

func loadJSON(t *testing.T, body string) (Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(body), 0o644)
	return Load(p)
}

func TestMemoryDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := loadJSON(t, `{}`)
	if err != nil || cfg.Review.Memory != (Memory{AgentGiB: 2, StackGiB: 5, ReserveGiB: 2}) {
		t.Fatalf("memory = %+v, err %v", cfg.Review.Memory, err)
	}
}

func TestMemoryRejectsNonPositive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct{ cfg, key string }{
		{`{"review":{"memory":{"agent_gib":0}}}`, "agent_gib"},
		{`{"review":{"memory":{"stack_gib":-1}}}`, "stack_gib"},
	} {
		if _, err := loadJSON(t, tc.cfg); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("%s: err = %v, want one naming %s", tc.cfg, err, tc.key)
		}
	}
	if _, err := loadJSON(t, `{"review":{"memory":{"reserve_gib":0}}}`); err != nil {
		t.Errorf("reserve_gib 0 should load: %v", err)
	}
}

func TestGiB(t *testing.T) {
	if GiB(0.5) != 1<<29 {
		t.Fatalf("GiB(0.5) = %d", GiB(0.5))
	}
}
