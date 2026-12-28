# Human-message ledger

`memory/ledger.json` is not loaded up front. Every record names the human message
with `--re`; one message may have several distinct subrequests. Before every add,
and again at handover for each carried source message, run
`{{BIN}} ledger list --re HUMAN_ENTRY --limit 0`. This removes the result cap
only for that one message and includes both record kinds and every status. Match
the specific subrequest and record kind, keep its existing ID and add only what
is missing. Use `--limit 0` only with `--re` for one message or with `--open`
for recovery; never for the whole unfiltered ledger.
For a new message use its `t…` trigger ID (the `#t…` shown when it arrived,
without `#`); if that message already has rows, keep their ID form. The CLI
stores IDs literally and does not equate `t…` with `e…`.

```sh
{{BIN}} ledger list --re t123 --limit 0
{{BIN}} ledger add --kind todo --re t123 --task context-slim <<'EOF'
Finish the remaining verification.
EOF
{{BIN}} ledger add --kind decision --re t124 <<'EOF'
Keep automatic handover optional.
EOF
{{BIN}} ledger list --re t124 --kind decision --limit 0
{{BIN}} ledger list --open --limit 0
{{BIN}} ledger done l1
```

- `todo` starts `open`; `done` closes that same ID and normally records its
  resolution time.
- `decision` starts `recorded`; never infer one from a recommendation or review.
- Handover adds no entry for an existing open, done or recorded subrequest. New
  work under the same human message gets a distinct subrequest only when it is
  genuinely new.
- Recovery replay: an unfinished request is added once; handover finds and keeps
  that ID; completion runs `done ID`; the next session's `list --open` omits it.
- `list` prints newest first with a default bound of 50 records for ordinary
  reads. Dedup must combine `--re` with `--limit 0` so even the 51st and older
  records participate. Use `--open` for unfinished todos and `--task SLUG` to
  link a task on add. Recovery uses `--open --limit 0` so open todos older than
  50 are not missed.
- If an add exceeds the Router mirror size limit, the CLI returns an error and
  leaves the previous ledger unchanged. A boundary `done` compacts the JSON and,
  if still necessary, omits only the optional resolution time rather than
  leaving the todo open; report that degradation if it occurs.
