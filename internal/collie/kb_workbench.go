package collie

import (
	"context"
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
		path, at := wb.latestSnap(m.ID)
		if path == "" {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			// A missing/rotated snapshot is retried on the next scan; log it
			// instead of swallowing the error so operators can see read faults.
			log.Printf("knowledge-base: read workbench snapshot %s: %v", m.ID, err)
			continue
		}
		msgID := "snap-" + kbHash(path, strings.ReplaceAll(at.UTC().Format("2006-01-02T15:04:05Z07:00"), ":", ""))[:24]
		ev := kbEvent{
			Source:     kbWorkbenchSourcePrefix + m.ID,
			Ref:        m.ID,
			MsgID:      msgID,
			IsDoc:      true,
			DocSignals: map[string]bool{kbRuleAuthored: true},
			// Archive the full document under the archival cap; the smaller
			// 24 KiB model-input cap is applied again only when a lane reads it.
			Text: truncateUTF8Bytes(string(content), kbArchiveDocMaxBytes),
		}
		if err := consume(ev); err != nil {
			return err
		}
	}
	return nil
}
