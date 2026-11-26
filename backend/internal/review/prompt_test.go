package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reneruck/sisyphus/internal/tracker"
)

func TestRenderPrompt(t *testing.T) {
	d := PromptData{PR: tracker.Tracked{PRRef: refA, Title: "Fix it", HeadSHA: "abc123", URL: "https://x/1"}, Reason: "new", Workdir: "/fidesplus", Diff: "git diff base1...HEAD"}
	got, err := renderPrompt("", d)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"git diff base1...HEAD", "#1 in ethyca/a", `"Fix it"`, "/fidesplus", "at abc123", "/out/review.json", "/sisyphus/context/", "first review", "`playwright` MCP tools", "/out/ui/", "CI already runs", "ux-change-signals"} {
		if !strings.Contains(got, want) {
			t.Errorf("default prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "already running") {
		t.Errorf("stackless prompt mentions services:\n%s", got)
	}
	d.Stack, d.Notes = true, "Check the specs against /fidesplus."
	if got, _ := renderPrompt("", d); !strings.Contains(got, "already running") || !strings.Contains(got, "\nCheck the specs against /fidesplus.\n") {
		t.Errorf("stack + notes prompt:\n%s", got)
	}
	d.Reason, d.PreviousHead = "commits", "old999"
	if got, _ := renderPrompt("", d); !strings.Contains(got, "git diff old999..HEAD") || strings.Contains(got, "first review") {
		t.Errorf("commits prompt:\n%s", got)
	}
	d.Reason = "replies"
	if got, _ := renderPrompt("", d); !strings.Contains(got, "new replies") {
		t.Errorf("replies prompt:\n%s", got)
	}

	f := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(f, []byte("Review {{.PR.URL}} ({{.Reason}})"), 0o644)
	if got, err := renderPrompt(f, d); err != nil || got != "Review https://x/1 (replies)" {
		t.Errorf("custom prompt = %q, %v", got, err)
	}
	os.WriteFile(f, []byte("{{.Nope}}"), 0o644)
	if _, err := renderPrompt(f, d); err == nil {
		t.Error("unknown field should fail")
	}
}

func fixtureData() PromptData {
	return PromptData{PR: tracker.Tracked{PRRef: refA, Title: "Fix it", HeadSHA: "abc123", URL: "https://x/1"}, Reason: "new", Workdir: "/fidesplus", Diff: "git diff base1...HEAD"}
}

func TestRoleReviewMatchesToday(t *testing.T) {
	commits := fixtureData()
	commits.Reason, commits.PreviousHead, commits.Stack, commits.Notes, commits.Related = "commits", "old999", true, "Check the specs.", "Related repo at /related."
	for golden, d := range map[string]PromptData{"testdata/review-golden.md": fixtureData(), "testdata/review-golden-commits.md": commits} {
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		got, err := renderRole("review", "", d)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s: role review differs from today's prompt:\n%s", golden, got)
		}
		if wrapped, _ := renderPrompt("", d); wrapped != got {
			t.Errorf("renderPrompt differs from role review")
		}
	}
}

func TestRoleOutputs(t *testing.T) {
	render := func(role, vendor string) string {
		d := fixtureData()
		d.Vendor = vendor
		d.Inputs, d.Missing = []string{"normal", "adversarial"}, []string{"codex-adv"}
		got, err := renderRole(role, "", d)
		if err != nil {
			t.Fatalf("%s/%s: %v", role, vendor, err)
		}
		return got
	}
	for _, role := range []string{"normal", "adversarial"} {
		got := render(role, "claude")
		if !strings.Contains(got, "/out/findings.json") || strings.Contains(got, "/out/review.json") {
			t.Errorf("%s output:\n%s", role, got)
		}
	}
	if got := render("normal", "claude"); strings.Contains(got, "adversarial-review") {
		t.Errorf("normal uses the adversarial skill:\n%s", got)
	}
	syn := render("synthesize", "claude")
	for _, want := range []string{"/sisyphus/inputs/", "/sisyphus/inputs/_meta/missing.json", "/out/review.json", "/out/synthesis.json", "At most 10 inline comments", "`normal`", "`codex-adv`"} {
		if !strings.Contains(syn, want) {
			t.Errorf("synthesize missing %q:\n%s", want, syn)
		}
	}
	capped := fixtureData()
	capped.MaxComments = 3
	if got, _ := renderRole("synthesize", "", capped); !strings.Contains(got, "At most 3 inline comments") {
		t.Errorf("MaxComments 3 not rendered:\n%s", got)
	}
	codex := render("adversarial", "codex")
	if !strings.Contains(codex, "Break, don't bless") || strings.Contains(codex, "Skill") || strings.Contains(codex, "user-skills:adversarial-review") {
		t.Errorf("codex adversarial:\n%s", codex)
	}
	if got := render("adversarial", "claude"); !strings.Contains(got, "user-skills:adversarial-review") || strings.Contains(got, "Break, don't bless") {
		t.Errorf("claude adversarial:\n%s", got)
	}
	if _, err := renderRole("nope", "", fixtureData()); err == nil {
		t.Error("unknown role should fail")
	}
}
