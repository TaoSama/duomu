package duomu

import (
	"database/sql"
	"fmt"
	"log"
	"time"
)

const (
	convRetryAnsweredMsg     = "该请求已发出或正在发送答复，无法重复重试"
	convRetryActedMsg        = "这一轮已经对外执行过动作，不能再换通道重试"
	convRetryAnswerUnsentMsg = "回答已经写好，但没能发回，请稍后再试"
)

// recordTriggerAction notes an outside action before it runs, so a request
// that already did something is never replayed. The caller must not act when
// this fails.
func recordTriggerAction(db *sql.DB, trigger, action string, at time.Time) (int64, error) {
	res, err := db.Exec(`INSERT INTO trigger_actions(trigger_id, action, at) VALUES(?,?,?)`, trigger, action, at.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("record action %s for %s: %w", action, trigger, err)
	}
	return res.LastInsertId()
}

// dropTriggerAction removes the note of an action that certainly did not run.
// A note left behind only makes a replay stricter.
func dropTriggerAction(db *sql.DB, id int64) {
	if _, err := db.Exec(`DELETE FROM trigger_actions WHERE id = ?`, id); err != nil {
		log.Printf("duomu: drop action note %d: %v", id, err)
	}
}

func hasTriggerAction(db *sql.DB, trigger string) (bool, error) {
	var hit bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM trigger_actions WHERE trigger_id = ?)`, trigger).Scan(&hit)
	return hit, err
}
