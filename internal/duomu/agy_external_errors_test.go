package duomu

import (
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testAgyPBBytes(field int, value []byte) []byte {
	out := binary.AppendUvarint(nil, uint64(field<<3|2))
	out = binary.AppendUvarint(out, uint64(len(value)))
	return append(out, value...)
}

func testAgyPBVarint(field int, value uint64) []byte {
	out := binary.AppendUvarint(nil, uint64(field<<3))
	return binary.AppendUvarint(out, value)
}

func testAgyErrorPayload(text string, at time.Time) []byte {
	short := testAgyPBBytes(24, testAgyPBBytes(3, testAgyPBBytes(1, []byte(text))))
	stamp := append(testAgyPBVarint(1, uint64(at.Unix())), testAgyPBVarint(2, uint64(at.Nanosecond()))...)
	payload := testAgyPBVarint(1, agyStepTypeErrorMessage)
	payload = append(payload, testAgyPBBytes(5, testAgyPBBytes(1, stamp))...)
	return append(payload, short...)
}

// testAgyField2ErrorPayload encodes the diagnostic only in 24.3.3.2, the
// variant real Antigravity attempt errors use when 24.3.3.1 is absent.
func testAgyField2ErrorPayload(text string, at time.Time) []byte {
	short := testAgyPBBytes(24, testAgyPBBytes(3, testAgyPBBytes(2, []byte(text))))
	stamp := append(testAgyPBVarint(1, uint64(at.Unix())), testAgyPBVarint(2, uint64(at.Nanosecond()))...)
	payload := testAgyPBVarint(1, agyStepTypeErrorMessage)
	payload = append(payload, testAgyPBBytes(5, testAgyPBBytes(1, stamp))...)
	return append(payload, short...)
}

func newAgyExternalErrorFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	root := t.TempDir()
	const session = "11111111-2222-3333-4444-555555555555"
	logPath := filepath.Join(root, "brain", session, agyTranscriptRelPath)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":0,"type":"USER_INPUT","content":"quota request","created_at":"2026-12-10T13:12:48Z"}` + "\n"
	if err := os.WriteFile(logPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := agyDB(logPath)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, step_payload BLOB)`); err != nil {
		t.Fatal(err)
	}
	return logPath, db
}

func addAgyExternalError(t *testing.T, db *sql.DB, idx int, text string, at time.Time) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, step_payload) VALUES (?, ?, ?)`, idx, agyStepTypeErrorMessage, testAgyErrorPayload(text, at)); err != nil {
		t.Fatal(err)
	}
}

