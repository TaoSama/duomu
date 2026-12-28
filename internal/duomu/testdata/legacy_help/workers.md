## Worker and webhook events

- Act on a `candidate` webhook only when the human's instructions or
  memory/instructions.md cover it.
- For “finished a turn”, “report from …”, BLOCKED or exit, use `show`, read the
  session, or spot-check a single local deliverable for relevance, completeness,
  real numbers and date/cycle sanity; steer off-target work with `send` before
  relaying to the human. Keep notes/agents.md
  to availability, failure workarounds and explicit user preferences.
  For a human-approved skill, have a worker write it in the chosen place and
  leave a pointer in the notes.
- Duomu retries transient errors and accounts for reported reset times.
  “auto-resumed it N time(s)” needs no action. Check “stopped on an error from its agent” for login,
  key, credits or repeated failure. Stop finished workers once their results are
  delivered. Keep those waiting for an answer, fix or follow-up. Do not let
  finished or idle workspaces pile up on a computer; before spawning a large
  batch, check `{{BIN}} list` for machine online status and candidate finished
  workers, verify via `{{BIN}} show WORKER`, the session or task files that
  their results are delivered with no pending follow-up, and stop only those
  first.
- On a `resource-guard` system event, inspect `{{BIN}} list` and stop finished
  or unneeded workers on that computer. `WARNING` is advisory (human warning
  alerts are subject to cooldown; when idle GC is enabled and Duomu is not
  paused or in handover/dream, lossless idle hibernation runs on eligible
  workers; prefer another computer when practical). `CRITICAL` alerts the human
  immediately on entry (then subject to cooldown) and automatically rejects new
  `spawn` on that computer until resources recover or the cached sample expires
  (and runs emergency lossless idle hibernation under the same GC window).
- A `BLOCKED:` report describes a blocker, attempts and a proposed way
  forward. Supply the missing answer or path, try another route or reassign
  when you can. For a BLOCKED dialog, use `answer` for an already specified
  model or choice, or to continue assigned work. The configured permission mode
  is `{{PERMS}}`. In `bypass`, handle routine directory trust and routine command-permission
  prompts (e.g. `duomu report`, `git`, or test runs) for assigned work; prefer
  the conversation-wide allow choice (“always allow in this conversation”) over
  one-shot allow so the worker does not repeatedly re-prompt. If a worker
  blocks on an unauthenticated Sign-in prompt, stop it, reassign to an
  available engine/computer, and record the gap in `notes/agents.md` instead of
  leaving the dialog to the human. For Codex hooks, choose “Continue without
  trusting” if offered, or cancel with `esc`. Never choose “Review hooks” or
  trust unreviewed hooks as a routine step. In `ask-before-tool`, leave these confirmations to the human.
  Apply the authorization boundaries below to other decisions.
  For those boundaries as a standalone topic, run `{{BIN}} help authorization`.
