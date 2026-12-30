package duomu

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A module's token belongs to the site it was entered for: scheme, host and
// port. Reading from another site needs a token of its own, and going back
// does not revive the old one.
//
// The token is in secrets.json with a version beside it ("<id>@v", which no
// module ID can be). The site is in herd.db, written together with the layout
// and left alone by versions that know nothing of it. A token works only while
// the two agree. One that they do not agree on, as after an older version
// changed the layout, stays in the file unused until a new one is entered.
//
// herd.db reaches a standby hub, secrets.json never does. Tokens stored before
// there were versions therefore get one that names nothing but their site, the
// same on both. One entered later also gets a random part: on a hub that only
// has the token before it, the record matches nothing.

const (
	wbTokenKV      = "workbench_tokens"
	wbTokenVersion = "@v"
)

type wbTokenRecord struct {
	Site    string `json:"site,omitempty"` // "" until the module has an address
	Version string `json:"v"`
	Drop    bool   `json:"drop,omitempty"` // no longer in use, still to be deleted from secrets.json
}

var errWBSourceChanged = errors.New("数据地址刚改过，请重试")

func (wb *workbench) secretsPath() string { return filepath.Join(wb.dir, "secrets.json") }

func (wb *workbench) secrets() (map[string]string, error) {
	m := map[string]string{}
	b, err := os.ReadFile(wb.secretsPath())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", wb.secretsPath(), err)
	}
	return m, nil
}

func (wb *workbench) writeSecrets(m map[string]string) error {
	return writePrivate(wb.secretsPath(), m)
}

// tokenForLocked is the token m may use where it reads now.
func (wb *workbench) tokenForLocked(secrets map[string]string, m WBModule) string {
	if wb.tokensUnbound {
		return secrets[m.ID]
	}
	rec, ok := wb.tokenRecords[m.ID]
	if !ok || rec.Drop || rec.Version != secrets[m.ID+wbTokenVersion] || rec.Site != "" && rec.Site != wbOrigin(m.Feed) {
		return ""
	}
	return secrets[m.ID]
}

// bindTokens loads the records. The first time this hub's secrets.json is
// seen, the tokens in it belong to where their modules read now; a file kept
// beside it says that has been done, whatever becomes of the database.
func (wb *workbench) bindTokens() error {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	if wb.tokensBound {
		return nil
	}
	var raw string
	records := map[string]wbTokenRecord{}
	err := wb.db.QueryRow(`SELECT v FROM kv WHERE k=?`, wbTokenKV).Scan(&raw)
	unrecorded := errors.Is(err, sql.ErrNoRows)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &records)
	}
	if err != nil && !unrecorded {
		return fmt.Errorf("%s: %w", wbTokenKV, err)
	}
	wb.tokenRecords = records

	marker := filepath.Join(wb.dir, "tokens-bound")
	_, err = os.Stat(marker)
	unseen := errors.Is(err, os.ErrNotExist)
	if err != nil && !unseen {
		return err
	}
	wb.tokensUnbound = unrecorded && unseen
	secrets, err := wb.secrets()
	if err != nil {
		return err
	}
	if unseen {
		bound := maps.Clone(secrets)
		for _, m := range wb.cfg.Modules {
			if secrets[m.ID] != "" && secrets[m.ID+wbTokenVersion] == "" {
				bound[m.ID+wbTokenVersion] = wbTokenSite(m)
			}
		}
		if !maps.Equal(bound, secrets) {
			if err := wb.writeSecrets(bound); err != nil {
				return err
			}
			secrets = bound
		}
		if err := writePrivate(marker, true); err != nil {
			return err
		}
	}
	if unrecorded {
		for _, m := range wb.cfg.Modules {
			version := secrets[m.ID+wbTokenVersion]
			if site, _, _ := strings.Cut(version, " "); site == wbTokenSite(m) {
				records[m.ID] = wbTokenRecord{Site: wbFeedSite(m), Version: version}
			}
		}
		if err := wb.keepTokenRecordsLocked(records); err != nil {
			return err
		}
	}
	wb.tokensBound, wb.tokensUnbound = true, false
	return nil
}

