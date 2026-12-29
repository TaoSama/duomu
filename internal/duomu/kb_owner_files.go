package duomu

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	err = json.Unmarshal(data, &rec)
	return rec, err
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
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(errKBMarkerMissing, err)
	}
	if err != nil {
		return errors.Join(errKBMarkerInvalid, err)
	}
	if record.Epoch != epoch {
		return errors.Join(errKBOwnerMismatch, errKBOwnerGeneration)
	}
	if record.Frozen {
		return errors.Join(errKBMarkerFrozen, errKBOwnerGeneration)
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
		return o.clearPromotedStageIntentLocked(epoch)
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
	if err := syncKBOwnerDir(o.root); err != nil {
		return err
	}
	return o.clearPromotedStageIntentLocked(epoch)
}

func (o *kbOwnerRuntime) clearPromotedStageIntentLocked(epoch uint64) error {
	path := o.stageIntentPath()
	record, err := readKBOwnerRecord(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && record.Epoch != epoch {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	return syncKBOwnerDir(o.root)
}

func (o *kbOwnerRuntime) discardFrozen(epoch uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	live := o.livePath()
	record, err := readKBOwnerRecord(live)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && record.Epoch == epoch {
		if !record.Frozen {
			return errKBOwnerGeneration
		}
		if err := writeKBOwnerRecord(o.root, kbOwnerRecord{Epoch: epoch, Frozen: true}); err != nil {
			return err
		}
		if err := os.RemoveAll(live); err != nil {
			return err
		}
	}
	return o.removeRetiredThroughLocked(epoch)
}

func (o *kbOwnerRuntime) stageIntentPath() string {
	return filepath.Join(o.root, "stage-intent")
}

// prepareStageLocked records the attempt before receiving any archive bytes.
// A crash during import can then be cleaned without guessing its generation.
func (o *kbOwnerRuntime) prepareStageLocked(epoch uint64) error {
	if err := o.checkImportEpoch(epoch); err != nil {
		return err
	}
	if err := discardKBStage(o.stagePath()); err != nil {
		return err
	}
	intent := o.stageIntentPath()
	if err := os.MkdirAll(intent, 0o700); err != nil {
		return err
	}
	if err := writeKBOwnerRecord(intent, kbOwnerRecord{Epoch: epoch, Frozen: true}); err != nil {
		return err
	}
	return syncKBOwnerDir(o.root)
}

func (o *kbOwnerRuntime) discardStage(epoch uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	stage, intent := o.stagePath(), o.stageIntentPath()
	record, stageErr := readKBOwnerRecord(stage)
	if stageErr != nil && !errors.Is(stageErr, fs.ErrNotExist) {
		return stageErr
	}
	pending, intentErr := readKBOwnerRecord(intent)
	if intentErr != nil && !errors.Is(intentErr, fs.ErrNotExist) {
		return intentErr
	}
	if (stageErr == nil && record.Epoch == epoch) ||
		(errors.Is(stageErr, fs.ErrNotExist) && intentErr == nil && pending.Epoch == epoch) {
		if err := discardKBStage(stage); err != nil {
			return err
		}
	}
	if intentErr == nil && pending.Epoch == epoch {
		if err := os.RemoveAll(intent); err != nil {
			return err
		}
	}
	if stageErr == nil || intentErr == nil {
		return syncKBOwnerDir(o.root)
	}
	return nil
}

func discardKBStage(stage string) error {
	return os.RemoveAll(stage)
}

func (o *kbOwnerRuntime) cleanRetired(epoch uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.removeRetiredThroughLocked(epoch)
}

func (o *kbOwnerRuntime) removeRetiredThroughLocked(epoch uint64) error {
	entries, err := os.ReadDir(o.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var failure error
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "retired-") {
			continue
		}
		dir := filepath.Join(o.root, entry.Name())
		record, err := readKBOwnerRecord(dir)
		if err != nil {
			failure = errors.Join(failure, err)
			continue
		}
		if record.Frozen && record.Epoch <= epoch {
			failure = errors.Join(failure, os.RemoveAll(dir))
		}
	}
	return errors.Join(failure, syncKBOwnerDir(o.root))
}

func (o *kbOwnerRuntime) checkImportEpoch(epoch uint64) error {
	if epoch == 0 {
		return errKBOwnerGeneration
	}
	for _, dir := range []string{o.livePath(), o.root, o.stagePath(), o.stageIntentPath()} {
		record, err := readKBOwnerRecord(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if record.Epoch > epoch || record.Epoch == epoch && dir != o.stagePath() && dir != o.stageIntentPath() {
			return errKBOwnerGeneration
		}
	}
	return nil
}
