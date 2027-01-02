package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

const kbPlacementDeadline = 10 * time.Minute

func (p *kbPlacement) copyToTarget(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, kbPlacementDeadline)
	defer cancel()
	record := p.record
	p.publish("moving", kbOwnerView{})
	target := *record.Target
	if err := p.preflightTransfer(ctx, record.Machine, target, record.Epoch); err != nil {
		message := "迁移未完成，恢复原电脑后可重试"
		for _, cause := range []error{errKBSourceSpace, errKBTargetSpace, errKBSourcePreflight, errKBTargetPreflight} {
			if errors.Is(err, cause) {
				message = cause.Error()
				break
			}
		}
		return p.resumeAfterFailedCopy(record, target, message, err)
	}
	if err := p.transfer(ctx, record.Machine, target, record.Epoch); err != nil {
		return p.resumeAfterFailedCopy(record, target, "迁移未完成，恢复原电脑后可重试", err)
	}
	next := record
	next.Machine = target
	next.Epoch++
	next.Stage = kbPlacementActivate
	next.Previous = &kbOldOwner{Machine: record.Machine, Epoch: record.Epoch}
	next.LegacyTarget = ""
	return p.save(next)
}

// A persisted copy phase can have frozen the source in an earlier process.
// Resume always issues a new epoch, even when this attempt failed before export.
func (p *kbPlacement) resumeAfterFailedCopy(record kbPlacementRecord, target, message string, cause error) error {
	next := record
	next.Epoch++
	next.Stage = kbPlacementResume
	next.Previous = &kbOldOwner{Machine: record.Machine, Epoch: record.Epoch}
	next.PendingClean = append(append([]kbOldOwner(nil), record.PendingClean...),
		kbOldOwner{Machine: target, Epoch: next.Epoch, Stage: true})
	next.Error = message
	return errors.Join(cause, p.save(next))
}

func (p *kbPlacement) finishActivation(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	record := p.record
	p.publish("moving", kbOwnerView{})
	owner, err := p.activate(ctx, record.Machine, kbOwnerActivation{Config: p.configuration(record.Epoch), Promote: true})
	if err != nil {
		return err
	}
	if p.host.currentSuper().kb.currentSettings().Enabled && owner.Status != kbStatusOn {
		return errors.New("target knowledge-base is not ready")
	}
	if record.Previous != nil {
		record.PendingClean = append(append([]kbOldOwner(nil), record.PendingClean...), *record.Previous)
	}
	record.Stage, record.Target, record.Previous = kbPlacementReady, nil, nil
	if err := p.save(record); err != nil {
		return err
	}
	p.publish(owner.Status, owner)
	return nil
}

func (p *kbPlacement) resumeSource(ctx context.Context) error {
	// Failed targets can be cleaned even if the old owner has yet to reconnect.
	if err := p.cleanPrevious(ctx); err != nil {
		p.log("clean pending migration copies", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	record := p.record
	p.publish("moving", kbOwnerView{Error: record.Error})
	var err error
	if record.Machine == "" {
		err = p.local.resumeGeneration(record.Previous.Epoch, record.Epoch)
	} else {
		err = p.nodeControl(ctx, record.Machine, "resume", record.Epoch, map[string]uint64{
			"previous": record.Previous.Epoch,
			"epoch":    record.Epoch,
		}, nil)
	}
	if err != nil {
		p.publishUnavailable(record.Machine, err, kbOwnerView{Error: record.Error})
		return err
	}
	owner, err := p.activate(ctx, record.Machine, kbOwnerActivation{Config: p.configuration(record.Epoch)})
	if err != nil {
		return err
	}
	record.Stage, record.Previous = kbPlacementReady, nil
	if err := p.save(record); err != nil {
		return err
	}
	p.publish(owner.Status, owner)
	return nil
}

func (p *kbPlacement) cleanPrevious(ctx context.Context) error {
	record := p.record
	if len(record.PendingClean) == 0 {
		return nil
	}
	var retained []kbOldOwner
	var failed error
	rotated := false
	for i, old := range record.PendingClean {
		if err := ctx.Err(); err != nil {
			// Give the untried entries the first share of the next tick.
			retained = append(append([]kbOldOwner(nil), record.PendingClean[i:]...), retained...)
			rotated = i > 0
			failed = errors.Join(failed, err)
			break
		}
		if old.Machine != "" && p.host.auths != nil && !p.host.auths.hasDevice(old.Machine, "") {
			continue
		}
		if err := p.cleanOwnerCopy(ctx, old); err != nil {
			retained = append(retained, old)
			failed = errors.Join(failed, err)
		}
	}
	if len(retained) == len(record.PendingClean) && !rotated {
		return failed
	}
	record.PendingClean = retained
	return errors.Join(failed, p.save(record))
}

func (p *kbPlacement) cleanOwnerCopy(ctx context.Context, old kbOldOwner) error {
	if old.Machine == "" {
		if old.Stage {
			return p.local.discardStage(old.Epoch)
		}
		return p.local.discardFrozen(old.Epoch)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	action := "discard"
	if old.Stage {
		action = "discard-stage"
	}
	return p.nodeControl(ctx, old.Machine, action, old.Epoch, nil, nil)
}

func (p *kbPlacement) transfer(ctx context.Context, source, target string, epoch uint64) error {
	if source != "" {
		resp, err := p.nodeResponse(ctx, source, http.MethodPost, "export", epoch, nil, "")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if target == "" {
			return p.local.importStage(ctx, epoch+1, resp.Body)
		}
		imported, err := p.nodeResponse(ctx, target, http.MethodPost, "import", epoch+1, resp.Body, "application/x-tar")
		if err != nil {
			return err
		}
		defer imported.Body.Close()
		_, err = io.Copy(io.Discard, io.LimitReader(imported.Body, 4096))
		return err
	}

	// A local export streams alongside the remote receiver. Close the pipe
	// on either error so neither endpoint retains its migration lock.
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := p.local.export(ctx, epoch, writer)
		writer.CloseWithError(err)
		done <- err
	}()
	resp, recvErr := p.nodeResponse(ctx, target, http.MethodPost, "import", epoch+1, reader, "application/x-tar")
	if resp != nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}
	reader.CloseWithError(recvErr)
	return errors.Join(recvErr, <-done)
}

func (p *kbPlacement) preflightTransfer(ctx context.Context, source, target string, epoch uint64) error {
	from, err := p.ownerDiskSpace(ctx, source, true, epoch)
	if err != nil {
		return errors.Join(errKBSourcePreflight, err)
	}
	if from.Available < kbDiskRequired(from.DatabaseBytes) {
		return errKBSourceSpace
	}

	to, err := p.ownerDiskSpace(ctx, target, false, epoch+1)
	if err != nil {
		return errors.Join(errKBTargetPreflight, err)
	}
	// Each file or directory may consume up to one additional target block.
	// Add headroom for opening SQLite, temporary pages, and the new journal.
	rounded := kbDiskAdd(from.Bytes, kbDiskMultiply(from.Entries, to.BlockSize))
	if to.Available < kbDiskRequired(rounded) {
		return errKBTargetSpace
	}
	return nil
}

func (p *kbPlacement) ownerDiskSpace(ctx context.Context, machine string, measure bool, epoch uint64) (kbOwnerDiskSpace, error) {
	if machine == "" {
		return p.local.diskSpace(measure, epoch)
	}
	var out kbOwnerDiskSpace
	path := "space"
	if measure {
		path += "?measure=1"
	}
	resp, err := p.nodeResponse(ctx, machine, http.MethodGet, path, epoch, nil, "")
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out)
	return out, err
}
