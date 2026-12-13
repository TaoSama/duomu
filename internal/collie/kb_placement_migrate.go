package collie

import (
	"context"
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
	if err := p.transfer(ctx, record.Machine, target, record.Epoch); err != nil {
		next := record
		next.Epoch++
		next.Stage = kbPlacementResume
		next.Previous = &kbOldOwner{Machine: record.Machine, Epoch: record.Epoch}
		next.Error = "迁移未完成，恢复原电脑后可重试"
		return errors.Join(err, p.save(next))
	}
	next := record
	next.Machine = target
	next.Epoch++
	next.Stage = kbPlacementActivate
	next.Previous = &kbOldOwner{Machine: record.Machine, Epoch: record.Epoch}
	next.LegacyTarget = ""
	return p.save(next)
}

func (p *kbPlacement) finishActivation(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	record := p.record
	p.publish("moving", kbOwnerView{})
	owner, err := p.activate(ctx, record.Machine, p.configuration(record.Epoch), true)
	if err != nil {
		return err
	}
	if p.host.sup.kb.currentSettings().Enabled && owner.Status != kbStatusOn {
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
		p.publish("offline", kbOwnerView{Error: record.Error})
		return err
	}
	owner, err := p.activate(ctx, record.Machine, p.configuration(record.Epoch), false)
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
	if len(p.record.PendingClean) == 0 {
		return nil
	}
	record := p.record
	// A previous local copy is inaccessible, even when its old computer is
	// offline. Retry cleanup without rolling back the new owner.
	old := record.PendingClean[0]
	var err error
	if old.Machine == record.Machine {
		// The node has since accepted a newer generation. Its retired tree
		// belongs to the earlier move, not its live archive.
		if old.Machine == "" {
			err = p.local.cleanRetired(record.Epoch)
		} else {
			err = p.nodeControl(ctx, old.Machine, "retired", record.Epoch, nil, nil)
		}
	} else if old.Machine == "" {
		err = p.local.discardFrozen(old.Epoch)
	} else {
		err = p.nodeControl(ctx, old.Machine, "discard", old.Epoch, nil, nil)
	}
	if err != nil {
		return err
	}
	record.PendingClean = record.PendingClean[1:]
	return p.save(record)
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
