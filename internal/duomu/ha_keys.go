package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Some API keys are in files, not in the database. No snapshot has them:
// snapshots are kept and copied. A hub that may take over asks for them after
// each snapshot, puts them aside and uses them only once it takes over. A
// planned switch has them ready before a hub stops writing. A hub of an older
// version does not ask, or answers 404.
const (
	haKeysPath    = "/api/ha/sync/keys"
	haKeysDir     = "ha-keys" // a haKeyRecord for each file
	haKeysLimit   = 1 << 20
	haKeysTimeout = 10 * time.Second

	haKeyContent = "content"
	haKeyDeleted = "deleted"
)

var errHAKeysChanged = errors.New("the API keys changed just now, switch again")

// haKeyFiles are the files to hand over, by the name both hubs know them by.
// A hub leaves out names that it does not know. Cold backups have a list of
// their own, coldSecretFiles.
var haKeyFiles = map[string]func(dataDir string) string{
	featureSmallModel: smallModelKeysFile,
}

// haKeyRecord is what a hub knows about a file. There is a record once the
// file was there or came from the other hub, so that a file that was deleted
// is not taken for one that never was. A state is still to be put into effect.
type haKeyRecord struct {
	State   string `json:"state,omitempty"` // haKeyContent, haKeyDeleted
	Content []byte `json:"content,omitempty"`
}

// haKeys has the files that there are or were.
type haKeys struct {
	Version string                 `json:"version"`
	Files   map[string]haKeyRecord `json:"files"`
}

func smallModelKeysFile(dataDir string) string {
	return filepath.Join(extDir(dataDir, featureSmallModel), smallModelSecretsFilename)
}

// readKeyRecord returns nil without a record.
func (m *haManager) readKeyRecord(name string) (*haKeyRecord, error) {
	b, err := os.ReadFile(filepath.Join(m.dataDir, haKeysDir, name+".json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := &haKeyRecord{}
	if json.Unmarshal(b, rec) != nil {
		return nil, fmt.Errorf("unreadable record of %s", name) // the error could quote it
	}
	return rec, nil
}

// writeKeyRecord calls commit to rename the file.
func (m *haManager) writeKeyRecord(name string, rec haKeyRecord, commit func(src, dst string) error) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("record of %s", name)
	}
	dir, err := ensureNoSymlinkSubdir(m.dataDir, haKeysDir)
	if err != nil {
		return err
	}
	return writeAtomicWithCommit(dir, name+".json", b, 0o600, nil, commit)
}

// cleanKeyTemps runs when the hub starts: files being written then are from one
// that was killed, and have keys.
func (m *haManager) cleanKeyTemps() {
	if m.dataDir == "" {
		return
	}
	dirs := []string{filepath.Join(m.dataDir, haKeysDir)}
	for _, file := range haKeyFiles {
		dirs = append(dirs, filepath.Dir(file(m.dataDir)))
	}
	for _, dir := range dirs {
		if err := cleanAtomicTemps(dir); err != nil {
			log.Printf("ha: remove unfinished API key files: %v", err)
		}
	}
}

// cleanAtomicTemps removes what writeAtomicWithCommit left in dir.
func cleanAtomicTemps(dir string) error {
	if fi, err := os.Lstat(dir); os.IsNotExist(err) {
		return nil
	} else if err != nil || !fi.IsDir() { // a link leads to somebody else's files
		return err
	}
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		n, temp := strings.CutPrefix(e.Name(), haAtomicTempPrefix)
		if temp && e.Type().IsRegular() && n != "" && strings.Trim(n, "0123456789") == "" { // as os.CreateTemp names them
			err = errors.Join(err, os.Remove(filepath.Join(dir, e.Name())))
		}
	}
	return err
}

