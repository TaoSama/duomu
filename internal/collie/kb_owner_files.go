package collie

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
)

const kbOwnerMarker = "owner.json"

func kbPairedRuntimeRoot(home string, cfg nodeConfig) string {
	return filepath.Join(home, "kb-runtime", kbHash(cfg.ID, cfg.Token)[:32])
}

type kbOwnerRecord struct {
	Epoch  uint64 `json:"epoch"`
	Frozen bool   `json:"frozen,omitempty"`
}

func readKBOwnerRecord(dir string) (kbOwnerRecord, error) {
	var rec kbOwnerRecord
	data, err := os.ReadFile(filepath.Join(dir, kbOwnerMarker))
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	return rec, nil
}

func writeKBOwnerRecord(dir string, rec kbOwnerRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := replaceArchiveFile(filepath.Join(dir, kbOwnerMarker), data, 0o600); err != nil {
		return err
	}
	return syncKBOwnerDir(dir)
}

func syncKBOwnerDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (o *kbOwnerRuntime) checkGeneration(epoch uint64) error {
	record, err := readKBOwnerRecord(o.livePath())
	if err != nil {
		return err
	}
	if record.Epoch != epoch || record.Frozen {
		return errKBOwnerGeneration
	}
	return nil
}

func (o *kbOwnerRuntime) freezeGeneration(epoch uint64) error {
	record, err := readKBOwnerRecord(o.livePath())
	if err != nil {
		return err
	}
	if record.Epoch != epoch {
		return errKBOwnerGeneration
	}
	if record.Frozen {
		return nil
	}
	record.Frozen = true
	return writeKBOwnerRecord(o.livePath(), record)
}

func (o *kbOwnerRuntime) resumeGeneration(previous, epoch uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if epoch <= previous {
		return errKBOwnerGeneration
	}
	record, err := readKBOwnerRecord(o.livePath())
	if err != nil {
		return err
	}
	if record.Epoch == epoch && !record.Frozen {
		return nil
	}
	if record.Epoch != previous {
		return errKBOwnerGeneration
	}
	if err := o.closeLocked(); err != nil {
		return err
	}
	return writeKBOwnerRecord(o.livePath(), kbOwnerRecord{Epoch: epoch})
}

func (o *kbOwnerRuntime) promoteStageLocked(epoch uint64) error {
	live, stage := o.livePath(), o.stagePath()
	record, err := readKBOwnerRecord(live)
	if err == nil && record.Epoch == epoch && !record.Frozen {
		return nil
	}
	if err == nil && (!record.Frozen || record.Epoch >= epoch) {
		return errKBOwnerGeneration
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := o.closeLocked(); err != nil {
		return err
	}
	staged, err := readKBOwnerRecord(stage)
	if err != nil {
		return err
	}
	if staged.Epoch != epoch {
		return errKBOwnerGeneration
	}
	if err := writeKBOwnerRecord(stage, kbOwnerRecord{Epoch: epoch}); err != nil {
		return err
	}
	if _, statErr := os.Stat(live); statErr == nil {
		if err := os.Rename(live, filepath.Join(o.root, "retired-"+strconv.FormatUint(epoch, 10))); err != nil {
			return err
		}
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return statErr
	}
	if err := os.Rename(stage, live); err != nil {
		return err
	}
	return syncKBOwnerDir(o.root)
}

func (o *kbOwnerRuntime) discardFrozen(epoch uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	record, err := readKBOwnerRecord(o.livePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if record.Epoch != epoch || !record.Frozen {
		return errKBOwnerGeneration
	}
	if err := writeKBOwnerRecord(o.root, kbOwnerRecord{Epoch: epoch, Frozen: true}); err != nil {
		return err
	}
	return os.RemoveAll(o.livePath())
}

func discardKBStage(stage string) error {
	return os.RemoveAll(stage)
}

func (o *kbOwnerRuntime) cleanRetired(epoch uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	record, err := readKBOwnerRecord(o.livePath())
	if err != nil {
		return err
	}
	if record.Epoch != epoch || record.Frozen {
		return errKBOwnerGeneration
	}
	return os.RemoveAll(filepath.Join(o.root, "retired-"+strconv.FormatUint(epoch, 10)))
}

func (o *kbOwnerRuntime) checkImportEpoch(epoch uint64) error {
	if epoch == 0 {
		return errKBOwnerGeneration
	}
	for _, dir := range []string{o.livePath(), o.root, o.stagePath()} {
		record, err := readKBOwnerRecord(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if record.Epoch > epoch || record.Epoch == epoch && dir != o.stagePath() {
			return errKBOwnerGeneration
		}
	}
	return nil
}