func wbFeedSite(m WBModule) string {
	if m.Feed == "" {
		return ""
	}
	return wbOrigin(m.Feed)
}

// wbTokenSite is the site as a version starts with it.
func wbTokenSite(m WBModule) string { return cmp.Or(wbFeedSite(m), "-") }

func (wb *workbench) keepTokenRecordsLocked(records map[string]wbTokenRecord) error {
	if err := putWBKV(wb.db, wbTokenKV, records); err != nil {
		return err
	}
	wb.tokenRecords = records
	return nil
}

// tokenRecordsFor is what becomes of the records when the layout is c.
func (wb *workbench) tokenRecordsFor(c wbConfig) map[string]wbTokenRecord {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	out := maps.Clone(wb.tokenRecords)
	for id, rec := range out {
		i := slices.IndexFunc(c.Modules, func(m WBModule) bool { return m.ID == id })
		switch {
		case i < 0 || rec.Site != "" && rec.Site != wbOrigin(c.Modules[i].Feed):
			rec.Drop = true
		case rec.Site == "" && c.Modules[i].Feed != "":
			rec.Site = wbOrigin(c.Modules[i].Feed)
		}
		out[id] = rec
	}
	return out
}

// dropTokens deletes the tokens marked for it. They are out of use already,
// so what fails is tried again at the next start or save.
func (wb *workbench) dropTokens() {
	if err := wb.deleteDroppedTokens(); err != nil {
		log.Printf("workbench: tokens: %v", err)
	}
}

func (wb *workbench) deleteDroppedTokens() error {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	records := maps.Clone(wb.tokenRecords)
	maps.DeleteFunc(records, func(_ string, rec wbTokenRecord) bool { return rec.Drop })
	if len(records) == len(wb.tokenRecords) {
		return nil
	}
	secrets, err := wb.secrets()
	if err != nil {
		return err
	}
	kept := len(secrets)
	for id, rec := range wb.tokenRecords {
		if rec.Drop && secrets[id+wbTokenVersion] == rec.Version { // not one entered since
			delete(secrets, id)
			delete(secrets, id+wbTokenVersion)
		}
	}
	if len(secrets) != kept {
		if err := wb.writeSecrets(secrets); err != nil {
			return err
		}
	}
	return wb.keepTokenRecordsLocked(records)
}

func (wb *workbench) setToken(id, token string) error {
	if len(token) > wbMaxToken || strings.ContainsAny(token, "\r\n") {
		return errors.New("token 太长或含换行")
	}
	wb.saveMu.Lock() // the layout it is for stays put
	defer wb.saveMu.Unlock()
	if err := wb.bindTokens(); err != nil {
		return err
	}
	wb.mu.Lock()
	defer wb.mu.Unlock()
	m, ok := wb.moduleLocked(id)
	if !ok {
		return fmt.Errorf("没有模块 %q", id)
	}
	secrets, err := wb.secrets()
	if err != nil {
		return err
	}
	records := maps.Clone(wb.tokenRecords)
	delete(records, id)
	delete(secrets, id)
	delete(secrets, id+wbTokenVersion)
	if token != "" {
		records[id] = wbTokenRecord{Site: wbFeedSite(m), Version: wbTokenSite(m) + " " + rand.Text()}
		secrets[id], secrets[id+wbTokenVersion] = token, records[id].Version
	}
	wb.staleCard(id)
	if err := wb.writeSecrets(secrets); err != nil {
		return err
	}
	return wb.keepTokenRecordsLocked(records)
}

// token is what a read of m may send. m can be a while old by then, so its
// source must still be the module's.
func (wb *workbench) token(m WBModule) (string, error) {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	if now, ok := wb.moduleLocked(m.ID); ok && wbOrigin(now.Feed) != wbOrigin(m.Feed) {
		return "", errWBSourceChanged
	}
	secrets, err := wb.secrets()
	return wb.tokenForLocked(secrets, m), err
}
