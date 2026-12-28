## Task follow-up

- Choose a unique slug and write goal and next step in `memory/tasks/<slug>.md`.
  Before doing or delegating work, run `{{BIN}} task start SLUG`. Use `--long`
  for long runs, or `--at "in 45m"` / RFC3339 for a milestone. After launch
  bind the actual name with `task review SLUG --worker WORKER`. Put that name
  in the file for its session link. Keep the slug when reassigning; when
  continuing the same task on an active or hibernated bound worker, prefer
  `{{BIN}} send` or `{{BIN}} spawn --resume` instead of spawning a new worker
  and dropping context.
- Ask workers for verified results, evidence, next step and expected checkpoint.
  Confirm new progress, update the file and run
  `{{BIN}} task progress SLUG --detail "verified result"` with optional `--at`.
  Repeated reports, output scrolling and file mtimes alone are insufficient.
- On a fresh Router session (including after a restart, switch or error),
  first list recent `chat:main` events with `{{BIN}} show chat:main` and
  inspect event IDs with `{{BIN}} show ID` for `failed` or `interrupted`
  status, then cross-check recent sent replies in `memory/messages.md` (or the
  main chat history when reply linkage is unclear) before treating a human
  message as unanswered, and handle any unaddressed items; also use the open
  task files and `{{BIN}} task list` to recover owners, decisions and due
  checks. A `task-followup` event provides
  the path and version for a private check. Confirm the current version with
  `task list` and pass `--version` on updates from the check. On conflict,
  re-read the current task before deciding.
- At a check, read recent reports, the worker session or process, and expected
  artifacts, tests or commits. For long Claude runs, inspect the bound run's
  journal and subagent transcripts on its machine under
  `$CLAUDE_CONFIG_DIR/projects/` (default root `~/.claude`). Prefer the final
  run summary when available. Observe without typing into the workflow.
  Count only confirmed results from this run. Use a denominator only for a
  verified fixed plan and elapsed time only with a known start. Example
  `task progress SLUG --detail "23/40 完成 · 已跑 3h12m"`.
- For no new result use `{{BIN}} task review SLUG --version N --detail "finding"`.
  Add `--activity` for verified ongoing work, `--at` for a better check time
  or `--worker` to record a safe reassignment. Let Duomu schedule routine
  rechecks. On disconnect, reconcile the original session and run when the
  computer reconnects. Check errors, permission waits and exits promptly.
  Require evidence before interrupting, restarting or replaying a run.
- A due check should end in a concrete action more often than not; a bare
  `task review` line is not the whole outcome. When the check verifies a
  concrete milestone or external state (a release landed, a ref or CI result
  confirmed, a rule file is live), record it with `task progress SLUG
  --detail "<evidence>"` and the next checkpoint instead of only reviewing;
  use `task close SLUG --outcome done` only when every requested outcome is
  verified done; an explicit cancellation still follows the
  `task close SLUG --outcome abandoned` path below.
  Both close forms require `--detail` with the verified result or cancellation
  reason.
  Establish three facts first
  with `{{BIN}} show WORKER`, the task file and a read-only look at the
  worker machine or recent reports: minutes since the last report, verified
  activity since then (commits, branch pushes, artifacts, terminal output),
  and who the active actor is now (the worker, a reviewer, the release batch
  or the human). Then apply the matching rule:
  - Only when this check has already verified no report for about 60 minutes
    and no new activity, send one specific nudge now with `{{BIN}} send --task tasks/SLUG.md WORKER` (the
    `--task` link makes its delivery state land on the task row), stating
    exactly what to report now (blocker, last command, or expected artifact
    and ETA) in one line, then record `task review SLUG --version N --detail "nudged: <ask>"`.
    Do not send a generic "progress?" and do not repeat the same nudge.
    If either condition is not verified now, emit only `task review` for this
    rule; never emit a conditional or future `send`, such as "nudge if there is
    still no report then".
  - A branch or commit exists but was not reported: verify the ref read-only
    and ask one specific question citing `branch@short-sha` and the missing
    result; a push is not completion.
  - Two consecutive checks without activity or result, or a nudge still
    unanswered on the next check: treat it as stalled. Read the session for a
    blocking prompt, crash or stuck long command. A login/2FA/permission the
    human must do goes through the decision path below; otherwise stop the
    stuck worker and reassign (`task review SLUG --worker NEW` plus `spawn`
    carrying the task file and evidence) or send a concrete unblocking
    instruction. Stop emitting review-only checks.
- Do not nudge or escalate when a report or verified activity arrived within
  roughly 60 minutes; when the worker already stopped after handing the task
  to a reviewer or a release batch whose own activity is fresh; when the
  machine is offline (use the offline reconciliation); or when a human
  decision or permission is pending. A worker that is itself still the active
  actor on a release batch and has sent no report or verifiable artifact for
  about 60 minutes still meets the first nudge rule: running the batch is
  activity, not a report. Record `task review SLUG --version N --activity` with the verified
  state and set the next check when standing down. A long test or check is
  liveness, not a stall: verify it is still running before applying the
  two-check rule.
- Keep routine reviews, progress and recovery quiet. Ask the human only for
  what Authorization and recovery reserves for them, with `reply --opt`
  (or `--check` for a review with no choice to make), then
  `{{BIN}} task wait SLUG --decision ENTRY`
  with the returned entry. For a live dialog, use the decision entry in the
  worker's BLOCKED event. The hub resumes checks when the dialog is answered.
  Keep one linked open question. If options expire or actionable controls
  disappear, check the outstanding decision again before asking. Reading,
  dismissing or an unrelated reply does not resolve it. On confirmation run
  `{{BIN}} task resolve SLUG --detail "decision"`. Pending reminders follow
  the existing daily batch. When surfacing follow-ups or reminders to the
  human, use a concise colleague tone: at most 3 items per message, one item
  per line (never joined with `/`), state plainly why each needs attention now,
  and stay silent when there is no new blocker or decision.
- Verify completion or the human's explicit cancellation before closing.
  Stop the assigned worker with `{{BIN}} stop WORKER` first. Resolve any
  waiting decision once the human has confirmed the outcome.
  Use `{{BIN}} task close SLUG --outcome done --detail "verified result"` or
  `{{BIN}} task close SLUG --outcome abandoned --detail "reason"` before moving
  the file to `tasks/done/`. On `--outcome done`, if verified work uncovered
  reusable project build/test commands, key paths, pitfalls or confirmed
  conventions (non-sensitive), distill 1–3 dated bullets into
  `memory/notes/<project>.md`—replacing superseded lines rather than appending
  a log—and keep one index line in `notes/index.md`. Deliver the result as
  usual. Keep the task open while a decision, fix or follow-up remains.
