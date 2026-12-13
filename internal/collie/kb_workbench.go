package collie

import (
	"context"
	"io"
	"log"
	"os"
	"strings"
)

// kbWorkbenchSourcePrefix namespaces workbench-derived provenance so a
// snapshot can never be confused with an extension conversation.
const kbWorkbenchSourcePrefix = "wb:"

// drainWorkbenchDocs is the production document adapter: every keep-tier,
// non-sensitive workbench module's latest snapshot becomes a normal KB doc
// event. The outbox's event-id uniqueness makes repeated scans idempotent,
// and a changed snapshot (new mtime) gets a new message id and is re-archived.
func (in *kbIngest) drainWorkbenchDocs(ctx context.Context) error {
	if in == nil || in.engine == nil || !in.engine.isOn() || in.engine.workbenchDocs == nil {
		return nil
	}
	return in.engine.workbenchDocs(ctx, in.enqueue)
}

func (sp *Super) readKBWorkbenchDocs(ctx context.Context, consume func(kbEvent) error) error {
	wb := sp.wb
	if wb == nil {
		return nil
	}
	for _, m := range wb.config().Modules {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.Share != wbShareKeep || m.Sensitive {
			continue
		}
		ev, ok := kbWorkbenchEvent(wb, m)
		if !ok {
			continue
		}
		if err := consume(ev); err != nil {
			return err
		}
	}
	return nil
}

func kbWorkbenchEvent(wb *workbench, m WBModule) (kbEvent, bool) {
	path, at := wb.latestSnap(m.ID)
	if path == "" {
		return kbEvent{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		log.Printf("knowledge-base: open workbench snapshot %s: %v", m.ID, err)
		return kbEvent{}, false
	}
	content, readErr := io.ReadAll(io.LimitReader(f, kbArchiveDocMaxBytes+4))
	closeErr := f.Close()
	if readErr != nil || closeErr != nil {
		log.Printf("knowledge-base: read workbench snapshot %s: read=%v close=%v", m.ID, readErr, closeErr)
		return kbEvent{}, false
	}
	msgID := "snap-" + kbHash(path, strings.ReplaceAll(at.UTC().Format("2006-01-02T15:04:05Z07:00"), ":", ""))[:24]
	return kbEvent{
		Source: kbWorkbenchSourcePrefix + m.ID, Ref: m.ID, MsgID: msgID, IsDoc: true,
		DocSignals: map[string]bool{kbRuleAuthored: true},
		Text:       truncateUTF8Bytes(string(content), kbArchiveDocMaxBytes),
	}, true
}