func TestAgyExternalStreamReadsSQLiteOnlyError(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	addAgyExternalError(t, db, 1, agyIndividualQuotaMessage, time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	e := &External{ID: "agy-db-quota", desktop: true, format: "agy", path: logPath}
	body := testExternalStream(t, e, 2*time.Second, func(body string, _ func(...*External), cancel context.CancelFunc) {
		if strings.Contains(body, agyIndividualQuotaMessage) {
			cancel()
		}
	})
	if !strings.Contains(body, "event: patch") || !strings.Contains(body, agyIndividualQuotaMessage) || !strings.Contains(body, `"error":true`) {
		t.Fatalf("external SSE did not expose the DB-only quota error: %q", body)
	}
	if got := strings.Count(body, agyIndividualQuotaMessage); got != 1 {
		t.Fatalf("external SSE repeated the quota error %d times: %q", got, body)
	}
}

func loadAgyExternalErrorFixture(t *testing.T, path string) *transcript {
	t.Helper()
	tr := newTranscript(path, "agy")
	tr.includeAgyStepErrors = true
	if err := tr.load(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	return tr
}

func requireAgyExternalErrors(t *testing.T, tr *transcript, want int) {
	t.Helper()
	got := 0
	for _, m := range tr.msgs {
		if m.Kind == "assistant" && m.Error {
			got++
		}
	}
	if got != want {
		t.Fatalf("visible DB errors = %d, want %d; messages = %d", got, want, len(tr.msgs))
	}
}

func TestAgyExternalErrorsMergeReloadAndJSONLDedup(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	addAgyExternalError(t, db, 1, agyIndividualQuotaMessage, time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	tr := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, tr, 1)
	if got := tr.msgs[len(tr.msgs)-1]; !got.TurnDone || got.Text != "⚠ "+agyIndividualQuotaMessage {
		t.Fatalf("DB quota message = %+v, want one completed visible error", got)
	}

	tr.replyTrigger = "t-db"
	addAgyExternalError(t, db, 2, "Second engine failure.", time.Date(2026, 12, 10, 13, 12, 50, 0, time.UTC))
	if tr.update() {
		t.Fatal("DB poll interval was ignored")
	}
	requireAgyExternalErrors(t, tr, 1)
	tr.agyErrorNext = time.Time{}
	if !tr.update() {
		t.Fatal("a new DB error did not change an unchanged JSONL view")
	}
	requireAgyExternalErrors(t, tr, 2)
	if got := tr.replyForTrigger("t-db"); got != "" {
		t.Fatalf("DB error became an outbound reply: %q", got)
	}
	if got := latestAssistant(tr.msgs); got != "" {
		t.Fatalf("DB error became the latest assistant answer: %q", got)
	}

	tr.agyErrorNext = time.Time{}
	if tr.update() {
		t.Fatal("unchanged JSONL and DB produced a duplicate update")
	}
	requireAgyExternalErrors(t, tr, 2)

	// Antigravity can backfill the JSONL after Collie already read the same step
	// from SQLite. The step high-water mark must suppress that second copy.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":1,"type":"ERROR_MESSAGE","error":"` + agyIndividualQuotaMessage + `","content":null,"created_at":"2026-12-10T13:12:49Z"}` + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	tr.update()
	requireAgyExternalErrors(t, tr, 2)

	reloaded := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, reloaded, 2)
	if got := strings.Count(reloaded.msgs[1].Text+reloaded.msgs[2].Text, agyIndividualQuotaMessage); got != 1 {
		t.Fatalf("reload repeated the JSONL/DB quota error %d times", got)
	}

	original := `{"step_index":0,"type":"USER_INPUT","content":"quota request","created_at":"2026-12-10T13:12:48Z"}` + "\n"
	if err := os.WriteFile(logPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.agyErrorNext = time.Time{}
	if !tr.update() {
		t.Fatal("shrinking the JSONL did not rebuild the external view")
	}
	requireAgyExternalErrors(t, tr, 2)
	if !tr.includeAgyStepErrors {
		t.Fatal("generation reset disabled DB error merging")
	}
}

func TestAgyExternalErrorsRequireIndexedTranscript(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	addAgyExternalError(t, db, 1, agyIndividualQuotaMessage, time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	line := `{"type":"USER_INPUT","content":"unindexed request","created_at":"2026-12-10T13:12:48Z"}` + "\n"
	if err := os.WriteFile(logPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, tr, 0)
	if tr.agyHasStep {
		t.Fatal("an unindexed JSONL unexpectedly enabled DB error merging")
	}
}

func TestAgyExternalErrorReadFailureBacksOff(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	addAgyExternalError(t, db, 1, agyIndividualQuotaMessage, time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	dbPath := agyDB(logPath)
	hidden := dbPath + ".unavailable"
	if err := os.Rename(dbPath, hidden); err != nil {
		t.Fatal(err)
	}
	tr := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, tr, 0)
	if wait := time.Until(tr.agyErrorNext); wait < 50*time.Second {
		t.Fatalf("DB read failure backoff = %v, want about one minute", wait)
	}
	if err := os.Rename(hidden, dbPath); err != nil {
		t.Fatal(err)
	}
	if tr.update() {
		t.Fatal("DB recovery bypassed the read-failure backoff")
	}
	requireAgyExternalErrors(t, tr, 0)
	tr.agyErrorNext = time.Time{}
	if !tr.update() {
		t.Fatal("DB error did not appear after the backoff elapsed")
	}
	requireAgyExternalErrors(t, tr, 1)
}

func TestAgyExternalStepDedupOnlySuppressesDBErrors(t *testing.T) {
	tr := &transcript{includeAgyStepErrors: true, agyHasStep: true, agyStep: 5, agyErrorSteps: map[int]struct{}{4: {}}}
	if !tr.agyLine([]byte(`{"step_index":3,"type":"PLANNER_RESPONSE","content":"late out-of-order output"}`)) {
		t.Fatal("an unrelated out-of-order JSONL step was discarded")
	}
	if tr.agyLine([]byte(`{"step_index":4,"type":"ERROR_MESSAGE","error":"already mirrored"}`)) {
		t.Fatal("a DB-mirrored error step was not discarded")
	}
	if len(tr.msgs) != 1 || tr.msgs[0].Text != "late out-of-order output" {
		t.Fatalf("unexpected messages after selective step dedup: %+v", tr.msgs)
	}
}

func TestAgyExternalErrorsOverlayBeforeLaterJSONLStep(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":2,"type":"PLANNER_RESPONSE","content":"recovered reply","created_at":"2026-12-10T13:12:50Z"}` + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	addAgyExternalError(t, db, 1, agyIndividualQuotaMessage, time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	tr := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, tr, 1)
	if len(tr.msgs) != 3 || tr.msgs[0].Kind != "user" || !tr.msgs[1].Error || tr.msgs[2].Text != "recovered reply" {
		t.Fatalf("DB overlay was not merged in step order: %+v", tr.msgs)
	}
	if !tr.msgs[2].TurnDone || tr.msgs[2].TurnMS != 2000 {
		t.Fatalf("later successful reply lost its original turn boundary: %+v", tr.msgs[2])
	}
	reloaded := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, reloaded, 1)
}

func TestAgyExternalMixedOverlayAndTailOffsets(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"step_index":2,"type":"PLANNER_RESPONSE","content":"later reply","created_at":"2026-12-10T13:12:50Z"}` + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	overlay := strings.Repeat("overlay-stack-", 120)
	addAgyExternalError(t, db, 1, overlay, time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	addAgyExternalError(t, db, 3, "tail failure", time.Date(2026, 12, 10, 13, 12, 51, 0, time.UTC))
	tr := loadAgyExternalErrorFixture(t, logPath)
	if len(tr.msgs) != 4 || tr.msgs[1].Text != "⚠ "+overlay || tr.msgs[3].Text != "⚠ tail failure" {
		t.Fatalf("mixed overlay/tail merge = %+v", tr.msgs)
	}
	if tr.msgs[3].at != tr.offset {
		t.Fatalf("tail DB error borrowed overlay offset %d, want end offset %d", tr.msgs[3].at, tr.offset)
	}
}

func TestAgyStructuredErrorKeepsFullText(t *testing.T) {
	tr := &transcript{}
	long := strings.Repeat("provider-stack-", 120)
	if !tr.agyLine([]byte(`{"type":"ERROR_MESSAGE","content":"` + long + `"}`)) {
		t.Fatal("long structured error was ignored")
	}
	if got := tr.msgs[0].Text; got != "⚠ "+long {
		t.Fatalf("stored error was truncated to %d bytes, want %d", len(got), len("⚠ ")+len(long))
	}
}

func TestAgyExternalErrorSettlesPendingToolInOrder(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":1,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"run_command","args":{"command":"first"}},{"name":"run_command","args":{"command":"second"}}],"created_at":"2026-12-10T13:12:49Z"}` + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	addAgyExternalError(t, db, 2, agyIndividualQuotaMessage, time.Date(2026, 12, 10, 13, 12, 50, 0, time.UTC))
	tr := loadAgyExternalErrorFixture(t, logPath)
	if len(tr.pending) != 1 || len(tr.msgs) != 3 {
		t.Fatalf("DB error did not settle exactly one pending tool: pending=%d messages=%d", len(tr.pending), len(tr.msgs))
	}
	first := tr.msgs[1]
	if first.Kind != "tool" || !first.Error || !first.ToolDone || !strings.Contains(first.Output, agyIndividualQuotaMessage) {
		t.Fatalf("pending tool did not receive the DB quota error: %+v", first)
	}
	requireAgyExternalErrors(t, tr, 0)

	tr.agyLine([]byte(`{"step_index":3,"type":"GENERIC","content":"late second output","created_at":"2026-12-10T13:12:51Z"}`))
	if len(tr.pending) != 0 || tr.msgs[2].Output != "late second output" || tr.msgs[2].Error {
		t.Fatalf("later GENERIC attached to the wrong FIFO head: pending=%d second=%+v", len(tr.pending), tr.msgs[2])
	}
}

// A SQLite-only terminal quota error that drains the last pending tool must
// close the turn: the tool message is TurnDone, asked is cleared and the turn
// duration is measured from the original user input.
func TestAgyExternalQuotaErrorEndsTurnAfterPendingDrains(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":1,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"run_command","args":{"command":"review"}}],"created_at":"2026-12-10T13:12:49Z"}` + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 13, 12, 50, 0, time.UTC)
	addAgyExternalError(t, db, 2, agyIndividualQuotaMessage, at)
	tr := loadAgyExternalErrorFixture(t, logPath)
	if len(tr.pending) != 0 || len(tr.msgs) != 2 {
		t.Fatalf("pending quota fixture did not settle: pending=%d messages=%+v", len(tr.pending), tr.msgs)
	}
	last := tr.msgs[len(tr.msgs)-1]
	if !last.Error || !last.ToolDone || !last.TurnDone || !tr.asked.IsZero() {
		t.Fatalf("terminal quota left the tool turn open: last=%+v asked=%v", last, tr.asked)
	}
	if last.TurnMS != 2000 {
		t.Fatalf("terminal quota turn duration = %dms, want 2000ms", last.TurnMS)
	}
}

func TestAgyStructuredRetryErrorKeepsOriginalTurn(t *testing.T) {
	tr := &transcript{}
	tr.agyLine([]byte(`{"type":"USER_INPUT","content":"request","created_at":"2026-12-10T13:12:48Z"}`))
	tr.agyLine([]byte(`{"type":"ERROR_MESSAGE","error":"API error (attempt 1): stream reading error: unexpected EOF","created_at":"2026-12-10T13:12:49Z"}`))
	if len(tr.msgs) != 2 || tr.msgs[1].TurnDone || tr.asked.IsZero() {
		t.Fatalf("retry attempt closed the original turn: messages=%+v asked=%v", tr.msgs, tr.asked)
	}
	tr.agyLine([]byte(`{"type":"PLANNER_RESPONSE","content":"recovered","created_at":"2026-12-10T13:12:50Z"}`))
	got := tr.msgs[len(tr.msgs)-1]
	if !got.TurnDone || got.TurnMS != 2000 || !tr.asked.IsZero() {
		t.Fatalf("successful retry lost its original timing: %+v asked=%v", got, tr.asked)
	}
}

func TestAgyStepErrorUsesFirstTextAndTimestamp(t *testing.T) {
	firstAt := time.Date(2026, 12, 10, 13, 12, 49, 123, time.UTC)
	secondAt := firstAt.Add(time.Second)
	stamp := func(at time.Time) []byte {
		return testAgyPBBytes(5, testAgyPBBytes(1, append(testAgyPBVarint(1, uint64(at.Unix())), testAgyPBVarint(2, uint64(at.Nanosecond()))...)))
	}
	text := func(s string) []byte { return testAgyPBBytes(24, testAgyPBBytes(3, testAgyPBBytes(1, []byte(s)))) }
	payload := testAgyPBVarint(1, agyStepTypeErrorMessage)
	payload = append(payload, stamp(firstAt)...)
	payload = append(payload, stamp(secondAt)...)
	payload = append(payload, text(agyIndividualQuotaMessage)...)
	payload = append(payload, text("later long diagnostic")...)
	got, at := parseAgyStepError(payload)
	if got != agyIndividualQuotaMessage || !at.Equal(firstAt) {
		t.Fatalf("parseAgyStepError = %q at %v, want first text and timestamp", got, at)
	}
}

func TestAgyStepErrorField2Fallback(t *testing.T) {
	at := time.Date(2026, 12, 10, 13, 12, 50, 0, time.UTC)
	// A body whose diagnostic lives only in 24.3.3.2 must still be read.
	got, gotAt := parseAgyStepError(testAgyField2ErrorPayload(agyIndividualQuotaMessage, at))
	if got != agyIndividualQuotaMessage || !gotAt.Equal(at) {
		t.Fatalf("field2-only payload parsed as %q at %v, want the diagnostic", got, gotAt)
	}

	// When both fields are present, field 1 stays authoritative.
	body := append(testAgyPBBytes(1, []byte("field one text")), testAgyPBBytes(2, []byte("field two text"))...)
	payload := testAgyPBVarint(1, agyStepTypeErrorMessage)
	payload = append(payload, testAgyPBBytes(24, testAgyPBBytes(3, body))...)
	if got, _ := parseAgyStepError(payload); got != "field one text" {
		t.Fatalf("field1 should win over field2, got %q", got)
	}
}

// A SQLite-only ERROR_MESSAGE encoded in the 24.3.3.2 variant must surface in
// the read-only transcript instead of being parsed empty and skipped past.
func TestAgyExternalStreamReadsField2OnlyDBError(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	at := time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, step_payload) VALUES (?, ?, ?)`,
		1, agyStepTypeErrorMessage, testAgyField2ErrorPayload(agyIndividualQuotaMessage, at)); err != nil {
		t.Fatal(err)
	}

	tr := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, tr, 1)
	if tr.agyDBNextStep != 2 {
		t.Fatalf("field2 row did not advance the DB cursor: next=%d", tr.agyDBNextStep)
	}
	if _, ok := tr.agyErrorSteps[1]; !ok {
		t.Fatalf("field2 row was not recorded as read: %+v", tr.agyErrorSteps)
	}

	// Reloading must not duplicate the same step.
	reloaded := loadAgyExternalErrorFixture(t, logPath)
	requireAgyExternalErrors(t, reloaded, 1)
}

func TestAgyExternalErrorsRemainBounded(t *testing.T) {
	logPath, db := newAgyExternalErrorFixture(t)
	count := 2*maxTailTurnMessages + 100
	for i := 1; i <= count; i++ {
		addAgyExternalError(t, db, i, "Engine failure", time.Date(2026, 12, 10, 13, 12, 49, 0, time.UTC))
	}
	tr := loadAgyExternalErrorFixture(t, logPath)
	for i := 0; i < 30 && tr.agyDBNextStep <= count; i++ {
		tr.agyErrorNext = time.Time{}
		tr.update()
	}
	if tr.agyDBNextStep != count+1 {
		t.Fatalf("DB cursor = %d, want %d after all batched reads", tr.agyDBNextStep, count+1)
	}
	if len(tr.msgs) > maxTailTurnMessages*2 || len(tr.visibleOlder) > maxTailTurnMessages {
		t.Fatalf("DB-only errors bypassed the tail bound: msgs=%d older=%d", len(tr.msgs), len(tr.visibleOlder))
	}
	if tr.visibleDropped == 0 {
		t.Fatal("batched DB-only errors never triggered tail trimming")
	}
	if got := len(tr.msgs) + len(tr.visibleOlder) + tr.visibleDropped; got != count+1 {
		t.Fatalf("trimmed view lost track of messages: total=%d, want %d", got, count+1)
	}
	tr.agyErrorNext = time.Time{}
	if tr.update() {
		t.Fatal("an exhausted DB cursor produced another update")
	}
}

func TestAgyExternalErrorsRealDatabase(t *testing.T) {
	dbPath := os.Getenv("COLLIE_AGY_QUOTA_DB")
	if dbPath == "" {
		t.Skip("set COLLIE_AGY_QUOTA_DB to read a real Antigravity error fixture")
	}
	items, err := readAgyStepErrors(dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range items {
		if strings.Contains(item.text, "Individual quota reached") && strings.Contains(item.text, "56h34m16s") {
			found = true
			if item.step != 1 || item.at.IsZero() {
				t.Fatalf("real quota step = %d at %v, want indexed and timestamped", item.step, item.at)
			}
		}
	}
	if !found {
		t.Fatal("real SQLite fixture did not yield the expected quota diagnostic")
	}
	if logPath := os.Getenv("COLLIE_AGY_QUOTA_TRANSCRIPT"); logPath != "" {
		tr := loadAgyExternalErrorFixture(t, logPath)
		requireAgyExternalErrors(t, tr, 1)
		if got := tr.msgs[len(tr.msgs)-1].Text; !strings.Contains(got, "56h34m16s") {
			t.Fatalf("real external transcript error = %q", got)
		}
	}
}
