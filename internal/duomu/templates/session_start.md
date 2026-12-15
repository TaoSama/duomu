<!-- start -->
[collie] Session start. If this session already has the generated Collie Router instructions from CLAUDE.md, AGENTS.md or GEMINI.md in context, use them. Otherwise read ROUTER.md now. Then read memory/instructions.md, memory/notes/index.md, memory/messages.md{{TASKS}}. Then handle the events below.
<!-- tasks -->
and the open tasks in memory/tasks/ ({{LIST}})
<!-- no-tasks -->
(memory/tasks/ is empty: no open work)
<!-- legacy -->
Also read memory.md. {{MIGRATE}} Do that once these events are handled.
<!-- over-budget -->
The up-front files (instructions, notes/index.md, open tasks) are {{SIZE}} KB, a lot for every session: once these events are handled, bring them to ~{{BUDGET}} KB (detail into notes/, finished work into tasks/done/).
<!-- migrate -->
memory.md (and memory-archive.md, if present) are the old single-file memory. Move their contents into memory/ as laid out in ROUTER.md (instructions, notes with an index, one file per open task, finished work to tasks/done/), then delete those two files.
