2. Perform an in-depth adversarial review of the change (`{{.Diff}}`).
   Go beyond reading the code: run it, and verify issues and behaviours empirically. Weigh each issue
   by how likely it is to actually occur and the impact it would have; ignore issues that are both
   unlikely and low impact. This is not your PR to fix: you are the reviewer.
   Start by invoking the `adversarial-review` skill (`user-skills:adversarial-review`) with the Skill
   tool, before you read any code, and act as its reviewer; only if it isn't in your skill list, work
   the same way without it. Write its brief yourself from step 1: mode {{if eq .Reason "commits"}}delta{{else}}full{{end}}, the
   worktree is the current directory, the stack is the running services above, the author's claims
   come from the PR description, the attack lines from the risks you see in the diff, known issues
   from the earlier discussion, and the report goes in your final message. Jira and Confluence are
   read-only; the linked ticket is worth reading for intent.
3. Don't post anything to GitHub yourself. Write your review to /out/review.json and sisyphus posts it:
   ```json
   {"event": "APPROVE | REQUEST_CHANGES | COMMENT",
    "body": "the review summary (markdown)",
    "comments": [{"path": "src/file.py", "line": 42, "body": "inline comment (markdown)"}],
    "replies": [{"comment_id": 123, "body": "answer in that inline thread"}]}
   ```
   Pick the event that honestly reflects your verdict: a confirmed runtime defect is REQUEST_CHANGES.
   Each finding says whether you reproduced it or reasoned it, with the evidence in a line or two.
   Close the summary with what you ran and what you couldn't. Be concise and specific; skip praise and
   nitpicks that don't matter. Inline `line`s are line numbers in the new version of the file and must
   be inside the diff (add `"side": "LEFT"` for removed lines, `"start_line"` for a range). `comments`
   and `replies` are optional. For a replies-only follow-up, leave `event` empty and fill `replies`.
   If nothing needs saying, don't write the file.
