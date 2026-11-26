package review

import (
	"embed"
	"fmt"
	"os"
	"strings"
	"text/template"

	"github.com/reneruck/sisyphus/internal/tracker"
)

//go:embed prompts/*.md
var prompts embed.FS

//go:embed prompts/adversarial-method.md
var adversarialMethod string

const designPromptNote = "This is a design review. Nothing you write is posted: it becomes suggestions the user accepts or dismisses. /sisyphus/context/suggestions.json lists the suggestions from earlier runs with the user's decision on each (open, review/posted = accepted, dismissed = rejected). Don't suggest anything already covered there or in the PR discussion. Don't raise a dismissed point again unless the doc changed in a way that makes it newly relevant."

// PromptData is what a prompt template can use.
type PromptData struct {
	PR           tracker.Tracked
	Reason       string // new | commits | replies
	PreviousHead string // head of this PR's last successful review ("" if none)
	Workdir      string // where the worktree is inside the container
	Diff         string // the command that shows the change
	Related      string // what's checked out of the related repo, and why ("" = none)
	Notes        string // the repo's own instructions
	Stack        bool   // local services are running for the tests

	Role              string   // review | normal | adversarial | synthesize
	Vendor            string   // the agent's vendor: claude | codex
	Inputs            []string // synthesize: the reviewers whose findings are in /sisyphus/inputs/
	Missing           []string // synthesize: the reviewers that failed
	AdversarialMethod string   // the adversarial-review skill inlined, for agents that can't load it
	MaxComments       int      // synthesize: cap on inline comments (0 = 10)
}

func diffCommand(j Job) string {
	if j.Base != "" {
		return fmt.Sprintf("git diff %s...HEAD", j.Base)
	}
	return fmt.Sprintf("gh pr diff %d --repo %s", j.PR.Number, j.PR.Repo)
}

// renderPrompt fills the template in file ("" = the built-in review prompt).
func renderPrompt(file string, d PromptData) (string, error) {
	return renderRole("review", file, d)
}

// renderRole fills the template in file, or ("" = built in) the shared preamble plus role's section.
func renderRole(role, file string, d PromptData) (string, error) {
	var text string
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		text = string(b)
	} else {
		pre, _ := prompts.ReadFile("prompts/preamble.md")
		sec, err := prompts.ReadFile("prompts/role-" + role + ".md")
		if err != nil {
			return "", fmt.Errorf("unknown prompt role %q", role)
		}
		text = string(pre) + string(sec)
	}
	d.Role = role
	if role == "adversarial" && d.Vendor == "codex" && d.AdversarialMethod == "" {
		d.AdversarialMethod = adversarialMethod
	}
	if d.MaxComments == 0 {
		d.MaxComments = 10
	}
	findings, _ := prompts.ReadFile("prompts/findings-format.md")
	t, err := template.New("prompt").Option("missingkey=error").Parse(string(findings))
	if err == nil {
		t, err = t.New("main").Parse(text)
	}
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	if err := t.Execute(&sb, d); err != nil {
		return "", err
	}
	return sb.String(), nil
}
