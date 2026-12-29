package duomu

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
)

const accountKeyBytes = 32

// sessionAccount names the credential a request is signed in with, so that a
// page can tell signing in again from somebody else signing in
// (web/app-account.js). A device's id will not do: pairing again under the name
// of a removed device gets the same one. Without the hub's key the credential
// cannot be guessed from it. "" means the hub cannot tell.
func (s *Server) sessionAccount(r *http.Request) string {
	master, d := s.identity(r)
	if s.auths == nil || (!master && d == nil) {
		return ""
	}
	key := s.auths.accountKeyNow()
	if len(key) == 0 {
		return ""
	}
	credential := "master\x00" + hashToken(s.token)
	if !master {
		credential = "device\x00" + d.Hash
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(credential))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (a *Auth) accountKeyNow() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.accountKey
}

// loadAccountKey reads the hub's key for sessionAccount, making it the first
// time. It is stored, so a restart or a standby taking over keeps the accounts.
func loadAccountKey(db *sql.DB) ([]byte, error) {
	var raw string
	err := db.QueryRow(`SELECT v FROM kv WHERE k='account_key'`).Scan(&raw)
	if err == nil {
		key, err := hex.DecodeString(raw)
		if err == nil && len(key) != accountKeyBytes {
			err = errors.New("account_key has the wrong length")
		}
		if err != nil {
			return nil, err
		}
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	key := make([]byte, accountKeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if _, err := db.Exec(`INSERT INTO kv(k,v) VALUES('account_key',?)`, hex.EncodeToString(key)); err != nil {
		return nil, err
	}
	return key, nil
}
