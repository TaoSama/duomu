package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"
)

// Run with the hub and legacy report writers stopped. Liveness still comes
// from the durable instance record, so a missing or replaced worker is kept.
func cliOutboxGC(args []string) error {
	flags := flag.NewFlagSet("outbox-gc", flag.ExitOnError)
	instance := flags.String("instance", "", "ended worker instance ID")
	stopped := flags.Bool("legacy-writers-stopped", false, "confirm the hub and old report writers for this data directory are stopped")
	if err := parseArgs(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !validInstanceID(*instance) || !*stopped {
		return fmt.Errorf("usage: duomu outbox-gc --instance ID --legacy-writers-stopped")
	}
	return reclaimLegacyOutbox(collieDir(), *instance, time.Now())
}

func reclaimLegacyOutbox(dir, instance string, now time.Time) error {
	dsn, err := sqliteFileDSN(filepath.Join(dir, "herd.db"), "mode=ro")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	var raw []byte
	queryErr := db.QueryRow("SELECT data FROM workers WHERE json_extract(data, '$.instance_id') = ?", instance).Scan(&raw)
	if err := errors.Join(queryErr, db.Close()); err != nil {
		return fmt.Errorf("read ended worker record: %w", err)
	}
	var worker Worker
	if err := json.Unmarshal(raw, &worker); err != nil {
		return err
	}
	if !worker.Ended || worker.launchCleanupPending() || worker.BotAgentRetiring {
		return fmt.Errorf("worker instance %s is not confirmed ended", instance)
	}
	root, err := openIsolatedHomesRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	svc := reportOutboxService{dir: dir, legacyWritersStopped: true,
		workerStatus: func(string) (isolatedWorkerLiveness, time.Time) { return isolatedWorkerEnded, worker.retentionStart() }}
	if !svc.reclaimIsolatedWorkerOutbox(root, instance, now) {
		return fmt.Errorf("worker instance %s outbox could not be confirmed safe to reclaim", instance)
	}
	fmt.Println("Reclaimed empty outbox for worker instance", instance)
	return nil
}
