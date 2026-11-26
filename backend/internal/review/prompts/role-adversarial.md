2. Perform an in-depth adversarial review of the change (`{{.Diff}}`).
   Go beyond reading the code: run it, and verify issues and behaviours empirically. Weigh each issue
   by how likely it is to actually occur and the impact it would have; ignore issues that are both
   unlikely and low impact. This is not your PR to fix: you are the reviewer.
{{- if .AdversarialMethod}}
   Work by the adversarial review method below, acting as its reviewer. Fill its brief yourself from
   step 1: mode {{if eq .Reason "commits"}}delta{{else}}full{{end}}, the worktree is the current directory, the stack is the running services
   above, the author's claims come from the PR description, the attack lines from the risks you see in
   the diff, known issues from the earlier discussion. Jira and Confluence are read-only; the linked
   ticket is worth reading for intent.

<method>
{{.AdversarialMethod}}
</method>

   Its report becomes your findings below: a CONFIRMED finding has confidence high and the evidence
   you saw; a PLAUSIBLE one has confidence medium or low and evidence "reasoned". The verdict isn't needed.
{{- else}}
   Start by invoking the `adversarial-review` skill (`user-skills:adversarial-review`) with the Skill
   tool, before you read any code, and act as its reviewer; only if it isn't in your skill list, work
   the same way without it. Write its brief yourself from step 1: mode {{if eq .Reason "commits"}}delta{{else}}full{{end}}, the
   worktree is the current directory, the stack is the running services above, the author's claims
   come from the PR description, the attack lines from the risks you see in the diff, known issues
   from the earlier discussion, and the report goes in your final message. Jira and Confluence are
   read-only; the linked ticket is worth reading for intent. Its findings then go in the file below:
   a CONFIRMED finding has confidence high, a PLAUSIBLE one medium or low with evidence "reasoned".
{{- end}}
3. {{template "findings" .}}
