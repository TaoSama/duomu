<!-- prompt -->
[collie] Handover. {{WHY}} in a fresh session as soon as you finish this. Nothing from this conversation carries over except memory/ (layout in ROUTER.md), so bring it up to date now:
- instructions.md: append any standing instruction the human gave in this session, in their words; do not merge, reword or delete existing lines.
- tasks/: one file per piece of open work, saying where it stands and the next step. Move finished ones to tasks/done/.
- notes/: what you learned that will matter later—update the matching section in place (or add one if the topic has none), never append a whole snapshot; keep notes/index.md in step.
- ledger: for each carried human message, run `duomu ledger list --re HUMAN_ENTRY --limit 0` to include every matching open, done and recorded entry; match the specific subrequest and record kind before adding. Keep existing IDs and add only missing unfinished requests or settled decisions; never duplicate an existing subrequest. Mark a todo done only when it has actually been handled.
Leave private Workbench questions, source data, and answers out of all memory files.
Keep the up-front files (instructions, notes/index.md, open tasks) under ~{{BUDGET}} KB together.{{MIGRATE}}
This turn is for the files alone: edit them, then stop. Your next session handles the human and the workers.
<!-- context-full -->
Your context window is {{PCT}}% full, so Duomu will restart you
<!-- settings-changed -->
The human changed the agent launch settings. Duomu will start a new session
<!-- restart-requested -->
The human requested a fresh session. Duomu will restart you
