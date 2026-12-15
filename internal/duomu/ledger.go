package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The human-message ledger survives session rotation without being loaded up
// front. The Router writes it through collie ledger and reads it on demand.
type ledgerEntry struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`   // todo | decision
	Status     string     `json:"status"` // open | done | recorded
	Text       string     `json:"text"`
	Re         string     `json:"re"` // human message this records
	Task       string     `json:"task,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}

type humanLedger struct {
	Entries []ledgerEntry `json:"entries"`
}

func ledgerPath(dir string) string { return filepath.Join(dir, "memory", "ledger.json") }

func normalizeLedgerMessageID(re string) string {
	return strings.TrimPrefix(strings.TrimSpace(re), "#")
}

func loadLedger(dir string) (humanLedger, error) {
	raw, err := os.ReadFile(ledgerPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return humanLedger{}, nil
	}
	if err != nil {
		return humanLedger{}, err
	}
	var ledger humanLedger
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return humanLedger{}, fmt.Errorf("decode %s: %w", ledgerPath(dir), err)
	}
	return ledger, nil
}

func marshalLedger(ledger humanLedger, pretty bool) ([]byte, error) {
	var raw []byte
	var err error
	if pretty {
		raw, err = json.MarshalIndent(ledger, "", "  ")
	} else {
		raw, err = json.Marshal(ledger)
	}
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func writeLedger(dir string, raw []byte) error {
	if len(raw) > maxRouterFile {
		return fmt.Errorf("ledger too large for Router sync: %d bytes (max %d)", len(raw), maxRouterFile)
	}
	path := ledgerPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return replaceArchiveFile(path, raw, 0o600)
}

func saveLedger(dir string, ledger humanLedger) error {
	raw, err := marshalLedger(ledger, true)
	if err != nil {
		return err
	}
	return writeLedger(dir, raw)
}

func saveResolvedLedger(dir string, ledger humanLedger, resolving *ledgerEntry) error {
	raw, err := marshalLedger(ledger, true)
	if err != nil {
		return err
	}
	if len(raw) > maxRouterFile {
		raw, err = marshalLedger(ledger, false)
		if err != nil {
			return err
		}
	}
	if len(raw) > maxRouterFile {
		// Closing a todo is an equal-length status change. Never leave it open
		// just because the optional resolution timestamp cannot fit.
		resolving.ResolvedAt = nil
		raw, err = marshalLedger(ledger, false)
		if err != nil {
			return err
		}
	}
	return writeLedger(dir, raw)
}

func withLedgerLock(dir string, fn func() error) (err error) {
	path := ledgerPath(dir) + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return errors.Join(err, file.Close())
	}
	defer func() {
		err = errors.Join(err, syscall.Flock(int(file.Fd()), syscall.LOCK_UN), file.Close())
	}()
	return fn()
}

func addLedgerEntry(dir, kind, re, task, text string, at time.Time) (ledgerEntry, error) {
	kind, re, text = strings.TrimSpace(kind), normalizeLedgerMessageID(re), strings.TrimSpace(text)
	if kind != "todo" && kind != "decision" {
		return ledgerEntry{}, fmt.Errorf("kind must be todo or decision")
	}
	if re == "" {
		return ledgerEntry{}, fmt.Errorf("human message ID is required")
	}
	if text == "" {
		return ledgerEntry{}, fmt.Errorf("text is required")
	}
	if task != "" {
		task = strings.TrimSpace(task)
		if !strings.HasPrefix(task, "tasks/") {
			task = "tasks/" + task
		}
		if !strings.HasSuffix(task, ".md") {
			task += ".md"
		}
		if !validTaskPath(task) {
			return ledgerEntry{}, fmt.Errorf("task must be tasks/<name>.md")
		}
	}
	var entry ledgerEntry
	err := withLedgerLock(dir, func() error {
		ledger, err := loadLedger(dir)
		if err != nil {
			return err
		}
		entry = ledgerEntry{
			ID: fmt.Sprintf("l%d", len(ledger.Entries)+1), Kind: kind, Status: "recorded",
			Text: text, Re: re, Task: task, CreatedAt: at,
		}
		if kind == "todo" {
			entry.Status = "open"
		}
		ledger.Entries = append(ledger.Entries, entry)
		return saveLedger(dir, ledger)
	})
	return entry, err
}

func resolveLedgerEntry(dir, id string, at time.Time) (ledgerEntry, error) {
	var resolved ledgerEntry
	err := withLedgerLock(dir, func() error {
		ledger, err := loadLedger(dir)
		if err != nil {
			return err
		}
		for i := range ledger.Entries {
			entry := &ledger.Entries[i]
			if entry.ID == id && entry.Kind == "todo" && entry.Status == "open" {
				entry.Status, entry.ResolvedAt = "done", &at
				if err := saveResolvedLedger(dir, ledger, entry); err != nil {
					return err
				}
				resolved = *entry
				return nil
			}
		}
		return fmt.Errorf("no open todo %q", id)
	})
	return resolved, err
}

func selectLedgerEntries(ledger humanLedger, kind, re string, open bool, limit int) []ledgerEntry {
	re = normalizeLedgerMessageID(re)
	out := []ledgerEntry{}
	for i := len(ledger.Entries) - 1; i >= 0; i-- {
		entry := ledger.Entries[i]
		if kind != "" && entry.Kind != kind {
			continue
		}
		if re != "" && entry.Re != re {
			continue
		}
		if open && entry.Status != "open" {
			continue
		}
		out = append(out, entry)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}
