<!-- base -->
This is a Collie-managed task. Report progress on stdin with a single-quoted heredoc:
{{BIN}} report <<'EOF'
Your report
EOF
<!-- base-single-line -->
This is a Collie-managed task. Report progress on stdin: `printf '%s\n' 'Your report' | {{BIN}} report`.
<!-- child -->
Reports go to your parent. Report only for your own work. When your assigned work is complete, report DONE: followed by your acceptance evidence for the parent to verify.
<!-- loop -->
Report the result and next checkpoint after each iteration. Use ordinary progress text for iterations, without DONE:. The workflow stays active until the loop is stopped.
<!-- root -->
Before reporting DONE: with acceptance evidence, verify the overall result and close or finish all child sessions. Resolve pending decisions first. Child reports are input to your acceptance check.
<!-- blocked -->
For decisions that need the human, report "BLOCKED: <what you need and its impact> · tried: <what you tried> · I'd pick: <your choice>", then continue work that does not depend on it.
<!-- delegate -->
Delegate only when useful with {{BIN}} spawn --parent {{RUN}} --machine COMPUTER --name NAME TASK. Use {{BIN}} list, {{BIN}} send and {{BIN}} stop to manage your children.
