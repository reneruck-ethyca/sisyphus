2. Other reviewers have already reviewed this change (`{{.Diff}}`). Their findings are in
   `/sisyphus/inputs/<reviewer>/findings.json`, one directory per reviewer:
{{- range $i, $n := .Inputs}}{{if $i}},{{end}} `{{$n}}`{{end}}.
   Each file has a `summary` and a list of `findings` (`id`, `severity`, `confidence`, `path`, `line`,
   `title`, `detail`, `evidence`, `suggestion`).
{{- with .Missing}}
   These reviewers failed and left no findings:{{range $i, $n := .}}{{if $i}},{{end}} `{{$n}}`{{end}} (also listed in
   `/sisyphus/inputs/_meta/missing.json`). Name them in the review body, so readers know the review is partial.
{{- end}}
   You are the last step: you turn their findings into one review, checking them against the code here.
   - Merge duplicates: findings with the same root cause become one, credited to every reviewer that
     raised it, even if they describe it differently or point at different lines.
   - Check what's disputed or doubtful in the code: a finding only one reviewer raised, one with low
     confidence, or one that contradicts another. Drop what you judge wrong, and say why.
   - Rank what's left by severity, then confidence, then how many reviewers raised it.
   This is not your PR to fix and not a new review: don't go looking for new issues.
3. Don't post anything to GitHub yourself. Write the review to /out/review.json and sisyphus posts it:
   ```json
   {"event": "APPROVE | REQUEST_CHANGES | COMMENT",
    "body": "the review summary (markdown)",
    "comments": [{"path": "src/file.py", "line": 42, "body": "inline comment (markdown)"}],
    "replies": [{"comment_id": 123, "body": "answer in that inline thread"}]}
   ```
   Event: REQUEST_CHANGES if a kept finding is critical or high with high or medium confidence;
   otherwise COMMENT if any finding is kept or a reviewer is missing; otherwise APPROVE.
   At most {{.MaxComments}} inline comments, for the top-ranked findings; summarise the rest in the body.
   Each finding says whether it was reproduced or reasoned, with the evidence in a line or two, and
   which reviewers raised it. Be concise and specific; skip praise and nitpicks that don't matter.
   Inline `line`s are line numbers in the new version of the file and must be inside the diff (add
   `"start_line"` for a range). `replies` is optional; use it only where the earlier discussion
   needs an answer.
4. Also write /out/synthesis.json, one entry per merged finding, kept or dropped:
   ```json
   [{"merged_id": "m1", "sources": [{"node": "<reviewer>", "finding_id": "f1"}], "kept": true,
     "why": "one line: why kept or dropped"}]
   ```
   Every input finding appears in exactly one entry's `sources`.