// checkWritable makes sure that useKeyRecord will be able to write file.
func checkWritable(file string) error {
	if fi, err := os.Lstat(file); err == nil && !fi.Mode().IsRegular() {
		return errors.New("something else has the name of the file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, haAtomicTempPrefix+"*")
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}

// currentKeys returns the keys this hub uses.
func (m *haManager) currentKeys() (haKeys, error) {
	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	out := haKeys{Files: map[string]haKeyRecord{}}
	for name, file := range haKeyFiles {
		rec, err := m.readKeyRecord(name)
		if err != nil {
			return haKeys{}, err
		}
		b, err := os.ReadFile(file(m.dataDir))
		switch {
		case err == nil:
			if rec == nil {
				if err := m.writeKeyRecord(name, haKeyRecord{}, os.Rename); err != nil {
					return haKeys{}, err
				}
			}
			out.Files[name] = haKeyRecord{State: haKeyContent, Content: b}
		case !os.IsNotExist(err):
			return haKeys{}, err
		case rec != nil && rec.State != haKeyContent: // else it is not in use yet
			out.Files[name] = haKeyRecord{State: haKeyDeleted}
		}
	}
	b, err := json.Marshal(out.Files)
	if err != nil {
		return haKeys{}, errors.New("version of the API keys")
	}
	sum := sha256.Sum256(b)
	out.Version = hex.EncodeToString(sum[:])
	return out, nil
}

// checkKeys fails if the keys are not those of version. "" is for a hub of an
// older version. The caller keeps them from changing after this.
func (m *haManager) checkKeys(version string) error {
	if version == "" {
		return nil
	}
	keys, err := m.currentKeys()
	if err != nil {
		return fmt.Errorf("check API keys: %w", err)
	}
	if keys.Version != version {
		return errHAKeysChanged
	}
	return nil
}

func (s *Server) haPeerKeys(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	keys, err := s.ensureHA().currentKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

// fetchKeys returns nothing from a peer that is too old. Its errors never have
// a part of the answer.
func (m *haManager) fetchKeys(ctx context.Context, peer, token string) (haKeys, error) {
	ctx, cancel := context.WithTimeout(ctx, haKeysTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peer+haKeysPath, nil)
	if err != nil {
		return haKeys{}, err
	}
	req.Header.Set(haPeerTokenHeader, token)
	client := *m.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return haKeys{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return haKeys{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return haKeys{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := readBoundedHA(resp.Body, haKeysLimit)
	if err != nil {
		return haKeys{}, err
	}
	var in haKeys
	if json.Unmarshal(b, &in) != nil || in.Files == nil || in.Version == "" {
		return haKeys{}, errors.New("unreadable answer")
	}
	return in, nil
}

// pullKeys puts the keys of the peer aside and returns their version. A standby
// has no others afterwards, so what is deleted on the primary is gone here too.
// A fenced primary getting them back keeps its own until useKeys.
func (m *haManager) pullKeys(ctx context.Context, peer, token string) (version string, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("sync API keys: %w", err)
		}
	}()
	m.keysPullMu.Lock()
	defer m.keysPullMu.Unlock()
	m.mu.RLock()
	role, epoch := m.role, m.cfg.Lease.Epoch
	m.mu.RUnlock()
	keys, err := m.fetchKeys(ctx, peer, token)
	if err != nil {
		return "", err
	}
	// A switch may have ended the time to wait for this.
	stillPassive := func(do func() error) error {
		m.mu.RLock()
		defer m.mu.RUnlock()
		if m.role == "primary" || m.role != role || m.cfg.Lease.Epoch != epoch {
			return errors.New("the role of this hub changed")
		}
		return do()
	}
	commit := func(src, dst string) error {
		return stillPassive(func() error { return os.Rename(src, dst) })
	}
	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	for name, file := range haKeyFiles {
		rec, ok := keys.Files[name]
		if !ok {
			// The peer never had this file. Ours stays, but not one that an
			// earlier try of this switch put aside.
			if old, err := m.readKeyRecord(name); err != nil {
				return "", err
			} else if role == "standby" || old == nil || old.State == "" {
				continue
			}
			rec = haKeyRecord{}
		} else if rec.State != haKeyContent && rec.State != haKeyDeleted {
			return "", fmt.Errorf("unknown state of %s", name)
		}
		if rec.State != "" {
			if err := checkWritable(file(m.dataDir)); err != nil {
				return "", fmt.Errorf("%s cannot be written here: %w", name, err)
			}
		}
		if err := m.writeKeyRecord(name, rec, commit); err != nil {
			return "", err
		}
		if role != "standby" {
			continue
		}
		if err := stillPassive(func() error { return removeIfThere(file(m.dataDir)) }); err != nil {
			return "", err
		}
	}
	return keys.Version, nil
}

func removeIfThere(file string) error {
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// checkStagedKeysWritable verifies before closing or swapping the database that
// every staged API-key record can still be written to its live destination.
func (m *haManager) checkStagedKeysWritable() error {
	if m.dataDir == "" {
		return nil
	}
	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	for name, file := range haKeyFiles {
		rec, err := m.readKeyRecord(name)
		if err != nil {
			return fmt.Errorf("check API keys of %s: %w", name, err)
		}
		if rec == nil || rec.State == "" {
			continue
		}
		if err := checkWritable(file(m.dataDir)); err != nil {
			return fmt.Errorf("use the API keys of %s: %w", name, err)
		}
	}
	return nil
}

// useKeysLocked puts what was put aside into effect. Needs keysMu.
func (m *haManager) useKeysLocked() error {
	if m.dataDir == "" {
		return nil
	}
	var errs error
	for name, file := range haKeyFiles {
		if err := m.useKeyRecord(name, file(m.dataDir)); err != nil {
			errs = errors.Join(errs, fmt.Errorf("use the API keys of %s: %w", name, err))
		}
	}
	return errs
}

func (m *haManager) useKeyRecord(name, file string) error {
	rec, err := m.readKeyRecord(name)
	if err != nil || rec == nil {
		return err
	}
	switch rec.State {
	case haKeyContent:
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		if err := writeAtomicWithCommit(filepath.Dir(file), filepath.Base(file), rec.Content, 0o600, nil, os.Rename); err != nil {
			return err
		}
	case haKeyDeleted:
		if err := removeIfThere(file); err != nil {
			return err
		}
	default:
		return nil
	}
	return m.writeKeyRecord(name, haKeyRecord{}, os.Rename)
}

// haPeerPullKeys lets the primary make sure, before it stops writing, that this
// standby has its keys.
func (s *Server) haPeerPullKeys(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	primary, err := m.normalizeRemoteHAURL(m.opts.PrimaryURL)
	var version string
	if err == nil {
		version, err = m.pullKeys(r.Context(), primary, m.PeerToken())
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version})
}

// giveKeys has the standby get the keys now and returns their version. One of
// an older version cannot.
func (m *haManager) giveKeys(ctx context.Context, standby WarmStandby) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*haKeysTimeout) // it asks back meanwhile
	defer cancel()
	var out struct{ Version string }
	err := m.callPeer(ctx, m.transferClient(), standby, http.MethodPost, standby.URL+haKeysPath, nil, &out)
	if isPeerTooOld(err) {
		return "", nil
	}
	if err == nil && out.Version == "" {
		err = errors.New("sync API keys: the standby has none")
	}
	return out.Version, err
}
