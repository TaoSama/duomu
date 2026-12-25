package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

func printReportAck(ack reportAck) error {
	data, err := json.Marshal(ack)
	if err != nil {
		return err
	}
	printResult(data)
	return nil
}

func cliReportV2(req reportRequest) (retErr error) {
	if !validInstanceID(req.InstanceID) {
		return fmt.Errorf("invalid %s", workerInstanceEnv)
	}
	if _, err := reportIDTime(req.RequestID); err != nil {
		return err
	}
	payload, err := encodeReportPayload(req)
	if err != nil {
		return err
	}
	base, token, err := cliTarget()
	if err != nil {
		return err
	}
	if strings.HasPrefix(strings.TrimSpace(token), workerCallerTokenPrefix) && workerInstanceIDFromCallerToken(token) != req.InstanceID {
		return errReportInstanceAuth
	}
	store, err := openReportOutboxStore(collieDir())
	if err != nil {
		return fmt.Errorf("save report %s locally: %w", req.RequestID, err)
	}
	defer func() {
		if err := store.close(); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	item := reportOutboxItem{ReportID: req.RequestID, InstanceID: req.InstanceID, Hub: strings.TrimRight(base, "/"),
		Scope: reportOutboxScopeForToken(token), Payload: payload, CreatedAt: time.Now()}
	item, _, err = store.enqueue(item)
	if err != nil {
		return fmt.Errorf("save report %s locally: %w", req.RequestID, err)
	}
	sender, err := newReportOutboxSender(store, base, token)
	if err != nil {
		return err
	}
	accepted, drainErr := sender.drainSingleInstance(context.Background(), req.InstanceID, true)
	if ack, ok := accepted[item.key()]; ok {
		if drainErr != nil {
			fmt.Fprintf(os.Stderr, "report outbox scan after acceptance: %v\n", drainErr)
		}
		return printReportAck(ack)
	}
	current, getErr := store.get(req.InstanceID, req.RequestID)
	if errors.Is(getErr, sql.ErrNoRows) {
		// Another local scanner owned the lease and removed this row only after
		// validating its matching committed receipt.
		return printReportAck(reportAck{"ok": true, "instance_id": req.InstanceID, "report_id": req.RequestID, "replayed": true})
	}
	if getErr != nil {
		return errors.Join(drainErr, getErr)
	}
	if current.State == reportOutboxFailed {
		return fmt.Errorf("report %s needs review: %s", req.RequestID, current.LastError)
	}
	if drainErr != nil {
		return fmt.Errorf("report %s saved locally; resend scan failed: %w", req.RequestID, drainErr)
	}
	fmt.Printf("report %s saved; will resend with the same ID when the hub is reachable\n", req.RequestID)
	return nil
}
