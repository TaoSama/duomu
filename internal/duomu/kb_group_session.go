package duomu

import (
	"errors"
	"fmt"
	"log"
	"strconv"
)

func sharedSessionPolicy(settings, departments string, takeover uint64) string {
	return kbHash(settings, departments, strconv.FormatUint(takeover, 10))
}

// bindSharedSessionLocked commits the session boundary before the assistant
// sees any material. Never refresh the first grant on a later lookup: a
// session can still remember everything it read under the previous policy.
func (sp *Super) bindSharedSessionLocked(w *Worker, grant kbGroupGrant) error {
	sender := grant.asker.LarkRequest.Sender
	if sender == "" || (w.SharedWith != "" && w.SharedWith != sender) {
		return errors.New("knowledge-base: session belongs to another asker")
	}
	if w.SharedWith != "" {
		return nil
	}
	next := *w
	next.SharedWith, next.SharedPolicy = sender, sharedSessionPolicy(grant.settings, grant.departments, grant.takeover)
	if err := sp.persistWorkerRegistrationLocked(&next); err != nil {
		return fmt.Errorf("save knowledge-base session binding: %w", err)
	}
	w.SharedWith, w.SharedPolicy = next.SharedWith, next.SharedPolicy
	sp.changed()
	return nil
}

// sharedSessionMismatch also runs when considering an ended session for
// resumption. Callers sample the HA generation before taking sp.mu so they
// never acquire the HA lock under the scheduler lock. Delivery samples again.
func (sp *Super) sharedSessionMismatch(w *Worker, t *Trigger, takeover uint64) bool {
	if w.SharedWith == "" {
		return false
	}
	if t.LarkRequest == nil || t.LarkRequest.Sender != w.SharedWith || w.SharedPolicy == "" {
		return true
	}
	settings, err := kbKVString(sp.db, kbGroupSettingsKey)
	if err != nil {
		log.Printf("knowledge-base: check session settings: %v", err)
		return true
	}
	departments, err := kbKVString(sp.db, askerDepartmentsKey)
	if err != nil {
		log.Printf("knowledge-base: check session departments: %v", err)
		return true
	}
	// The original settings were validated and enabled. Any save of the
	// switch increments their version, including switching off and back on.
	return w.SharedPolicy != sharedSessionPolicy(settings, departments, takeover)
}

func (sp *Super) sessionSharingLocked(session string) (string, string) {
	for _, w := range sp.st.Workers {
		if w.Session == session && w.SharedWith != "" {
			return w.SharedWith, w.SharedPolicy
		}
	}
	return "", ""
}
