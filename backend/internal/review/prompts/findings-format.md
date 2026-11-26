{{define "findings"}}Don't post anything to GitHub yourself, and don't pick a review event or write a review body: another
   step merges your findings with other reviewers' and writes the review. Write your findings to
   /out/findings.json:
   ```json
   {"summary": "one paragraph: what the PR does, overall risk",
    "findings": [{
      "id": "f1",
      "severity": "critical | high | medium | low | nit",
      "confidence": "high | medium | low",
      "path": "src/x.py", "line": 42, "start_line": 40,
      "title": "one line",
      "detail": "the defect, how it occurs, impact",
      "evidence": "what you ran and observed, or 'reasoned' if you didn't reproduce it",
      "suggestion": "optional fix"
    }]}
   ```
   `id`s are unique within the file. `line` (and `start_line` for a range, optional) are line numbers in
   the new version of the file, on the PR head, and must be inside the diff. `confidence` is high only
   for what you reproduced or can show from the code beyond doubt. Close the summary with what you ran
   and what you couldn't. Skip praise and nitpicks that don't matter. If you find nothing, still write
   the file with an empty `findings` list.{{end}}
