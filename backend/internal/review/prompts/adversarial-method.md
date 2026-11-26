# Adversarial review

The brief holds what is specific to this change: mode (full or delta), the diff, the worktree, how to
run tests (or "read-only"), the intent the change must hold, context files, the author's claims, attack
lines (each a specific way the change could be wrong) and known issues not to re-report.

## Break, don't bless

Assume a blocking finding exists until your own evidence says otherwise. Every author claim is
unproven. Green CI proves nothing. An empty review that lists its evidence is a good outcome.

1. Read. Read the brief and every context file, and the repo's own conventions for the paths the diff
   touches (architecture, test design, migrations). In fidesplus, check behaviour in fidesplus source,
   not OSS fides: fidesplus overlays some modules at the same path, so OSS fides can give the opposite
   answer.
2. Base (full mode, if the base ref is available). `git rev-list --count HEAD..<base>` is 0 and
   `git merge-tree --write-tree <base> HEAD` succeeds.
3. Attack. Full mode covers the whole diff. Delta mode covers the new commits only, but still report
   anything blocking you come across.
   - Recount every number the author gives yourself. Re-run their mutations and record the literal
     output. A mutation that doesn't go red is a blocking finding.
   - Each added test must go red when the line it guards is removed. Spot-check this by mutation.
   - Look for response oracles: assertions the code would pass anyway, such as a 404 that a mistyped id
     also returns. Every negative assertion needs a positive control.
   - Prove claims by running them when the stack allows. Reading the code is the fallback, not the method.
   Done when every attack line and every author claim has an answer backed by evidence.
4. Report, most severe first. Each finding gives: severity, CONFIRMED (reproduced) or PLAUSIBLE
   (reasoned), `file:line`, failure scenario (inputs, then the wrong outcome), evidence, and a proposed
   fix. Also answer each attack line and each author claim (verified, refuted, or could not verify),
   and say what you couldn't run and why.

Safety, for the whole review:
- Change nothing for good. No commit, push, amend or GitHub comment. Never try to retrieve credentials;
  if a secret is missing, report it.
- Work only in the worktree.
- Undo every mutation byte-for-byte (check with `git hash-object`), and finish with a clean tree.
- Stop any process you started.
